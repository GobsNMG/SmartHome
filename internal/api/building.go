package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"smarthome/internal/events"
	"smarthome/internal/hub"
)

// The building's alarm hub (SMARTHOME_MODE=building, docs/BUILDING.md): the
// same program, run once per building (deploy/building, in a container).
//
//   - Apartments link to it over the encrypted channel (securechan.go): the
//     building is to them what the home is to a phone. Each links with a code
//     the building's screen shows, which names the apartment ("Ap. 3", floor
//     1): the apartment's own name for itself never leaves it.
//   - An apartment tells the building three things only: an alarm started,
//     an alarm ended, and that it is alive (POST /api/apt/report, every 30 s
//     and at once on a change). The building warns the others through their
//     sealed stream, with the floor and never the apartment.
//   - The building can reach nothing in an apartment: the apartment opens
//     every connection, and nothing there answers the building.
//   - From the network the building answers only the encrypted channel. Its
//     screen opens on its own computer only, with the building's PIN.

const (
	aptCodeTTL      = 10 * time.Minute
	aptMaxCodes     = 10
	maxApartments   = 200
	aptOfflineAfter = 75 * time.Second
	bldTestFor      = 2 * time.Minute
	bldPINFails     = 5
	bldPINBlock     = time.Minute
	bldSweepEvery   = 5 * time.Second
	labelPrint      = "smarthome/v1/building-print"
	crockford       = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
)

var (
	errBldPIN       = errors.New("wrong PIN")
	errBldPINLocked = errors.New("too many wrong PINs: wait a minute")
	errBldNoPIN     = errors.New("the building has no PIN: set SMARTHOME_PIN")
)

// BuildingServerConfig configures a building's alarm hub.
type BuildingServerConfig struct {
	Events     *events.EventLog
	SSE        *SSEHub
	WebFS      fs.FS
	WebVersion string
	DataDir    string // "" = memory only (tests)
	Name       string // the building's name, e.g. "Bloc A"
	PIN        string
	// PublicURL is the address apartments reach it on, shown with each code
	// (in a container the hub cannot know it).
	PublicURL string
	Addrs     []string
}

func NewBuildingServer(cfg BuildingServerConfig) *Server {
	store := func(name string) string {
		if cfg.DataDir == "" {
			return ""
		}
		return filepath.Join(cfg.DataDir, name)
	}
	sse := cfg.SSE
	if sse == nil {
		sse = NewSSEHub(20)
	}
	name := cfg.Name
	if name == "" {
		name = "Building"
	}
	apts := newPhoneAuth(store("apartments.json"))
	apts.max = maxApartments
	b := &building{live: map[string]*aptLive{}, changed: make(chan struct{}), now: time.Now, publicURL: cfg.PublicURL}
	if cfg.PIN != "" {
		b.pinHash, b.pinSet = hub.HashPIN(cfg.PIN), true
	}
	return &Server{
		events:      cfg.Events,
		sse:         sse,
		webFS:       cfg.WebFS,
		webVersion:  cfg.WebVersion,
		kiosk:       newKioskAuth("", "", store("screen_sessions.json")),
		phones:      apts,
		homeName:    name,
		listenAddrs: cfg.Addrs,
		hubKey:      loadHubKey(store("hub_key")),
		sessions:    newSecSessions(),
		secureOnly:  true,
		bld:         b,
	}
}

// ------------------------------------------------------------------ state

type aptLive struct {
	seen   time.Time
	online bool
	sim    bool
	gas    time.Time // zero = no gas alarm
	fire   time.Time // zero = no fire alarm
}

type building struct {
	mu        sync.Mutex
	pinHash   [32]byte
	pinSet    bool
	pinFails  int
	pinBlock  time.Time
	publicURL string
	live      map[string]*aptLive // by apartment id
	test      time.Time           // a test alarm since (zero = none)
	ackAt     time.Time           // the screen heard the alarms up to here
	changed   chan struct{}       // closed and replaced on every change
	now       func() time.Time
}

type bldNote struct{ level, kind, msg string }

func (b *building) changedLocked() {
	close(b.changed)
	b.changed = make(chan struct{})
}

func (b *building) watch() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.changed
}

func (b *building) checkPIN(pin string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.pinSet {
		return errBldNoPIN
	}
	now := b.now()
	if now.Before(b.pinBlock) {
		return errBldPINLocked
	}
	got := hub.HashPIN(pin)
	if subtle.ConstantTimeCompare(b.pinHash[:], got[:]) == 1 {
		b.pinFails = 0
		return nil
	}
	if b.pinFails++; b.pinFails >= bldPINFails {
		b.pinFails, b.pinBlock = 0, now.Add(bldPINBlock)
		return errBldPINLocked
	}
	return errBldPIN
}

// where names an apartment in the building's log: "Ap. 3 (floor 1)".
func where(a PhoneInfo) string {
	if a.Floor == 0 {
		return a.Name + " (ground floor)"
	}
	return fmt.Sprintf("%s (floor %d)", a.Name, a.Floor)
}

// report takes an apartment's report: alive, and its two alarms.
func (b *building) report(a PhoneInfo, gas, fire, sim bool) []bldNote {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	var notes []bldNote
	l, known := b.live[a.ID]
	if !known {
		l = &aptLive{}
		b.live[a.ID] = l
	}
	changed := !known || !l.online || l.sim != sim
	if known && !l.online {
		notes = append(notes, bldNote{events.LevelInfo, "building", where(a) + " answers again"})
	}
	l.seen, l.online, l.sim = now, true, sim
	for _, alarm := range []struct {
		on    bool
		since *time.Time
		kind  string
		word  string
	}{{gas, &l.gas, "gas", "GAS"}, {fire, &l.fire, "fire", "FIRE"}} {
		switch {
		case alarm.on && alarm.since.IsZero():
			*alarm.since, changed = now, true
			notes = append(notes, bldNote{events.LevelAlert, alarm.kind,
				fmt.Sprintf("%s in %s — every other apartment is warned", alarm.word, where(a))})
		case !alarm.on && !alarm.since.IsZero():
			*alarm.since, changed = time.Time{}, true
			notes = append(notes, bldNote{events.LevelInfo, alarm.kind,
				fmt.Sprintf("%s: the %s alarm is over", where(a), alarm.kind)})
		}
	}
	if changed {
		b.changedLocked()
	}
	return notes
}

// sweep notes apartments that stopped answering, and ends a forgotten test.
func (b *building) sweep(infos map[string]PhoneInfo) []bldNote {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	var notes []bldNote
	changed := false
	for id, l := range b.live {
		a, ok := infos[id]
		if !ok {
			delete(b.live, id)
			changed = true
			continue
		}
		if l.online && now.Sub(l.seen) > aptOfflineAfter {
			l.online, changed = false, true
			msg := where(a) + " stopped answering"
			if !l.fire.IsZero() || !l.gas.IsZero() {
				msg += " during an alarm: send help"
			}
			notes = append(notes, bldNote{events.LevelWarn, "building", msg})
		}
	}
	if !b.test.IsZero() && now.Sub(b.test) > bldTestFor {
		b.test, changed = time.Time{}, true
		notes = append(notes, bldNote{events.LevelInfo, "building", "Test alarm over"})
	}
	if changed {
		b.changedLocked()
	}
	return notes
}

func (b *building) forget(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.live, id)
	b.changedLocked()
}

func (b *building) setTest(on bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if on == !b.test.IsZero() {
		return false
	}
	b.test = time.Time{}
	if on {
		b.test = b.now()
	}
	b.changedLocked()
	return true
}

func (b *building) ack() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ackAt = b.now()
	b.changedLocked()
}

// BuildingAlarm is an alarm as the other apartments hear of it: the kind and
// the floor, never the apartment.
type BuildingAlarm struct {
	Kind  string    `json:"kind"` // fire, gas
	Floor int       `json:"floor"`
	Since time.Time `json:"since"`
}

// buildingWarning is what the building sends an apartment on its stream.
type buildingWarning struct {
	Building string          `json:"building"`
	Alarms   []BuildingAlarm `json:"alarms"`
	Test     bool            `json:"test"`
}

// warningFor lists the alarms of every apartment but this one, one per kind
// and floor.
func (b *building) warningFor(id, name string, infos map[string]PhoneInfo) buildingWarning {
	b.mu.Lock()
	defer b.mu.Unlock()
	w := buildingWarning{Building: name, Alarms: []BuildingAlarm{}, Test: !b.test.IsZero()}
	seen := map[string]int{}
	for other, l := range b.live {
		a, ok := infos[other]
		if other == id || !ok {
			continue
		}
		for _, x := range []struct {
			kind  string
			since time.Time
		}{{"fire", l.fire}, {"gas", l.gas}} {
			if x.since.IsZero() {
				continue
			}
			k := fmt.Sprintf("%s/%d", x.kind, a.Floor)
			if i, ok := seen[k]; ok {
				if x.since.Before(w.Alarms[i].Since) {
					w.Alarms[i].Since = x.since
				}
				continue
			}
			seen[k] = len(w.Alarms)
			w.Alarms = append(w.Alarms, BuildingAlarm{Kind: x.kind, Floor: a.Floor, Since: x.since.UTC()})
		}
	}
	sort.Slice(w.Alarms, func(i, j int) bool { return w.Alarms[i].Since.Before(w.Alarms[j].Since) })
	return w
}

// AptView is an apartment on the building's screen.
type AptView struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Floor    int        `json:"floor"`
	Linked   time.Time  `json:"linked"`
	LastSeen *time.Time `json:"last_seen,omitempty"`
	Online   bool       `json:"online"`
	Sim      bool       `json:"sim"`
	Gas      *time.Time `json:"gas,omitempty"`
	Fire     *time.Time `json:"fire,omitempty"`
}

// BuildingState is what the building's screen shows.
type BuildingState struct {
	Mode       string     `json:"mode"` // "building"
	Name       string     `json:"name"`
	Now        time.Time  `json:"now"`
	URL        string     `json:"url,omitempty"`
	Apartments []AptView  `json:"apartments"`
	Test       *time.Time `json:"test,omitempty"`
	Unacked    bool       `json:"unacked"` // an alarm the screen has not heard yet
}

func stamp(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

func (s *Server) aptInfos() map[string]PhoneInfo {
	out := map[string]PhoneInfo{}
	for _, a := range s.phones.list() {
		out[a.ID] = a
	}
	return out
}

func (s *Server) buildingState() BuildingState {
	list := s.phones.list()
	b := s.bld
	b.mu.Lock()
	defer b.mu.Unlock()
	st := BuildingState{Mode: "building", Name: s.homeName, Now: b.now().UTC(), URL: s.buildingURL(), Apartments: []AptView{}, Test: stamp(b.test)}
	for _, a := range list {
		v := AptView{ID: a.ID, Name: a.Name, Floor: a.Floor, Linked: a.Paired.UTC()}
		if l, ok := b.live[a.ID]; ok {
			v.LastSeen, v.Online, v.Sim, v.Gas, v.Fire = stamp(l.seen), l.online, l.sim, stamp(l.gas), stamp(l.fire)
			for _, t := range []time.Time{l.gas, l.fire} {
				if !t.IsZero() && t.After(b.ackAt) {
					st.Unacked = true
				}
			}
		}
		st.Apartments = append(st.Apartments, v)
	}
	sort.SliceStable(st.Apartments, func(i, j int) bool {
		x, y := st.Apartments[i], st.Apartments[j]
		if x.Floor != y.Floor {
			return x.Floor < y.Floor
		}
		if len(x.Name) != len(y.Name) {
			return len(x.Name) < len(y.Name) // "Ap. 9" before "Ap. 10"
		}
		return x.Name < y.Name
	})
	return st
}

// buildingURL is the address shown with each code.
func (s *Server) buildingURL() string {
	if s.bld.publicURL != "" {
		return s.bld.publicURL
	}
	if urls := phoneURLs(s.listenAddrs); len(urls) > 0 {
		return urls[0]
	}
	return ""
}

func (s *Server) noteAll(notes []bldNote) {
	for _, n := range notes {
		s.events.Add(n.level, n.kind, n.msg, nil)
	}
}

// RunBuilding pushes the building's state to its screen on every change and
// notes apartments that stop answering.
func (s *Server) RunBuilding(ctx context.Context) {
	tick := time.NewTicker(bldSweepEvery)
	defer tick.Stop()
	for {
		changed := s.bld.watch()
		select {
		case <-ctx.Done():
			return
		case <-changed:
			s.sse.Broadcast("state", s.buildingState())
		case <-tick.C:
			s.noteAll(s.bld.sweep(s.aptInfos()))
		}
	}
}

// ------------------------------------------------------------------ link codes

// crockfordEncode writes bytes as Crockford base32: no I, L, O or U, so a
// code reads and types without doubt.
func crockfordEncode(b []byte) string {
	var out strings.Builder
	var acc uint64
	bits := 0
	for _, c := range b {
		acc = acc<<8 | uint64(c)
		bits += 8
		for bits >= 5 {
			bits -= 5
			out.WriteByte(crockford[(acc>>bits)&31])
		}
	}
	if bits > 0 {
		out.WriteByte(crockford[(acc<<(5-bits))&31])
	}
	return out.String()
}

// buildingPrint is 40 bits of the building's key, the second half of every
// link code: the apartment checks the key it is given against it, so nobody
// on the network can stand in for the building.
func buildingPrint(pub []byte) string {
	sum := sha256.Sum256(append([]byte(labelPrint), pub...))
	return crockfordEncode(sum[:5])
}

func formatLinkCode(raw string) string {
	var parts []string
	for i := 0; i < len(raw); i += 4 {
		parts = append(parts, raw[i:min(i+4, len(raw))])
	}
	return strings.Join(parts, "-")
}

// parseLinkCode reads a typed code: the one-time secret, then the print of
// the building's key. Case, dashes and spaces do not matter; O reads as 0,
// I and L as 1.
func parseLinkCode(code string) (secret, print string, err error) {
	var b strings.Builder
	for _, r := range strings.ToUpper(code) {
		switch {
		case r == '-' || r == ' ' || r == '_':
		case r == 'O':
			b.WriteByte('0')
		case r == 'I' || r == 'L':
			b.WriteByte('1')
		case r < 128 && strings.ContainsRune(crockford, r):
			b.WriteRune(r)
		default:
			return "", "", errors.New("the code has a character that is not in it: check it on the building's screen")
		}
	}
	if raw := b.String(); len(raw) == 16 {
		return raw[:8], raw[8:], nil
	}
	return "", "", errors.New("the code has 16 characters, as XXXX-XXXX-XXXX-XXXX")
}

// ------------------------------------------------------------------ routes

var aptOpen = map[string]bool{"/api/pair": true, "/api/s/hello": true, "/api/s": true, "/api/s/stream": true}

func (s *Server) buildingHandler() http.Handler {
	// What an apartment reaches inside the encrypted channel: its report.
	apt := http.NewServeMux()
	apt.HandleFunc("POST /api/apt/report", s.withJSONDeadline(s.aptReport))
	apt.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "a building takes only its apartments' reports")
	})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", s.withJSONDeadline(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "mode": "building", "backend_ok": true, "timestamp": time.Now().UTC().Format(time.RFC3339)})
	}))
	mux.HandleFunc("GET /api/building/key", s.withJSONDeadline(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"name": s.homeName, "key": b64.EncodeToString(s.hubKey.PublicKey().Bytes())})
	}))
	mux.HandleFunc("POST /api/pair", s.withJSONDeadline(s.pairApartment))
	mux.HandleFunc("POST /api/s/hello", s.withJSONDeadline(s.secHello))
	mux.HandleFunc("POST /api/s", s.withJSONDeadline(s.tunnel(apt)))
	mux.HandleFunc("POST /api/s/stream", s.aptStream)

	// The building's own screen.
	mux.HandleFunc("POST /api/auth/pin-session", s.withJSONDeadline(s.openPINSession))
	mux.HandleFunc("GET /api/state", s.withJSONDeadline(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, s.buildingState())
	}))
	mux.HandleFunc("GET /api/stream", s.stream)
	mux.HandleFunc("GET /api/events", s.withJSONDeadline(s.listEvents(false)))
	mux.HandleFunc("GET /api/alerts", s.withJSONDeadline(s.listEvents(true)))
	mux.HandleFunc("POST /api/building/apartments/code", s.withJSONDeadline(s.newApartmentCode))
	mux.HandleFunc("POST /api/building/apartments/{id}/remove", s.withJSONDeadline(s.removeApartment))
	mux.HandleFunc("POST /api/building/ack", s.withJSONDeadline(func(w http.ResponseWriter, r *http.Request) {
		s.bld.ack()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("POST /api/building/test", s.withJSONDeadline(s.testAlarm))
	mux.HandleFunc("/api/", s.withJSONDeadline(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "API endpoint not found")
	}))
	if s.webFS != nil {
		static := http.FileServerFS(s.webFS)
		mux.Handle("/", s.withJSONDeadline(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api" {
				writeError(w, http.StatusNotFound, "not_found", "API endpoint not found")
				return
			}
			static.ServeHTTP(w, r)
		}))
	}
	return s.buildingSecure(mux)
}

// buildingSecure: from the network, only the encrypted channel (and the two
// public reads apartments link with); the screen, from this computer only,
// with the session it opened with the PIN.
func (s *Server) buildingSecure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		if !strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/api" {
			if !isLoopback(r) {
				writeError(w, http.StatusNotFound, "not_found", "the building's screen opens only on its own computer")
				return
			}
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "only GET and HEAD are allowed on static routes")
				return
			}
			h.Set("Content-Security-Policy", dashboardCSP)
			if strings.HasPrefix(r.URL.Path, "/assets/") {
				h.Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				h.Set("Cache-Control", "no-cache")
			}
			next.ServeHTTP(w, r)
			return
		}
		h.Set("Cache-Control", "no-store")
		public := r.Method == http.MethodGet && (r.URL.Path == "/api/health" || r.URL.Path == "/api/building/key")
		own := r.Method == http.MethodPost && aptOpen[r.URL.Path]
		switch {
		case public || own:
		case !isLoopback(r):
			writeError(w, http.StatusForbidden, "encrypted_only", "from the network a building answers its apartments only, over the encrypted channel")
			return
		case r.Method == http.MethodPost && r.URL.Path == "/api/auth/pin-session":
		default:
			var ok bool
			if r, ok = s.kioskAuthorized(r); !ok {
				writeError(w, http.StatusUnauthorized, "unauthorized", "sign in on the building's screen with its PIN")
				return
			}
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("X-Smarthome") != "1" {
			writeError(w, http.StatusForbidden, "forbidden", "missing X-Smarthome header")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// pairApartment links an apartment that brings its own key; nothing else
// pairs with a building.
func (s *Server) pairApartment(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Code string `json:"code"`
		Name string `json:"name"`
		Pub  string `json:"pub"`
		Box  string `json:"box"`
	}
	if !readBody(w, r, &b) {
		return
	}
	if b.Pub == "" || b.Box == "" {
		writeError(w, http.StatusForbidden, "encrypted_only", "apartments link with their own key only")
		return
	}
	s.pairPhoneKey(w, r, b.Pub, b.Box)
}

// openPINSession signs the building's screen in: from this computer, with the PIN.
func (s *Server) openPINSession(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeError(w, http.StatusForbidden, "forbidden", "the building's screen opens only on its own computer")
		return
	}
	var b body
	if !readBody(w, r, &b) {
		return
	}
	if err := s.bld.checkPIN(b.PIN); err != nil {
		if errors.Is(err, errBldPINLocked) {
			s.warnSecure("5 wrong PINs on the building's screen: PIN entry blocked for a minute")
		}
		writeError(w, http.StatusUnauthorized, "wrong_pin", err.Error())
		return
	}
	id, err := s.kiosk.open()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "could not open the session")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: kioskCookie, Value: id, Path: "/api", HttpOnly: true, SameSite: http.SameSiteStrictMode})
	s.events.Add(events.LevelInfo, "security", "The building's screen signed in with the PIN", nil)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// newApartmentCode shows a code that links one apartment, named here.
func (s *Server) newApartmentCode(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Name  string `json:"name"`
		Floor int    `json:"floor"`
		PIN   string `json:"pin"`
	}
	if !readBody(w, r, &b) {
		return
	}
	if err := s.bld.checkPIN(b.PIN); err != nil {
		writeError(w, http.StatusConflict, "conflict", err.Error())
		return
	}
	name := cleanPhoneName(b.Name)
	if strings.TrimSpace(b.Name) == "" || b.Floor < 0 || b.Floor > 200 {
		writeError(w, http.StatusBadRequest, "invalid_request", "give the apartment a name (e.g. Ap. 3) and a floor from 0 to 200")
		return
	}
	raw := make([]byte, 5)
	if _, err := rand.Read(raw); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "could not make a code")
		return
	}
	secret := crockfordEncode(raw)
	ends := s.phones.addCode(secret, name, b.Floor, aptCodeTTL, aptMaxCodes)
	code := formatLinkCode(secret + buildingPrint(s.hubKey.PublicKey().Bytes()))
	s.events.Add(events.LevelInfo, "building", fmt.Sprintf("Code to link %s shown on the building's screen", where(PhoneInfo{Name: name, Floor: b.Floor})), nil)
	writeJSON(w, http.StatusOK, map[string]any{"code": code, "name": name, "floor": b.Floor, "url": s.buildingURL(), "expires_at": ends.UTC()})
}

func (s *Server) removeApartment(w http.ResponseWriter, r *http.Request) {
	var b body
	if !readBody(w, r, &b) {
		return
	}
	if err := s.bld.checkPIN(b.PIN); err != nil {
		writeError(w, http.StatusConflict, "conflict", err.Error())
		return
	}
	id := r.PathValue("id")
	a, ok := s.phones.info(id)
	if _, err := s.phones.remove(id); err != nil || !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such apartment")
		return
	}
	s.sessions.dropPhone(id)
	s.bld.forget(id)
	s.events.Add(events.LevelInfo, "security", where(a)+" removed from the building: its key opens nothing now", nil)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) testAlarm(w http.ResponseWriter, r *http.Request) {
	var b body
	if !readBody(w, r, &b) {
		return
	}
	if s.bld.setTest(b.On) {
		msg := "Test alarm over"
		if b.On {
			msg = "Test alarm sent to every apartment from the building's screen"
		}
		s.events.Add(events.LevelInfo, "building", msg, nil)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// aptReport: an apartment, inside its session, says it is alive and how its
// two alarms stand.
func (s *Server) aptReport(w http.ResponseWriter, r *http.Request) {
	id, _ := r.Context().Value(phoneIDKey{}).(string)
	a, ok := s.phones.info(id)
	if !ok {
		writeError(w, http.StatusUnauthorized, "phone_removed", errSecRemoved.Error())
		return
	}
	var b struct {
		Gas  bool `json:"gas"`
		Fire bool `json:"fire"`
		Sim  bool `json:"sim"`
	}
	if !readBody(w, r, &b) {
		return
	}
	s.noteAll(s.bld.report(a, b.Gas, b.Fire, b.Sim))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// aptStream is an apartment's sealed stream: the building's warning for it
// at once and on every change, and a heartbeat.
func (s *Server) aptStream(w http.ResponseWriter, r *http.Request) {
	sess, seq, in, _, ok := s.readEnvelope(w, r)
	if !ok {
		return
	}
	if in.Method != http.MethodGet || in.url.Path != "/api/stream" {
		writeError(w, http.StatusBadRequest, "bad_envelope", "this route carries only GET /api/stream")
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal_error", "streaming unsupported")
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	var n uint64
	send := func(event string, v any) bool {
		data, _ := json.Marshal(v)
		n++
		box := sess.seal(fmt.Appendf(nil, "event: %s\ndata: %s\n\n", event, data), []byte(secLabelSSE), sess.id[:], u64(seq), u64(n))
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b64.EncodeToString(box)); err != nil {
			return false
		}
		fl.Flush()
		return true
	}
	alive := func() bool { _, ok := s.phones.seen(sess.phoneID); return ok && s.sessions.alive(sess) }
	ping := time.NewTicker(sseHeartbeatPeriod)
	defer ping.Stop()
	last := ""
	for {
		changed := s.bld.watch()
		warn := s.bld.warningFor(sess.phoneID, s.homeName, s.aptInfos())
		if b, _ := json.Marshal(warn); string(b) != last {
			if !send("warning", warn) {
				return
			}
			last = string(b)
		}
		select {
		case <-r.Context().Done():
			return
		case <-changed:
		case now := <-ping.C:
			if !send("heartbeat", map[string]string{"ts": now.UTC().Format(time.RFC3339)}) {
				return
			}
		}
		if !alive() {
			return
		}
	}
}
