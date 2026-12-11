package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	fromThePi  = "127.0.0.1:41000"
	fromTheLAN = "192.168.0.50:41000"
)

type kioskFixture struct {
	f      *apiFixture
	api    *Server
	h      http.Handler
	secret string // the file kiosk.sh reads
}

func newKioskFixture(t *testing.T, dataDir string) *kioskFixture {
	t.Helper()
	f := newFixture(t, false, 5, 2)
	k := &kioskFixture{f: f, secret: filepath.Join(t.TempDir(), "kiosk.bootstrap")}
	k.api = NewServer(ServerConfig{
		Home: f.home, Events: f.ev, SSE: f.sse, Cam: f.cam, SnapDir: f.snapDir, BearerToken: testBearerToken,
		DataDir: dataDir, KioskBootstrap: k.secret,
	})
	if err := k.api.StartKiosk(); err != nil {
		t.Fatal(err)
	}
	k.h = k.api.Handler()
	return k
}

func (k *kioskFixture) do(method, path, body, from string, set func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = from
	if method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Smarthome", "1")
	}
	if set != nil {
		set(req)
	}
	rec := httptest.NewRecorder()
	k.h.ServeHTTP(rec, req)
	return rec
}

func (k *kioskFixture) readSecret(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(k.secret)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (k *kioskFixture) trade(secret, from string) *httptest.ResponseRecorder {
	return k.do(http.MethodPost, "/api/auth/kiosk-session", `{"bootstrap":"`+secret+`"}`, from, nil)
}

func (k *kioskFixture) signIn(t *testing.T) *http.Cookie {
	t.Helper()
	rec := k.trade(k.readSecret(t), fromThePi)
	if rec.Code != http.StatusOK {
		t.Fatalf("sign-in: status %d: %s", rec.Code, rec.Body)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == kioskCookie {
			return c
		}
	}
	t.Fatal("no kiosk cookie")
	return nil
}

func withCookie(c *http.Cookie) func(*http.Request) {
	return func(r *http.Request) { r.AddCookie(c) }
}

// The Pi's screen trades the secret kiosk.sh gave it for an HttpOnly cookie,
// once: the hub then writes a new secret, and the cookie opens the API
// without the token.
func TestKioskSecretWorksOnce(t *testing.T) {
	k := newKioskFixture(t, t.TempDir())
	first := k.readSecret(t)
	if len(first) < 43 {
		t.Fatalf("secret of %d characters, want 256 bits", len(first))
	}
	if st, _ := os.Stat(k.secret); st.Mode().Perm() != 0o600 {
		t.Fatalf("secret file mode %v, want 0600 without a kiosk group", st.Mode().Perm())
	}

	if rec := k.do(http.MethodGet, "/api/state", "", fromThePi, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token, no cookie: status %d", rec.Code)
	}

	cookie := k.signIn(t)
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/api" {
		t.Fatalf("cookie %+v: want HttpOnly, SameSite=Strict, Path=/api", cookie)
	}
	if strings.Contains(cookie.Value, first) {
		t.Fatal("the cookie carries the secret")
	}
	if next := k.readSecret(t); next == first || next == "" {
		t.Fatal("no new secret after the trade")
	}
	if rec := k.trade(first, fromThePi); rec.Code != http.StatusUnauthorized {
		t.Fatalf("used secret: status %d", rec.Code)
	}
	if e := k.f.ev.Query(0, 2, "", false); !strings.Contains(e[0].Msg+e[1].Msg, "signed in") {
		t.Fatalf("no sign-in event in %q / %q", e[0].Msg, e[1].Msg)
	}

	if rec := k.do(http.MethodGet, "/api/state", "", fromThePi, withCookie(cookie)); rec.Code != http.StatusOK {
		t.Fatalf("cookie: status %d", rec.Code)
	}
	noHeader := k.do(http.MethodPost, "/api/door/lock", `{}`, fromThePi, func(r *http.Request) {
		r.AddCookie(cookie)
		r.Header.Del("X-Smarthome")
	})
	if noHeader.Code != http.StatusForbidden {
		t.Fatalf("cookie without X-Smarthome: status %d, want 403 (CSRF)", noHeader.Code)
	}
	if rec := k.do(http.MethodPost, "/api/door/lock", `{}`, fromThePi, withCookie(cookie)); rec.Code != http.StatusOK {
		t.Fatalf("cookie with X-Smarthome: status %d: %s", rec.Code, rec.Body)
	}

	// A token that is sent must be right: no falling back to the cookie.
	wrong := k.do(http.MethodGet, "/api/state", "", fromThePi, func(r *http.Request) {
		r.AddCookie(cookie)
		r.Header.Set("Authorization", "Bearer wrong-token-wrong-token-wrong-token")
	})
	if wrong.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token with a cookie: status %d", wrong.Code)
	}
}

// From the LAN neither the trade nor the cookie works, and a refused trade
// does not spend the secret.
func TestKioskSessionOnlyFromThePi(t *testing.T) {
	k := newKioskFixture(t, "")
	secret := k.readSecret(t)
	if rec := k.trade(secret, fromTheLAN); rec.Code != http.StatusForbidden {
		t.Fatalf("trade from the LAN: status %d", rec.Code)
	}
	cookie := k.signIn(t) // the same secret, still unspent
	if rec := k.do(http.MethodGet, "/api/state", "", fromTheLAN, withCookie(cookie)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("cookie from the LAN: status %d", rec.Code)
	}
	if rec := k.trade("", fromThePi); rec.Code != http.StatusUnauthorized {
		t.Fatalf("empty secret: status %d", rec.Code)
	}
	// The phone's way in is unchanged: the token, from anywhere.
	if rec := k.do(http.MethodGet, "/api/state", "", fromTheLAN, func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+testBearerToken)
	}); rec.Code != http.StatusOK {
		t.Fatalf("token from the LAN: status %d", rec.Code)
	}
}

func TestKioskSignInOffWithoutSecretFile(t *testing.T) {
	f := newFixture(t, false, 5, 2)
	h := NewServer(ServerConfig{Home: f.home, Events: f.ev, SSE: f.sse, Cam: f.cam, SnapDir: f.snapDir, BearerToken: testBearerToken}).Handler()
	req := httptest.NewRequest(http.MethodPost, "/api/auth/kiosk-session", strings.NewReader(`{"bootstrap":"x"}`))
	req.RemoteAddr = fromThePi
	req.Header.Set("X-Smarthome", "1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
}

// The screen stays signed in when the hub restarts, and only hashes of the
// session ids reach the disk.
func TestKioskSessionSurvivesRestart(t *testing.T) {
	data := t.TempDir()
	cookie := newKioskFixture(t, data).signIn(t)
	raw, err := os.ReadFile(filepath.Join(data, "kiosk_sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), cookie.Value) {
		t.Fatal("the session id is kept in clear")
	}
	if st, _ := os.Stat(filepath.Join(data, "kiosk_sessions.json")); st.Mode().Perm() != 0o600 {
		t.Fatalf("sessions file mode %v", st.Mode().Perm())
	}
	again := newKioskFixture(t, data)
	if rec := again.do(http.MethodGet, "/api/state", "", fromThePi, withCookie(cookie)); rec.Code != http.StatusOK {
		t.Fatalf("after a restart: status %d", rec.Code)
	}
}

// A session lasts while it is used and ends after a week unused.
func TestKioskSessionEndsAfterAWeekUnused(t *testing.T) {
	k := newKioskAuth(filepath.Join(t.TempDir(), "kiosk.bootstrap"), "", "")
	now := time.Now()
	k.now = func() time.Time { return now }
	if err := k.start(); err != nil {
		t.Fatal(err)
	}
	id, err := k.exchange(k.secret)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(6 * 24 * time.Hour)
	if _, ok := k.valid(id); !ok {
		t.Fatal("ended after 6 days in use")
	}
	now = now.Add(6 * 24 * time.Hour)
	if _, ok := k.valid(id); !ok {
		t.Fatal("renewal did not count")
	}
	now = now.Add(kioskIdle)
	if _, ok := k.valid(id); ok {
		t.Fatal("still open after a week unused")
	}
}

func TestKioskKeepsFewSessions(t *testing.T) {
	k := newKioskAuth(filepath.Join(t.TempDir(), "kiosk.bootstrap"), "", "")
	if err := k.start(); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for range kioskMaxSessions + 2 {
		id, err := k.exchange(k.secret)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if len(k.sessions) != kioskMaxSessions {
		t.Fatalf("%d sessions kept", len(k.sessions))
	}
	if _, ok := k.valid(ids[len(ids)-1]); !ok {
		t.Fatal("the newest session was dropped")
	}
}

// With a kiosk group the screen's desktop user can read the secret: 0640.
func TestKioskSecretReadableByTheKioskGroup(t *testing.T) {
	u, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	g, err := user.LookupGroupId(u.Gid)
	if err != nil {
		t.Skip(err)
	}
	path := filepath.Join(t.TempDir(), "kiosk.bootstrap")
	if err := newKioskAuth(path, g.Name, "").start(); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	gid := st.Sys().(*syscall.Stat_t).Gid
	if st.Mode().Perm() != 0o640 || strconv.Itoa(int(gid)) != g.Gid {
		t.Fatalf("mode %v gid %d, want 0640 and group %s", st.Mode().Perm(), gid, g.Name)
	}
	if err := newKioskAuth(path, "no-such-group-smarthome", "").start(); err == nil {
		t.Fatal("unknown group accepted")
	}
}

// The dashboard closes or unlocks itself on the Pi's screen once the hub has
// checked the admin PIN; from anywhere else the hub refuses.
func TestKioskPINActionsOnlyFromThePi(t *testing.T) {
	t.Run("close", func(t *testing.T) { testKioskPINAction(t, "/api/kiosk/close", "closed by") })
	t.Run("unlock", func(t *testing.T) { testKioskPINAction(t, "/api/kiosk/unlock", "unlocked with the PIN") })
}

func testKioskPINAction(t *testing.T, path, event string) {
	k := newKioskFixture(t, "")
	token := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+testBearerToken) }
	closeWith := func(pin, from string, set func(*http.Request)) int {
		return k.do(http.MethodPost, path, `{"pin":"`+pin+`"}`, from, set).Code
	}
	if code := closeWith("849201", fromThePi, nil); code != http.StatusUnauthorized {
		t.Fatalf("no token: status %d", code)
	}
	if code := closeWith("849201", fromTheLAN, token); code != http.StatusForbidden {
		t.Fatalf("from the LAN: status %d", code)
	}
	if code := closeWith("000000", fromThePi, token); code != http.StatusConflict {
		t.Fatalf("wrong PIN: status %d", code)
	}
	if code := closeWith("849201", fromThePi, token); code != http.StatusOK {
		t.Fatalf("token and PIN: status %d", code)
	}
	if e := k.f.ev.Query(0, 1, "", false)[0]; !strings.Contains(e.Msg, event) {
		t.Fatalf("event %q", e.Msg)
	}
	if code := closeWith("849201", fromThePi, withCookie(k.signIn(t))); code != http.StatusOK {
		t.Fatalf("kiosk session and PIN: status %d", code)
	}
}
