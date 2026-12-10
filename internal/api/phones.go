package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"rsc.io/qr"

	"smarthome/internal/events"
)

// Phones pair with the hub through a QR code on the Pi's screen
// (docs/API_CONTRACT.md §2.1). Each phone gets its own token, which the hub
// keeps only as a hash, so one lost phone can be removed without touching the
// others. SMARTHOME_API_TOKEN keeps working until the phone app pairs instead.
//
//   - On the Pi's screen, with the admin PIN, the dashboard asks for a
//     pairing code (POST /api/phones/pairing): random, good for one phone and
//     two minutes; a new code cancels the one before. The screen shows it as
//     a QR code, with this home's name and the addresses phones can reach.
//   - The phone scans it and trades the code for its token (POST /api/pair,
//     the one route a phone reaches without a token), then sends the token as
//     Authorization: Bearer, like SMARTHOME_API_TOKEN today.
//   - Removing a phone (POST /api/phones/{id}/remove, admin PIN) ends its
//     token at once. data/phones.json (0600) keeps names and token hashes.

const (
	pairCodeTTL    = 2 * time.Minute
	maxPhones      = 20
	phoneNameMax   = 40
	phoneSaveEvery = 10 * time.Minute
	phoneSeenEvery = time.Minute
	pairWarnEvery  = 30 * time.Second
	pairPayloadTag = "smarthome-pair"
)

var (
	errPairCode   = errors.New("the pairing code is wrong, used or expired: show a new QR code on the Pi's screen")
	errPhonesFull = fmt.Errorf("%d phones are paired already: remove one first", maxPhones)
	errNoPhone    = errors.New("no such phone")
)

type phone struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Hash     string    `json:"hash"` // SHA-256 of the token, never the token
	Paired   time.Time `json:"paired"`
	LastSeen time.Time `json:"last_seen"`
}

// PhoneInfo is what clients see of a paired phone: never its token or hash.
type PhoneInfo struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Paired   time.Time `json:"paired"`
	LastSeen time.Time `json:"last_seen"`
}

type phoneAuth struct {
	mu       sync.Mutex
	store    string
	phones   map[string]*phone // by token hash
	code     string            // hash of the one pairing code on show
	codeEnds time.Time
	saved    time.Time
	warned   time.Time
	now      func() time.Time
}

func newPhoneAuth(store string) *phoneAuth {
	p := &phoneAuth{store: store, phones: map[string]*phone{}, now: time.Now}
	if store == "" {
		return p
	}
	raw, err := os.ReadFile(store)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("phones: could not read %s: %v", store, err)
		}
		return p
	}
	var list []*phone
	if err := json.Unmarshal(raw, &list); err != nil {
		log.Printf("phones: could not read %s: %v", store, err)
		return p
	}
	for _, ph := range list {
		if ph != nil && ph.Hash != "" && ph.ID != "" {
			p.phones[ph.Hash] = ph
		}
	}
	return p
}

func hashSecret(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func randomString(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// newCode makes the pairing code the screen shows, cancelling any before it.
func (p *phoneAuth) newCode() (string, time.Time, error) {
	code, err := randomString(16)
	if err != nil {
		return "", time.Time{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.code, p.codeEnds = hashSecret(code), p.now().Add(pairCodeTTL)
	return code, p.codeEnds, nil
}

// pair trades a pairing code for a new phone's token. A code works once.
func (p *phoneAuth) pair(code, name string) (string, *phone, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.code == "" || code == "" || !p.now().Before(p.codeEnds) || hashSecret(code) != p.code {
		return "", nil, errPairCode
	}
	p.code = ""
	if len(p.phones) >= maxPhones {
		return "", nil, errPhonesFull
	}
	token, err := randomString(32)
	if err != nil {
		return "", nil, err
	}
	id, err := randomString(6)
	if err != nil {
		return "", nil, err
	}
	now := p.now()
	ph := &phone{ID: "ph_" + id, Name: cleanPhoneName(name), Hash: hashSecret(token), Paired: now, LastSeen: now}
	p.phones[ph.Hash] = ph
	p.saveLocked()
	return token, ph, nil
}

// authorize finds the phone a token belongs to and notes that it was seen.
func (p *phoneAuth) authorize(token string) (string, bool) {
	if token == "" {
		return "", false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	ph, ok := p.phones[hashSecret(token)]
	if !ok {
		return "", false
	}
	if now := p.now(); now.Sub(ph.LastSeen) >= phoneSeenEvery {
		ph.LastSeen = now
		if now.Sub(p.saved) >= phoneSaveEvery {
			p.saveLocked()
		}
	}
	return ph.Name, true
}

func (p *phoneAuth) remove(id string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for hash, ph := range p.phones {
		if ph.ID == id {
			delete(p.phones, hash)
			p.saveLocked()
			return ph.Name, nil
		}
	}
	return "", errNoPhone
}

func (p *phoneAuth) list() []PhoneInfo {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]PhoneInfo, 0, len(p.phones))
	for _, ph := range p.phones {
		out = append(out, PhoneInfo{ID: ph.ID, Name: ph.Name, Paired: ph.Paired, LastSeen: ph.LastSeen})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Paired.Before(out[j].Paired) })
	return out
}

func (p *phoneAuth) shouldWarn() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if now := p.now(); now.Sub(p.warned) >= pairWarnEvery {
		p.warned = now
		return true
	}
	return false
}

func (p *phoneAuth) saveLocked() {
	p.saved = p.now()
	if p.store == "" {
		return
	}
	list := make([]*phone, 0, len(p.phones))
	for _, ph := range p.phones {
		list = append(list, ph)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Paired.Before(list[j].Paired) })
	raw, err := json.Marshal(list)
	if err == nil {
		tmp := p.store + ".tmp"
		if err = os.WriteFile(tmp, raw, 0o600); err == nil {
			err = os.Rename(tmp, p.store)
		}
	}
	if err != nil {
		log.Printf("phones: could not keep the paired phones: %v", err)
	}
}

// cleanPhoneName keeps a name readable in the dashboard and the log.
func cleanPhoneName(name string) string {
	name = strings.Join(strings.FieldsFunc(name, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	if r := []rune(name); len(r) > phoneNameMax {
		name = strings.TrimSpace(string(r[:phoneNameMax]))
	}
	if name == "" {
		return "Phone"
	}
	return name
}

// phoneURLs lists the addresses a phone can reach the hub on: every listen
// address but loopback, with a wildcard one opened up into this Pi's own
// network addresses.
func phoneURLs(addrs []string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(host, port string) {
		u := "http://" + net.JoinHostPort(host, port)
		if !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	for _, a := range addrs {
		host, port, err := net.SplitHostPort(a)
		if err != nil {
			continue
		}
		ip := net.ParseIP(host)
		switch {
		case host == "localhost" || (ip != nil && ip.IsLoopback()):
		case host == "" || (ip != nil && ip.IsUnspecified()):
			ifaces, _ := net.InterfaceAddrs()
			for _, ia := range ifaces {
				if n, ok := ia.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
					add(n.IP.String(), port)
				}
			}
		default:
			add(host, port)
		}
	}
	return out
}

// qrPicture is a QR code ready to draw: Size modules a side, Path the dark
// ones as SVG path data, drawn by the dashboard itself (no image to load).
type qrPicture struct {
	Size int    `json:"size"`
	Path string `json:"path"`
}

func drawQR(text string) (qrPicture, error) {
	c, err := qr.Encode(text, qr.M)
	if err != nil {
		return qrPicture{}, err
	}
	var b strings.Builder
	for y := 0; y < c.Size; y++ {
		for x := 0; x < c.Size; {
			if !c.Black(x, y) {
				x++
				continue
			}
			run := 1
			for c.Black(x+run, y) {
				run++
			}
			fmt.Fprintf(&b, "M%d %dh%dv1h-%dz", x, y, run, run)
			x += run
		}
	}
	return qrPicture{Size: c.Size, Path: b.String()}, nil
}

type phoneKey struct{}

// pushPhones sends the state at once, so the screen's list and its QR dialog
// follow a pairing even when nothing else changes (no Arduino frames).
func (s *Server) pushPhones() {
	if s.sse != nil {
		s.sse.Broadcast("state", s.BuildState())
	}
}

// phoneAuthorized lets in a paired phone's token, naming the phone for who().
func (s *Server) phoneAuthorized(r *http.Request, token string) (*http.Request, bool) {
	name, ok := s.phones.authorize(token)
	if !ok {
		return r, false
	}
	return r.WithContext(context.WithValue(r.Context(), phoneKey{}, name)), true
}

// startPairing shows a new pairing code: from the Pi's screen, with the PIN.
func (s *Server) startPairing(w http.ResponseWriter, r *http.Request) {
	var b body
	if !readBody(w, r, &b) {
		return
	}
	if err := s.home.CheckPIN(b.PIN); err != nil {
		writeError(w, http.StatusConflict, "conflict", err.Error())
		return
	}
	hubs := phoneURLs(s.listenAddrs)
	if len(hubs) == 0 {
		writeError(w, http.StatusConflict, "conflict",
			"the hub listens only on 127.0.0.1, so no phone can reach it: add the Pi's LAN or VPN address to SMARTHOME_ADDR")
		return
	}
	code, ends, err := s.phones.newCode()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "could not make a pairing code")
		return
	}
	payload, _ := json.Marshal(struct {
		Type string   `json:"type"`
		V    int      `json:"v"`
		Home string   `json:"home"`
		Hubs []string `json:"hubs"`
		Code string   `json:"code"`
	}{pairPayloadTag, 1, s.homeName, hubs, code})
	pic, err := drawQR(string(payload))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "could not draw the QR code")
		return
	}
	s.events.Add(events.LevelInfo, "security", "QR code to pair a phone shown on the Pi's screen", nil)
	writeJSON(w, http.StatusOK, map[string]any{
		"home": s.homeName, "hubs": hubs, "expires_at": ends.UTC(), "payload": string(payload), "qr": pic,
	})
}

// pairPhone trades a pairing code for the phone's own token.
func (s *Server) pairPhone(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Code string `json:"code"`
		Name string `json:"name"`
	}
	if !readBody(w, r, &b) {
		return
	}
	token, ph, err := s.phones.pair(b.Code, b.Name)
	switch {
	case errors.Is(err, errPairCode):
		if s.phones.shouldWarn() {
			s.events.Add(events.LevelWarn, "security", "A phone tried to pair with a wrong, used or expired code from "+clientIP(r), nil)
		}
		writeError(w, http.StatusUnauthorized, "unauthorized", err.Error())
		return
	case errors.Is(err, errPhonesFull):
		writeError(w, http.StatusConflict, "conflict", err.Error())
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "internal_error", "could not pair the phone")
		return
	}
	s.events.Add(events.LevelInfo, "security", fmt.Sprintf("Phone %q paired from %s", ph.Name, clientIP(r)), nil)
	s.pushPhones()
	writeJSON(w, http.StatusOK, map[string]string{"token": token, "id": ph.ID, "name": ph.Name, "home": s.homeName})
}

// removePhone ends a phone's token at once, with the admin PIN.
func (s *Server) removePhone(w http.ResponseWriter, r *http.Request) {
	var b body
	if !readBody(w, r, &b) {
		return
	}
	if err := s.home.CheckPIN(b.PIN); err != nil {
		writeError(w, http.StatusConflict, "conflict", err.Error())
		return
	}
	name, err := s.phones.remove(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", err.Error())
		return
	}
	s.events.Add(events.LevelInfo, "security", fmt.Sprintf("Phone %q removed by %s", name, who(r)), nil)
	s.pushPhones()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
