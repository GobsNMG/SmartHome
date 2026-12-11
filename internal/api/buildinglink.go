package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"smarthome/internal/events"
)

// An apartment's link to its building's alarm hub (building.go). The Pi's
// screen links it once, with a code from the building's screen and the PIN;
// data/building.json (0600) keeps the building's address and public key,
// never a secret. Then the hub keeps one sealed connection open to the
// building, which it opens itself: nothing on the Pi answers the building.
//
//   - Every 30 s, and at once when an alarm starts or ends, it reports gas
//     and fire (and whether this is a simulated apartment).
//   - It listens to the building's warning: fire or gas on another floor, or
//     a test. The screen shows it full screen; every phone sees it too.
//   - When the building cannot be reached, the home works on as before: the
//     link only adds the neighbours' warning.

const (
	aptReportEvery = 30 * time.Second
	aptStreamIdle  = 40 * time.Second
	linkTimeout    = 10 * time.Second
	linkMaxBackoff = 30 * time.Second
	defaultBldPort = "8091"
)

type linkSaved struct {
	URL      string    `json:"url"`
	Key      string    `json:"key"`      // the building's public key
	ID       string    `json:"id"`       // this apartment's id at the building
	Building string    `json:"building"` // the building's name
	Name     string    `json:"name"`     // this apartment, as the building named it
	Floor    int       `json:"floor"`
	Linked   time.Time `json:"linked"`
}

// BuildingLinkView is the link as the dashboard and the phones see it.
type BuildingLinkView struct {
	Linked   bool            `json:"linked"`
	Building string          `json:"building,omitempty"`
	Name     string          `json:"name,omitempty"`
	Floor    int             `json:"floor"`
	URL      string          `json:"url,omitempty"`
	Online   bool            `json:"online"`
	Error    string          `json:"error,omitempty"`
	Removed  bool            `json:"removed,omitempty"`
	Alarms   []BuildingAlarm `json:"alarms"`
	Test     bool            `json:"test"`
}

type buildingLink struct {
	mu      sync.Mutex
	path    string
	saved   *linkSaved
	gen     int // a new link or an unlink stops the running connection
	cancel  context.CancelFunc
	online  bool
	err     string
	removed bool
	warn    buildingWarning
	wake    chan struct{}
}

func newBuildingLink(path string) *buildingLink {
	l := &buildingLink{path: path, wake: make(chan struct{}, 1)}
	if path == "" {
		return l
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("building link: could not read %s: %v", path, err)
		}
		return l
	}
	var saved linkSaved
	if err := json.Unmarshal(raw, &saved); err != nil || saved.URL == "" || saved.Key == "" || saved.ID == "" {
		log.Printf("building link: %s is not a link, ignoring it", path)
		return l
	}
	l.saved = &saved
	return l
}

func (l *buildingLink) view() *BuildingLinkView {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	v := &BuildingLinkView{Alarms: []BuildingAlarm{}}
	if l.saved == nil {
		return v
	}
	v.Linked, v.Building, v.Name, v.Floor, v.URL = true, l.saved.Building, l.saved.Name, l.saved.Floor, l.saved.URL
	v.Online, v.Error, v.Removed = l.online, l.err, l.removed
	if l.online {
		v.Alarms, v.Test = append(v.Alarms, l.warn.Alarms...), l.warn.Test
	}
	return v
}

// set links to a building (or unlinks, with nil) and stops the connection
// to the one before.
func (l *buildingLink) set(saved *linkSaved) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.path != "" {
		if saved == nil {
			if err := os.Remove(l.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		} else {
			raw, _ := json.MarshalIndent(saved, "", "  ")
			tmp := l.path + ".tmp"
			err := os.WriteFile(tmp, raw, 0o600)
			if err == nil {
				err = os.Rename(tmp, l.path)
			}
			if err != nil {
				return err
			}
		}
	}
	l.saved, l.gen = saved, l.gen+1
	l.online, l.err, l.removed, l.warn = false, "", false, buildingWarning{}
	if l.cancel != nil {
		l.cancel()
	}
	select {
	case l.wake <- struct{}{}:
	default:
	}
	return nil
}

func (l *buildingLink) current() (*linkSaved, int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.saved, l.gen, l.removed
}

// start notes the connection for gen, unless a new link came in between.
func (l *buildingLink) start(gen int, cancel context.CancelFunc) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if gen != l.gen {
		return false
	}
	l.cancel = cancel
	return true
}

// state records how the connection for gen stands; it says whether that
// changed what the screen shows.
func (l *buildingLink) state(gen int, online bool, err error, removed bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if gen != l.gen {
		return false
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	changed := l.online != online || l.err != msg || l.removed != removed
	l.online, l.err, l.removed = online, msg, removed
	if !online {
		l.warn = buildingWarning{}
	}
	return changed
}

func (l *buildingLink) setWarning(gen int, w buildingWarning) (buildingWarning, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if gen != l.gen {
		return buildingWarning{}, false
	}
	prev := l.warn
	l.warn = w
	return prev, true
}

func (l *buildingLink) sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-l.wake:
	case <-t.C:
	}
}

// pushState sends the home's state at once (the link changes without any
// Arduino frame).
func (s *Server) pushState() {
	if s.sse != nil && s.home != nil {
		s.sse.Broadcast("state", s.BuildState())
	}
}

// RunBuildingLink keeps this home connected to its building, if it has one.
func (s *Server) RunBuildingLink(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		saved, gen, removed := s.link.current()
		if saved == nil || removed {
			s.link.sleep(ctx, time.Hour)
			continue
		}
		lctx, cancel := context.WithCancel(ctx)
		if !s.link.start(gen, cancel) {
			cancel()
			continue
		}
		began := time.Now()
		err := s.buildingSession(lctx, gen, saved)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if _, now, _ := s.link.current(); now != gen {
			backoff = time.Second
			continue
		}
		if errors.Is(err, errPeerRemoved) {
			if s.link.state(gen, false, errors.New("the building removed this apartment: link it again with a new code"), true) {
				s.events.Add(events.LevelWarn, "building", "The building removed this apartment: link it again with a new code from the building's screen", nil)
				s.pushState()
			}
			continue
		}
		if time.Since(began) > time.Minute {
			backoff = time.Second
		}
		if s.link.state(gen, false, err, false) {
			s.events.Add(events.LevelWarn, "building", "No link to the building ("+err.Error()+"): the home works on, without the neighbours' warning", nil)
			s.pushState()
		}
		s.link.sleep(ctx, backoff)
		backoff = min(backoff*2, linkMaxBackoff)
	}
}

// buildingSession is one sealed connection to the building: its warning
// stream, and the reports, until something breaks.
func (s *Server) buildingSession(ctx context.Context, gen int, saved *linkSaved) error {
	peer, err := b64.DecodeString(saved.Key)
	if err != nil {
		return errors.New("the saved building key is damaged: link it again")
	}
	c, err := newSecClient(saved.URL, s.hubKey, peer, saved.ID)
	if err != nil {
		return err
	}
	if err := c.hello(ctx); err != nil {
		return err
	}
	if s.link.state(gen, true, nil, false) {
		s.events.Add(events.LevelInfo, "building", fmt.Sprintf("Connected to the building %q as %s", saved.Building, where(PhoneInfo{Name: saved.Name, Floor: saved.Floor})), nil)
		s.pushState()
	}
	streamDone := make(chan error, 1)
	go func() {
		streamDone <- c.stream(ctx, "/api/stream", aptStreamIdle, func(event string, data []byte) {
			var w buildingWarning
			if event == "warning" && json.Unmarshal(data, &w) == nil {
				s.onBuildingWarning(gen, w)
			}
		})
	}()
	report := func(gas, fire, sim bool) error {
		body := map[string]bool{"gas": gas, "fire": fire, "sim": sim}
		status, _, err := c.call(ctx, http.MethodPost, "/api/apt/report", body)
		if errors.Is(err, errPeerNoSession) {
			if err = c.hello(ctx); err == nil {
				status, _, err = c.call(ctx, http.MethodPost, "/api/apt/report", body)
			}
		}
		if err == nil && status != http.StatusOK {
			err = fmt.Errorf("the building refused the report (%d)", status)
		}
		return err
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var last [3]bool
	var sent time.Time
	for {
		st := s.home.State()
		now := [3]bool{st.Security.GasEmergency, st.Security.HeatAlarm, st.Sim}
		if now != last || time.Since(sent) >= aptReportEvery {
			if err := report(now[0], now[1], now[2]); err != nil {
				return err
			}
			last, sent = now, time.Now()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-streamDone:
			return err
		case <-tick.C:
		}
	}
}

// onBuildingWarning takes the building's warning: the log says what is new,
// the screen and the phones show the rest.
func (s *Server) onBuildingWarning(gen int, w buildingWarning) {
	prev, ok := s.link.setWarning(gen, w)
	if !ok {
		return
	}
	had := map[string]bool{}
	for _, a := range prev.Alarms {
		had[fmt.Sprintf("%s/%d", a.Kind, a.Floor)] = true
	}
	for _, a := range w.Alarms {
		if had[fmt.Sprintf("%s/%d", a.Kind, a.Floor)] {
			continue
		}
		floor := fmt.Sprintf("floor %d", a.Floor)
		if a.Floor == 0 {
			floor = "the ground floor"
		}
		msg := fmt.Sprintf("FIRE in the building, on %s: leave by the stairs, do not take the lift", floor)
		if a.Kind == "gas" {
			msg = fmt.Sprintf("GAS in the building, on %s: no flames or switches, leave by the stairs", floor)
		}
		s.events.Add(events.LevelAlert, "building", msg, map[string]any{"kind": a.Kind, "floor": a.Floor})
	}
	switch {
	case w.Test && !prev.Test:
		s.events.Add(events.LevelInfo, "building", "Test alarm from the building", nil)
	case len(w.Alarms) == 0 && len(prev.Alarms) > 0:
		s.events.Add(events.LevelInfo, "building", "The building's alarm is over", nil)
	}
	s.pushState()
}

// Emergency says whether something is wrong right now, for the alarm lamp:
// gas, fire or an intruder here, or the building's warning (or its test).
func (s *Server) Emergency() bool {
	if sec := s.home.State().Security; sec.GasEmergency || sec.HeatAlarm || sec.Intruder != nil {
		return true
	}
	b := s.link.view()
	return b != nil && (len(b.Alarms) > 0 || b.Test)
}

// normalizeBuildingURL reads the building's address as typed on the screen:
// host or host:port, http:// optional, port 8091 by default.
func normalizeBuildingURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("type the building's address, as its screen shows it")
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("the building's address looks like 192.168.0.50:8091")
	}
	host, port := u.Hostname(), u.Port()
	if port == "" {
		port = defaultBldPort
	}
	return u.Scheme + "://" + net.JoinHostPort(host, port), nil
}

// linkBuilding links this home to a building: from the Pi's screen, with the
// PIN and the code the building's screen shows.
func (s *Server) linkBuilding(w http.ResponseWriter, r *http.Request) {
	var b struct {
		URL  string `json:"url"`
		Code string `json:"code"`
		PIN  string `json:"pin"`
	}
	if !readBody(w, r, &b) {
		return
	}
	if err := s.home.CheckPIN(b.PIN); err != nil {
		writeError(w, http.StatusConflict, "conflict", err.Error())
		return
	}
	base, err := normalizeBuildingURL(b.URL)
	if err == nil {
		var secret, print string
		if secret, print, err = parseLinkCode(b.Code); err == nil {
			var saved *linkSaved
			if saved, err = s.pairWithBuilding(r.Context(), base, secret, print); err == nil {
				if err = s.link.set(saved); err == nil {
					s.events.Add(events.LevelInfo, "building", fmt.Sprintf("Linked to the building %q as %s, from the Pi's screen", saved.Building, where(PhoneInfo{Name: saved.Name, Floor: saved.Floor})), nil)
					s.pushState()
					writeJSON(w, http.StatusOK, map[string]any{"ok": true, "building": saved.Building, "name": saved.Name, "floor": saved.Floor})
					return
				}
			}
		}
	}
	writeError(w, http.StatusConflict, "conflict", err.Error())
}

// pairWithBuilding checks the building's key against the code, then pairs.
func (s *Server) pairWithBuilding(ctx context.Context, base, secret, print string) (*linkSaved, error) {
	ctx, cancel := context.WithTimeout(ctx, linkTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/building/key", nil)
	if err != nil {
		return nil, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the building does not answer at %s: check the address and that the Pi is on the same network", base)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<10))
	res.Body.Close()
	var key struct {
		Name string `json:"name"`
		Key  string `json:"key"`
	}
	if err != nil || res.StatusCode != http.StatusOK || json.Unmarshal(raw, &key) != nil {
		return nil, fmt.Errorf("%s is not a building's alarm hub", base)
	}
	peer, err := b64.DecodeString(key.Key)
	if err != nil || len(peer) != 32 || buildingPrint(peer) != print {
		return nil, errors.New("the code does not match this building's key: check the address and the code (nobody else may answer in its place)")
	}
	c, err := newSecClient(base, s.hubKey, peer, "")
	if err != nil {
		return nil, err
	}
	reply, err := c.pair(ctx, secret, "apartment")
	if err != nil {
		if strings.Contains(err.Error(), "unauthorized") {
			return nil, errors.New("the code is wrong, used or expired: show a new one on the building's screen")
		}
		return nil, err
	}
	str := func(k string) string { v, _ := reply[k].(string); return v }
	floor, _ := reply["floor"].(float64)
	return &linkSaved{URL: base, Key: key.Key, ID: c.id, Building: str("home"), Name: str("name"), Floor: int(floor), Linked: time.Now().UTC()}, nil
}

func (s *Server) unlinkBuilding(w http.ResponseWriter, r *http.Request) {
	var b body
	if !readBody(w, r, &b) {
		return
	}
	if err := s.home.CheckPIN(b.PIN); err != nil {
		writeError(w, http.StatusConflict, "conflict", err.Error())
		return
	}
	if err := s.link.set(nil); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "could not forget the building: "+err.Error())
		return
	}
	s.events.Add(events.LevelInfo, "building", "This home no longer reports to its building (unlinked on the Pi's screen)", nil)
	s.pushState()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
