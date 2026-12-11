package api

import (
	"context"
	"crypto/ecdh"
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

// A phone holds either a token (Hash) or, over the encrypted channel, its own
// key pair (Pub, its public half: securechan.go).
type phone struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Hash     string    `json:"hash,omitempty"` // SHA-256 of the token, never the token
	Pub      string    `json:"pub,omitempty"`  // the phone's X25519 public key
	Paired   time.Time `json:"paired"`
	LastSeen time.Time `json:"last_seen"`
	Floor    int       `json:"floor,omitempty"` // an apartment linked to a building (building.go)
	key      []byte    // the key it shares with this Pi, derived on first use
}

// mapKey files a phone by its token hash, or by its public key.
func (ph *phone) mapKey() string {
	if ph.Pub != "" {
		return "k:" + ph.Pub
	}
	return ph.Hash
}

// PhoneInfo is what clients see of a paired phone: never its token or hash.
type PhoneInfo struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Paired    time.Time `json:"paired"`
	LastSeen  time.Time `json:"last_seen"`
	Encrypted bool      `json:"encrypted"` // talks over the encrypted channel
	Floor     int       `json:"floor,omitempty"`
}

type phoneAuth struct {
	mu     sync.Mutex
	store  string
	phones map[string]*phone   // by mapKey: token hash or public key
	codes  map[string]pairCode // by hash of the code: one for phones, a few for a building
	max    int
	saved  time.Time
	warned time.Time
	now    func() time.Time
}

// pairCode is a pairing code on show. A building's screen names the apartment
// a code is for (name, floor): the apartment's own name for itself is ignored.
type pairCode struct {
	ends  time.Time
	name  string
	floor int
}

func newPhoneAuth(store string) *phoneAuth {
	p := &phoneAuth{store: store, phones: map[string]*phone{}, codes: map[string]pairCode{}, max: maxPhones, now: time.Now}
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
		if ph != nil && ph.ID != "" && (ph.Hash != "") != (ph.Pub != "") {
			p.phones[ph.mapKey()] = ph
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
	ends := p.now().Add(pairCodeTTL)
	p.codes = map[string]pairCode{hashSecret(code): {ends: ends}}
	return code, ends, nil
}

// addCode shows one more code, for the apartment the building's screen
// names: up to maxCodes at once, the oldest giving way.
func (p *phoneAuth) addCode(code, name string, floor int, ttl time.Duration, maxCodes int) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	for h, c := range p.codes {
		if !now.Before(c.ends) {
			delete(p.codes, h)
		}
	}
	for len(p.codes) >= maxCodes {
		oldest := ""
		for h, c := range p.codes {
			if oldest == "" || c.ends.Before(p.codes[oldest].ends) {
				oldest = h
			}
		}
		delete(p.codes, oldest)
	}
	ends := now.Add(ttl)
	p.codes[hashSecret(code)] = pairCode{ends: ends, name: name, floor: floor}
	return ends
}

// takeCodeLocked spends a pairing code on show: it works once.
func (p *phoneAuth) takeCodeLocked(code string) (pairCode, error) {
	h := hashSecret(code)
	c, ok := p.codes[h]
	if code == "" || !ok || !p.now().Before(c.ends) {
		return pairCode{}, errPairCode
	}
	delete(p.codes, h)
	if len(p.phones) >= p.max {
		return c, errPhonesFull
	}
	return c, nil
}

func (p *phoneAuth) addLocked(ph *phone) (*phone, error) {
	id, err := randomString(6)
	if err != nil {
		return nil, err
	}
	now := p.now()
	ph.ID, ph.Paired, ph.LastSeen = "ph_"+id, now, now
	p.phones[ph.mapKey()] = ph
	p.saveLocked()
	return ph, nil
}

// pair trades a pairing code for a new phone's token.
func (p *phoneAuth) pair(code, name string) (string, *phone, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, err := p.takeCodeLocked(code); err != nil {
		return "", nil, err
	}
	token, err := randomString(32)
	if err != nil {
		return "", nil, err
	}
	ph, err := p.addLocked(&phone{Name: cleanPhoneName(name), Hash: hashSecret(token)})
	return token, ph, err
}

// pairKey trades a pairing code for a place for the phone's public key. A
// phone pairing again with the same key keeps its place.
func (p *phoneAuth) pairKey(code, name string, pub []byte) (*phone, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, err := p.takeCodeLocked(code)
	if c.name != "" {
		name = c.name
	}
	if err != nil {
		if old, ok := p.phones["k:"+b64.EncodeToString(pub)]; ok && errors.Is(err, errPhonesFull) {
			return old, nil
		}
		return nil, err
	}
	if old, ok := p.phones["k:"+b64.EncodeToString(pub)]; ok {
		old.Name, old.Floor = cleanPhoneName(name), c.floor
		p.saveLocked()
		return old, nil
	}
	return p.addLocked(&phone{Name: cleanPhoneName(name), Pub: b64.EncodeToString(pub), Floor: c.floor})
}

// info finds one paired phone (or apartment) by id.
func (p *phoneAuth) info(id string) (PhoneInfo, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, ph := range p.phones {
		if ph.ID == id {
			return ph.infoLocked(), true
		}
	}
	return PhoneInfo{}, false
}

func (ph *phone) infoLocked() PhoneInfo {
	return PhoneInfo{ID: ph.ID, Name: ph.Name, Paired: ph.Paired, LastSeen: ph.LastSeen, Encrypted: ph.Pub != "", Floor: ph.Floor}
}

// keyOf finds a phone that pairs with its own key, and the key it shares
// with this Pi.
func (p *phoneAuth) keyOf(id string, hub *ecdh.PrivateKey) (string, []byte, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, ph := range p.phones {
		if ph.ID != id || ph.Pub == "" {
			continue
		}
		if ph.key == nil {
			pub, err := b64.DecodeString(ph.Pub)
			if err != nil {
				return "", nil, false
			}
			if ph.key, err = phoneSecret(hub, pub); err != nil {
				return "", nil, false
			}
		}
		p.touchLocked(ph)
		return ph.Name, ph.key, true
	}
	return "", nil, false
}

// seen says whether a phone is still paired, and its name, and notes that it
// was just heard from.
func (p *phoneAuth) seen(id string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, ph := range p.phones {
		if ph.ID == id {
			p.touchLocked(ph)
			return ph.Name, true
		}
	}
	return "", false
}

// touchLocked keeps last_seen to the minute, saving at most every 10 minutes.
func (p *phoneAuth) touchLocked(ph *phone) {
	if now := p.now(); now.Sub(ph.LastSeen) >= phoneSeenEvery {
		ph.LastSeen = now
		if now.Sub(p.saved) >= phoneSaveEvery {
			p.saveLocked()
		}
	}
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
	p.touchLocked(ph)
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
		out = append(out, ph.infoLocked())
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
	switch {
	case s.sse == nil:
	case s.bld != nil:
		s.sse.Broadcast("state", s.buildingState())
	default:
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
	// key: the Pi's public key, which the phone seals the code to and checks
	// every reply against (securechan.go). The screen is the only way it
	// travels, so no one on the network can stand in for the Pi.
	payload, _ := json.Marshal(struct {
		Type string   `json:"type"`
		V    int      `json:"v"`
		Home string   `json:"home"`
		Hubs []string `json:"hubs"`
		Code string   `json:"code"`
		Key  string   `json:"key"`
	}{pairPayloadTag, 1, s.homeName, hubs, code, b64.EncodeToString(s.hubKey.PublicKey().Bytes())})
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

// pairPhone trades a pairing code for the phone's place: its public key, over
// the encrypted channel, or else a token of its own.
func (s *Server) pairPhone(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Code string `json:"code"`
		Name string `json:"name"`
		Pub  string `json:"pub"`
		Box  string `json:"box"`
	}
	if !readBody(w, r, &b) {
		return
	}
	if b.Pub != "" || b.Box != "" {
		s.pairPhoneKey(w, r, b.Pub, b.Box)
		return
	}
	if s.secureOnly && !isLoopback(r) {
		writeError(w, http.StatusForbidden, "encrypted_only", "this home accepts only encrypted phones: update the app")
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

// pairPhoneKey pairs a phone that brings its own key: the code arrives sealed
// to the Pi's key, and the reply is sealed back, so only this Pi can answer.
func (s *Server) pairPhoneKey(w http.ResponseWriter, r *http.Request, pubText, boxText string) {
	pub, err1 := b64.DecodeString(pubText)
	box, err2 := b64.DecodeString(boxText)
	var key []byte
	err := errors.Join(err1, err2)
	if err == nil {
		key, err = phoneSecret(s.hubKey, pub)
	}
	var sealed struct {
		Code string `json:"code"`
		Name string `json:"name"`
	}
	if err == nil {
		var pt []byte
		if pt, err = open(key, box, []byte(secLabelPair), pub); err == nil {
			err = json.Unmarshal(pt, &sealed)
		}
	}
	var ph *phone
	if err == nil {
		ph, err = s.phones.pairKey(sealed.Code, sealed.Name, pub)
	} else {
		err = errPairCode
	}
	switch {
	case errors.Is(err, errPairCode):
		if s.phones.shouldWarn() {
			s.events.Add(events.LevelWarn, "security", "A phone tried to pair with a wrong, used or expired code from "+clientIP(r), nil)
		}
		writeError(w, http.StatusUnauthorized, "unauthorized", errPairCode.Error())
		return
	case errors.Is(err, errPhonesFull):
		writeError(w, http.StatusConflict, "conflict", err.Error())
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "internal_error", "could not pair the phone")
		return
	}
	msg := fmt.Sprintf("Phone %q paired with its own key (encrypted) from %s", ph.Name, clientIP(r))
	paired := map[string]any{"id": ph.ID, "name": ph.Name, "home": s.homeName}
	if s.bld != nil {
		msg = fmt.Sprintf("%s linked to the building with its own key (encrypted) from %s", where(ph.infoLocked()), clientIP(r))
		paired["floor"] = ph.Floor
	}
	s.events.Add(events.LevelInfo, "security", msg, nil)
	s.pushPhones()
	reply, _ := json.Marshal(paired)
	writeJSON(w, http.StatusOK, map[string]string{"id": ph.ID, "box": b64.EncodeToString(seal(key, reply, []byte(secLabelPaired), pub))})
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
	s.sessions.dropPhone(r.PathValue("id"))
	s.events.Add(events.LevelInfo, "security", fmt.Sprintf("Phone %q removed by %s", name, who(r)), nil)
	s.pushPhones()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
