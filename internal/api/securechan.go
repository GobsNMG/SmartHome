package api

import (
	"bytes"
	"context"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/chacha20poly1305"

	"smarthome/internal/events"
)

// The encrypted channel (docs/API_CONTRACT.md §2.3): what a phone sends over
// the home's Wi-Fi is sealed end to end, so nobody on the network can read
// or replay it, and the phone knows it talks to this Pi and no other.
//
//   - The Pi has its own X25519 key (data/hub_key, 0600). Its public half
//     travels only in the pairing QR code, on the Pi's screen.
//   - At pairing the phone makes its own X25519 key and sends the public half,
//     with the pairing code sealed to the Pi's key. The Pi keeps the phone's
//     public key, never a password or token.
//   - Both sides derive the same 32-byte key for that phone (X25519 + HKDF).
//     Each connection starts a session (POST /api/s/hello): both sides bring
//     a throwaway X25519 key and fresh randoms, so every session key is new,
//     and traffic recorded today stays sealed even if a key leaks later. The
//     hello and its reply are sealed with the phone's key: each side proves
//     it holds it, and nobody in between can swap the throwaway keys.
//   - Every request is sealed (XChaCha20-Poly1305) with a counter, and goes
//     through POST /api/s to the same routes as before; the reply comes back
//     sealed. Both travel as base64url text, which every phone toolkit sends
//     and reads as is. A counter seen once is refused, so a recorded request cannot be
//     sent again. The live stream comes sealed event by event.
//
// Labels below are part of the protocol: a client must use the same bytes.
const (
	secLabelStatic  = "smarthome/v1/static"
	secLabelPair    = "smarthome/v1/pair"
	secLabelPaired  = "smarthome/v1/paired"
	secLabelHello   = "smarthome/v1/hello"
	secLabelHelloOK = "smarthome/v1/hello-ok"
	secLabelSession = "smarthome/v1/session"
	secLabelReq     = "smarthome/v1/req"
	secLabelRes     = "smarthome/v1/res"
	secLabelSSE     = "smarthome/v1/sse"

	secSessionTTL      = 12 * time.Hour // unused for this long: gone
	secSessionMaxAge   = 24 * time.Hour // then a new hello, with new keys
	secSessionsPerPh   = 4
	secMaxSessions     = 64
	secHelloNonces     = 32
	secMaxEnvelope     = 64 << 10
	secMaxResponse     = 8 << 20
	secReplayWindow    = 64
	secEnvelopeHeadLen = 16 + 8 + chacha20poly1305.NonceSizeX
)

var (
	b64 = base64.RawURLEncoding

	errSecBadBox     = errors.New("sealed data could not be opened")
	errSecNoSession  = errors.New("the session expired: start a new one")
	errSecRemoved    = errors.New("this phone was removed from the home")
	errSecReplay     = errors.New("this request was already received")
	errSecBadRequest = errors.New("malformed encrypted request")
)

// loadHubKey reads the Pi's own key, or makes it once and keeps it (0600).
// Without a data folder (tests) the key lives in memory only. A key file that
// cannot be read is never replaced: the phones paired with it would be lost.
func loadHubKey(path string) *ecdh.PrivateKey {
	keep := path != ""
	if keep {
		raw, err := os.ReadFile(path)
		switch {
		case err == nil:
			if k, err := ecdh.X25519().NewPrivateKey(raw); err == nil {
				return k
			}
			log.Printf("secure channel: %s is not a key, making a new one (phones must pair again)", path)
		case !errors.Is(err, fs.ErrNotExist):
			log.Printf("secure channel: cannot read %s (%v): using a key for this run only; fix the file's owner or mode and restart", path, err)
			keep = false
		}
	}
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		panic("secure channel: no randomness: " + err.Error())
	}
	if keep {
		tmp := path + ".tmp"
		err := os.WriteFile(tmp, k.Bytes(), 0o600)
		if err == nil {
			err = os.Rename(tmp, path)
		}
		if err != nil {
			log.Printf("secure channel: could not keep the Pi's key (%v): phones will have to pair again after a restart", err)
		}
	}
	return k
}

// phoneSecret derives the key one phone shares with this Pi.
func phoneSecret(hub *ecdh.PrivateKey, phonePub []byte) ([]byte, error) {
	pub, err := ecdh.X25519().NewPublicKey(phonePub)
	if err != nil {
		return nil, err
	}
	shared, err := hub.ECDH(pub) // refuses low-order keys
	if err != nil {
		return nil, err
	}
	return hkdf.Key(sha256.New, shared, nil, secLabelStatic+string(hub.PublicKey().Bytes())+string(phonePub), 32)
}

func seal(key, plaintext []byte, aad ...[]byte) []byte {
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		panic(err)
	}
	nonce := make([]byte, chacha20poly1305.NonceSizeX, chacha20poly1305.NonceSizeX+len(plaintext)+aead.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		panic(err)
	}
	return aead.Seal(nonce, nonce, plaintext, bytes.Join(aad, nil))
}

func open(key, box []byte, aad ...[]byte) ([]byte, error) {
	aead, err := chacha20poly1305.NewX(key)
	if err != nil || len(box) < chacha20poly1305.NonceSizeX+aead.Overhead() {
		return nil, errSecBadBox
	}
	pt, err := aead.Open(nil, box[:chacha20poly1305.NonceSizeX], box[chacha20poly1305.NonceSizeX:], bytes.Join(aad, nil))
	if err != nil {
		return nil, errSecBadBox
	}
	return pt, nil
}

func u64(v uint64) []byte { return binary.BigEndian.AppendUint64(nil, v) }

// ------------------------------------------------------------------ sessions

type secSession struct {
	id       [16]byte
	phoneID  string
	key      cipher.AEAD
	created  time.Time
	lastUsed time.Time
	max      uint64 // highest counter accepted
	seen     uint64 // bit i: counter max-i was accepted
}

// accept takes each counter once, in any order within the last 64.
func (s *secSession) accept(seq uint64) bool {
	if seq == 0 {
		return false
	}
	if seq > s.max {
		if shift := seq - s.max; shift >= secReplayWindow {
			s.seen = 0
		} else {
			s.seen <<= shift
		}
		s.seen |= 1
		s.max = seq
		return true
	}
	off := s.max - seq
	if off >= secReplayWindow || s.seen&(1<<off) != 0 {
		return false
	}
	s.seen |= 1 << off
	return true
}

type secSessions struct {
	mu     sync.Mutex
	byID   map[[16]byte]*secSession
	hellos map[string][]string // phone ID -> recent hello randoms
	now    func() time.Time
}

func newSecSessions() *secSessions {
	return &secSessions{byID: map[[16]byte]*secSession{}, hellos: map[string][]string{}, now: time.Now}
}

// start opens a session for a phone that proved its key, dropping its oldest
// session past four and the oldest of all past 64.
func (m *secSessions) start(phoneID string, id [16]byte, key []byte) (*secSession, error) {
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.expireLocked(now)
	s := &secSession{id: id, phoneID: phoneID, key: aead, created: now, lastUsed: now}
	m.byID[id] = s
	for _, limit := range []struct {
		n   int
		own bool
	}{{secSessionsPerPh, true}, {secMaxSessions, false}} {
		for {
			var oldest *secSession
			n := 0
			for _, o := range m.byID {
				if limit.own && o.phoneID != phoneID {
					continue
				}
				n++
				if oldest == nil || o.lastUsed.Before(oldest.lastUsed) {
					oldest = o
				}
			}
			if n <= limit.n {
				break
			}
			delete(m.byID, oldest.id)
		}
	}
	return s, nil
}

func (m *secSessions) expireLocked(now time.Time) {
	for id, s := range m.byID {
		if now.Sub(s.lastUsed) > secSessionTTL || now.Sub(s.created) > secSessionMaxAge {
			delete(m.byID, id)
		}
	}
}

// freshHello refuses a hello random already used by that phone.
func (m *secSessions) freshHello(phoneID, nonce string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, n := range m.hellos[phoneID] {
		if n == nonce {
			return false
		}
	}
	list := append(m.hellos[phoneID], nonce)
	if len(list) > secHelloNonces {
		list = list[len(list)-secHelloNonces:]
	}
	m.hellos[phoneID] = list
	return true
}

// dropPhone ends every session of a removed phone.
func (m *secSessions) dropPhone(phoneID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, s := range m.byID {
		if s.phoneID == phoneID {
			delete(m.byID, id)
		}
	}
	delete(m.hellos, phoneID)
}

// openEnvelope finds the session and opens a sealed request, taking its
// counter only once the seal checks out.
func (m *secSessions) openEnvelope(env []byte) (*secSession, uint64, []byte, error) {
	if len(env) < secEnvelopeHeadLen+chacha20poly1305.Overhead {
		return nil, 0, nil, errSecBadRequest
	}
	var id [16]byte
	copy(id[:], env[:16])
	seq := binary.BigEndian.Uint64(env[16:24])
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.expireLocked(now)
	s, ok := m.byID[id]
	if !ok {
		return nil, 0, nil, errSecNoSession
	}
	pt, err := s.key.Open(nil, env[24:secEnvelopeHeadLen], env[secEnvelopeHeadLen:], bytes.Join([][]byte{[]byte(secLabelReq), id[:], u64(seq)}, nil))
	if err != nil {
		return nil, 0, nil, errSecBadBox
	}
	if !s.accept(seq) {
		return nil, 0, nil, errSecReplay
	}
	s.lastUsed = now
	return s, seq, pt, nil
}

func (m *secSessions) alive(s *secSession) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.byID[s.id]
	if ok {
		s.lastUsed = m.now()
	}
	return ok
}

func (s *secSession) seal(plaintext []byte, aad ...[]byte) []byte {
	nonce := make([]byte, chacha20poly1305.NonceSizeX, chacha20poly1305.NonceSizeX+len(plaintext)+s.key.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		panic(err)
	}
	return s.key.Seal(nonce, nonce, plaintext, bytes.Join(aad, nil))
}

// ------------------------------------------------------------------ handlers

// secHello starts a session: the phone proves its key, the Pi proves its own.
func (s *Server) secHello(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ID    string `json:"id"`
		Nonce string `json:"n"`
		Eph   string `json:"e"`
		Box   string `json:"box"`
	}
	if !readBody(w, r, &b) {
		return
	}
	np, err1 := b64.DecodeString(b.Nonce)
	ep, err2 := b64.DecodeString(b.Eph)
	box, err3 := b64.DecodeString(b.Box)
	ph, key, ok := s.phones.keyOf(b.ID, s.hubKey)
	if err1 != nil || err2 != nil || err3 != nil || len(np) != 32 || !ok {
		s.warnSecure("A phone tried to open an encrypted session with an unknown key from " + clientIP(r))
		writeError(w, http.StatusUnauthorized, "unauthorized", "unknown phone: pair it again")
		return
	}
	phoneEph, err := ecdh.X25519().NewPublicKey(ep)
	if err == nil {
		_, err = open(key, box, []byte(secLabelHello), []byte(b.ID), np, ep)
	}
	if err != nil || !s.sessions.freshHello(b.ID, b.Nonce) {
		s.warnSecure(fmt.Sprintf("Phone %q: an encrypted session was refused (wrong key or replayed) from %s", ph, clientIP(r)))
		writeError(w, http.StatusUnauthorized, "unauthorized", "the session could not be opened")
		return
	}
	// The session key mixes the phone's key with a throwaway exchange and
	// fresh randoms from both sides: new every time, and gone with the session.
	nh := make([]byte, 32)
	var sid [16]byte
	var hubEph *ecdh.PrivateKey
	var dh []byte
	if _, err = rand.Read(nh); err == nil {
		_, err = rand.Read(sid[:])
	}
	if err == nil {
		hubEph, err = ecdh.X25519().GenerateKey(rand.Reader)
	}
	if err == nil {
		dh, err = hubEph.ECDH(phoneEph) // refuses low-order keys
	}
	var he []byte
	if err == nil {
		he = hubEph.PublicKey().Bytes()
		var sk []byte
		info := secLabelSession + string(sid[:]) + string(ep) + string(he)
		sk, err = hkdf.Key(sha256.New, append(append([]byte{}, key...), dh...), append(append([]byte{}, np...), nh...), info, 32)
		if err == nil {
			_, err = s.sessions.start(b.ID, sid, sk)
		}
	}
	if err != nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "the session could not be opened")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"sid": b64.EncodeToString(sid[:]),
		"n":   b64.EncodeToString(nh),
		"e":   b64.EncodeToString(he),
		"box": b64.EncodeToString(seal(key, []byte("ok"), []byte(secLabelHelloOK), []byte(b.ID), np, ep, sid[:], nh, he)),
	})
}

// tunnelBlocked lists what the encrypted channel never reaches: routes kept to
// the Pi's screen, pairing, and the two streams (the live stream has its own
// sealed route; the camera is read frame by frame).
func tunnelBlocked(path string) bool {
	for _, p := range []string{"/api/s", "/api/pair", "/api/auth/", "/api/kiosk/", "/api/phones/pairing", "/api/stream", "/api/camera.mjpg"} {
		if path == p || (strings.HasSuffix(p, "/") && strings.HasPrefix(path, p)) || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

type innerRequest struct {
	Method string          `json:"m"`
	Path   string          `json:"p"`
	Body   json.RawMessage `json:"b,omitempty"`
	url    *url.URL
}

// readEnvelope opens a sealed request and the call inside it.
func (s *Server) readEnvelope(w http.ResponseWriter, r *http.Request) (*secSession, uint64, *innerRequest, string, bool) {
	text, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(b64.EncodedLen(secMaxEnvelope))+2))
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "encrypted request too large")
		return nil, 0, nil, "", false
	}
	env, err := b64.DecodeString(strings.TrimSpace(string(text)))
	if err != nil {
		env = nil // openEnvelope refuses it as malformed
	}
	sess, seq, pt, err := s.sessions.openEnvelope(env)
	switch {
	case errors.Is(err, errSecNoSession):
		writeError(w, http.StatusUnauthorized, "session_expired", err.Error())
		return nil, 0, nil, "", false
	case err != nil:
		s.warnSecure("An encrypted request was refused (" + err.Error() + ") from " + clientIP(r))
		writeError(w, http.StatusBadRequest, "bad_envelope", err.Error())
		return nil, 0, nil, "", false
	}
	name, ok := s.phones.seen(sess.phoneID)
	if !ok {
		s.sessions.dropPhone(sess.phoneID)
		writeError(w, http.StatusUnauthorized, "phone_removed", errSecRemoved.Error())
		return nil, 0, nil, "", false
	}
	var in innerRequest
	if err := json.Unmarshal(pt, &in); err != nil || (in.Method != http.MethodGet && in.Method != http.MethodPost) {
		writeError(w, http.StatusBadRequest, "bad_envelope", errSecBadRequest.Error())
		return nil, 0, nil, "", false
	}
	// Judge the path as the router will see it: decoded and clean.
	u, err := url.ParseRequestURI(in.Path)
	if err != nil || u.Host != "" || u.Scheme != "" || !strings.HasPrefix(u.Path, "/api/") || path.Clean(u.Path) != u.Path {
		writeError(w, http.StatusBadRequest, "bad_envelope", errSecBadRequest.Error())
		return nil, 0, nil, "", false
	}
	in.url = u
	return sess, seq, &in, name, true
}

// tunnel runs one sealed request through the ordinary routes and seals the reply.
func (s *Server) tunnel(routes http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, seq, in, name, ok := s.readEnvelope(w, r)
		if !ok {
			return
		}
		rec := &bufferedResponse{header: http.Header{}, status: http.StatusOK}
		if tunnelBlocked(in.url.Path) {
			writeError(rec, http.StatusForbidden, "forbidden", "not available through the encrypted channel")
		} else {
			// The session already proved which phone this is: the route runs
			// as that phone, as if its token had been checked.
			ctx := context.WithValue(context.WithValue(r.Context(), phoneKey{}, name), phoneIDKey{}, sess.phoneID)
			inner := r.Clone(ctx)
			inner.Method, inner.URL, inner.RequestURI = in.Method, in.url, in.url.RequestURI()
			inner.Body = io.NopCloser(bytes.NewReader(in.Body))
			inner.ContentLength = int64(len(in.Body))
			inner.Header = http.Header{"Content-Type": {"application/json"}, "X-Smarthome": {"1"}}
			routes.ServeHTTP(rec, inner)
		}
		if rec.buf.Len() > secMaxResponse {
			rec = &bufferedResponse{header: http.Header{}, status: http.StatusOK}
			writeError(rec, http.StatusInsufficientStorage, "too_large", "reply too large for the encrypted channel")
		}
		head, _ := json.Marshal(map[string]any{"s": rec.status, "t": rec.header.Get("Content-Type")})
		pt := binary.BigEndian.AppendUint32(make([]byte, 0, 4+len(head)+rec.buf.Len()), uint32(len(head)))
		pt = append(append(pt, head...), rec.buf.Bytes()...)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, b64.EncodeToString(sess.seal(pt, []byte(secLabelRes), sess.id[:], u64(seq))))
	}
}

// secStream is the live stream, each event sealed with its own counter.
func (s *Server) secStream(w http.ResponseWriter, r *http.Request) {
	sess, seq, in, name, ok := s.readEnvelope(w, r)
	if !ok {
		return
	}
	if in.Method != http.MethodGet || in.url.Path != "/api/stream" {
		writeError(w, http.StatusBadRequest, "bad_envelope", "this route carries only GET /api/stream")
		return
	}
	var n uint64
	frame := func(msg []byte) []byte {
		n++
		box := sess.seal(msg, []byte(secLabelSSE), sess.id[:], u64(seq), u64(n))
		return []byte("data: " + b64.EncodeToString(box) + "\n\n")
	}
	alive := func() bool { _, ok := s.phones.seen(sess.phoneID); return ok && s.sessions.alive(sess) }
	s.streamWith(w, r.WithContext(context.WithValue(r.Context(), phoneKey{}, name)), frame, alive)
}

// phoneIDKey carries, inside the tunnel, the id of the phone (or apartment)
// the session belongs to.
type phoneIDKey struct{}

func (s *Server) warnSecure(msg string) {
	if s.phones.shouldWarn() {
		s.events.Add(events.LevelWarn, "security", msg, nil)
	}
}

// bufferedResponse keeps a route's reply to seal it whole.
type bufferedResponse struct {
	header http.Header
	status int
	wrote  bool
	buf    bytes.Buffer
}

func (b *bufferedResponse) Header() http.Header { return b.header }
func (b *bufferedResponse) WriteHeader(code int) {
	if !b.wrote {
		b.status, b.wrote = code, true
	}
}
func (b *bufferedResponse) Write(p []byte) (int, error) {
	b.wrote = true
	if b.buf.Len()+len(p) > secMaxResponse+1 {
		p = p[:max(0, secMaxResponse+1-b.buf.Len())]
	}
	return b.buf.Write(p)
}
