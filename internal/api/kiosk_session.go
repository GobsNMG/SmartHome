package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"smarthome/internal/events"
)

// The kiosk session lets the dashboard on the Pi's own screen sign in without
// the API token (docs/SECURITY_AUDIT.md §3). The token stays the key of the
// phone app; the screen never holds it.
//
//   - The hub keeps a random 256-bit secret in a file only the screen's
//     desktop user can read (0640, group smarthome-kiosk). It writes a new one
//     at start and after every use, so each secret works once.
//   - scripts/kiosk.sh opens the dashboard with the secret in the URL fragment,
//     which the browser never sends over the network. The page takes it out of
//     the address and trades it for a session cookie (POST
//     /api/auth/kiosk-session): HttpOnly, SameSite=Strict, Path=/api.
//   - The trade and the cookie both work only from the Pi itself (loopback).
//     That is the second fence, not the first: behind a reverse proxy on the
//     Pi every request is loopback, and the secret file is what keeps the
//     session to the screen.
//   - A session lasts while the screen uses it: every request and every
//     heartbeat of its live stream renews it, and a week unused ends it. Only
//     hashes of the session ids are kept (data/kiosk_sessions.json, 0600), so
//     the screen stays signed in when the hub restarts.

const (
	kioskCookie      = "smarthome_kiosk"
	kioskIdle        = 7 * 24 * time.Hour
	kioskMaxSessions = 4
	kioskSaveEvery   = 10 * time.Minute
	kioskWarnEvery   = 30 * time.Second
)

var (
	errKioskOff    = errors.New("kiosk sign-in is not set up on this hub")
	errKioskSecret = errors.New("the kiosk secret is wrong or was already used")
)

type kioskSession struct {
	Opened time.Time `json:"opened"`
	Seen   time.Time `json:"seen"`
}

type kioskAuth struct {
	mu         sync.Mutex
	secretPath string // "" = the screen signs in with the token, like any browser
	group      string // group that may read the secret ("" = its owner only)
	gid        int
	secret     string // "" = none valid right now
	store      string // "" = sessions kept in memory only
	sessions   map[string]*kioskSession
	saved      time.Time
	warned     time.Time
	now        func() time.Time
}

// newKioskAuth reads the kept sessions; start writes the first secret.
func newKioskAuth(secretPath, group, store string) *kioskAuth {
	k := &kioskAuth{secretPath: secretPath, group: group, gid: -1, store: store, sessions: map[string]*kioskSession{}, now: time.Now}
	if store != "" {
		if raw, err := os.ReadFile(store); err == nil {
			var kept map[string]*kioskSession
			if json.Unmarshal(raw, &kept) == nil {
				for key, s := range kept {
					if s != nil && k.now().Sub(s.Seen) < kioskIdle {
						k.sessions[key] = s
					}
				}
			}
		}
	}
	return k
}

func (k *kioskAuth) start() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.group != "" {
		g, err := user.LookupGroup(k.group)
		if err != nil {
			return fmt.Errorf("kiosk group %q: %w", k.group, err)
		}
		if k.gid, err = strconv.Atoi(g.Gid); err != nil {
			return fmt.Errorf("kiosk group %q: %w", k.group, err)
		}
	}
	return k.rotateLocked()
}

// rotateLocked writes a new secret, through a temporary file renamed into
// place, so kiosk.sh never reads half of one.
func (k *kioskAuth) rotateLocked() error {
	k.secret = ""
	if k.secretPath == "" {
		return nil
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	secret := base64.RawURLEncoding.EncodeToString(b)
	f, err := os.CreateTemp(filepath.Dir(k.secretPath), ".kiosk-bootstrap-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // gone after the rename
	mode := os.FileMode(0o600)
	if k.gid >= 0 {
		if err := f.Chown(-1, k.gid); err != nil {
			f.Close()
			return err
		}
		mode = 0o640
	}
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if _, err := f.WriteString(secret); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, k.secretPath); err != nil {
		return err
	}
	k.secret = secret
	return nil
}

// exchange spends the secret on a new session and returns its id, for the
// cookie only.
func (k *kioskAuth) exchange(secret string) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.secretPath == "" {
		return "", errKioskOff
	}
	if k.secret == "" || subtle.ConstantTimeCompare([]byte(secret), []byte(k.secret)) != 1 {
		return "", errKioskSecret
	}
	if err := k.rotateLocked(); err != nil {
		// The secret just used is spent anyway; the next one waits for a restart.
		log.Printf("kiosk: could not write a new secret: %v", err)
	}
	return k.newSessionLocked()
}

// open starts a screen session for a screen that proved itself another way:
// a building's screen, with the PIN (building.go).
func (k *kioskAuth) open() (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.newSessionLocked()
}

func (k *kioskAuth) newSessionLocked() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	id := base64.RawURLEncoding.EncodeToString(b)
	now := k.now()
	for len(k.sessions) >= kioskMaxSessions {
		oldest := ""
		for key, s := range k.sessions {
			if oldest == "" || s.Seen.Before(k.sessions[oldest].Seen) {
				oldest = key
			}
		}
		delete(k.sessions, oldest)
	}
	k.sessions[hashKioskID(id)] = &kioskSession{Opened: now, Seen: now}
	k.saveLocked()
	return id, nil
}

// valid says whether id is a live session, renews it, and returns the key
// the open stream renews it with.
func (k *kioskAuth) valid(id string) (string, bool) {
	if id == "" {
		return "", false
	}
	key := hashKioskID(id)
	return key, k.touch(key)
}

func (k *kioskAuth) touch(key string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	s, ok := k.sessions[key]
	if !ok {
		return false
	}
	now := k.now()
	if now.Sub(s.Seen) >= kioskIdle {
		delete(k.sessions, key)
		k.saveLocked()
		return false
	}
	s.Seen = now
	if now.Sub(k.saved) >= kioskSaveEvery {
		k.saveLocked()
	}
	return true
}

// shouldWarn spaces out the event for wrong secrets, so a loop cannot flood
// the activity log.
func (k *kioskAuth) shouldWarn() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.now().Sub(k.warned) < kioskWarnEvery {
		return false
	}
	k.warned = k.now()
	return true
}

func (k *kioskAuth) saveLocked() {
	k.saved = k.now()
	if k.store == "" {
		return
	}
	raw, err := json.Marshal(k.sessions)
	if err == nil {
		tmp := k.store + ".tmp"
		if err = os.WriteFile(tmp, raw, 0o600); err == nil {
			err = os.Rename(tmp, k.store)
		}
	}
	if err != nil {
		log.Printf("kiosk: could not keep the sessions: %v", err)
	}
}

func hashKioskID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

func isLoopback(r *http.Request) bool {
	if on, _ := r.Context().Value(screenKey{}).(bool); on {
		return true
	}
	ip := net.ParseIP(clientIP(r))
	return ip != nil && ip.IsLoopback()
}

type screenKey struct{}

// ScreenListener marks what arrives on a listener for the screen only, as if
// it came from the machine itself: a building's hub in a container, whose
// screen port Docker publishes on the computer's 127.0.0.1 alone, sees the
// container's gateway instead of loopback (deploy/building).
func ScreenListener(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), screenKey{}, true)))
	})
}

type kioskKey struct{}

// kioskAuthorized: a request from the Pi itself with a live session cookie.
// It returns the request carrying the session, for the stream to renew.
func (s *Server) kioskAuthorized(r *http.Request) (*http.Request, bool) {
	if !isLoopback(r) {
		return r, false
	}
	c, err := r.Cookie(kioskCookie)
	if err != nil {
		return r, false
	}
	key, ok := s.kiosk.valid(c.Value)
	if !ok {
		return r, false
	}
	return r.WithContext(context.WithValue(r.Context(), kioskKey{}, key)), true
}

// renewKiosk keeps the screen's session alive while its live stream is open.
func (s *Server) renewKiosk(r *http.Request) {
	if key, ok := r.Context().Value(kioskKey{}).(string); ok {
		s.kiosk.touch(key)
	}
}

// StartKiosk writes the first one-time secret for the Pi's screen.
func (s *Server) StartKiosk() error { return s.kiosk.start() }

// openKioskSession: POST /api/auth/kiosk-session {"bootstrap": "<secret>"},
// from the Pi itself. The secret is the credential: no Bearer token here.
func (s *Server) openKioskSession(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeError(w, http.StatusForbidden, "forbidden", "kiosk sessions are only for the Pi's own screen")
		return
	}
	var b struct {
		Bootstrap string `json:"bootstrap"`
	}
	if !readBody(w, r, &b) {
		return
	}
	id, err := s.kiosk.exchange(b.Bootstrap)
	switch {
	case errors.Is(err, errKioskOff):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
		return
	case errors.Is(err, errKioskSecret):
		if s.kiosk.shouldWarn() {
			s.events.Add(events.LevelWarn, "security", "The Pi's screen tried to sign in with a wrong or used kiosk secret", nil)
		}
		writeError(w, http.StatusUnauthorized, "unauthorized", err.Error())
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "internal_error", "could not open the kiosk session")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     kioskCookie,
		Value:    id,
		Path:     "/api",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
	s.events.Add(events.LevelInfo, "security", "The Pi's screen signed in (kiosk session)", nil)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
