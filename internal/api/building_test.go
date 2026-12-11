package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"smarthome/internal/events"
)

type testBuilding struct {
	srv    *Server
	h      http.Handler
	ts     *httptest.Server
	ev     *events.EventLog
	cookie string
}

func newTestBuilding(t *testing.T) *testBuilding {
	t.Helper()
	dir := t.TempDir()
	ev, err := events.OpenEventLog(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ev.Close)
	srv := NewBuildingServer(BuildingServerConfig{
		Events: ev, DataDir: dir, Name: "Bloc A", PIN: "849201",
		WebFS: fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}},
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go srv.RunBuilding(ctx)
	h := srv.Handler()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return &testBuilding{srv: srv, h: h, ts: ts, ev: ev}
}

func (b *testBuilding) do(method, path, body, from string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = from
	req.Header.Set("X-Smarthome", "1")
	if b.cookie != "" {
		req.Header.Set("Cookie", b.cookie)
	}
	rec := httptest.NewRecorder()
	b.h.ServeHTTP(rec, req)
	return rec
}

// signIn opens the building's screen with its PIN, from its own computer.
func (b *testBuilding) signIn(t *testing.T) {
	t.Helper()
	rec := b.do(http.MethodPost, "/api/auth/pin-session", `{"pin":"849201"}`, fromThePi)
	if rec.Code != http.StatusOK {
		t.Fatalf("screen sign-in: %d %s", rec.Code, rec.Body)
	}
	b.cookie = strings.Split(rec.Header().Get("Set-Cookie"), ";")[0]
}

func (b *testBuilding) code(t *testing.T, name string, floor int) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"name": name, "floor": floor, "pin": "849201"})
	rec := b.do(http.MethodPost, "/api/building/apartments/code", string(body), fromThePi)
	var out struct {
		Code string `json:"code"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("link code: %d %s", rec.Code, rec.Body)
	}
	return out.Code
}

func (b *testBuilding) state(t *testing.T) BuildingState {
	t.Helper()
	var st BuildingState
	rec := b.do(http.MethodGet, "/api/state", "", fromThePi)
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &st) != nil {
		t.Fatalf("building state: %d %s", rec.Code, rec.Body)
	}
	return st
}

// testApartment is a real home's hub (simulated Arduino) linked the way the
// Pi's screen links it.
type testApartment struct {
	f   *apiFixture
	srv *Server
	h   http.Handler
}

func newTestApartment(t *testing.T) *testApartment {
	t.Helper()
	f := newFixture(t, true, 5, 2)
	srv := NewServer(ServerConfig{
		Home: f.home, Events: f.ev, SSE: f.sse, Sim: f.sim, BearerToken: testBearerToken,
		DataDir: t.TempDir(), HomeName: "Casa Popescu", Addrs: []string{"127.0.0.1:8080"},
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go srv.RunBuildingLink(ctx)
	return &testApartment{f: f, srv: srv, h: srv.Handler()}
}

func (a *testApartment) link(url, code, pin string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"url": url, "code": code, "pin": pin})
	req := httptest.NewRequest(http.MethodPost, "/api/building/link", strings.NewReader(string(body)))
	req.RemoteAddr = fromThePi
	req.Header.Set("X-Smarthome", "1")
	req.Header.Set("Authorization", "Bearer "+testBearerToken)
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(rec, req)
	return rec
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("waited 10 s for: %s", what)
}

func TestApartmentsWarnEachOtherThroughTheBuilding(t *testing.T) {
	b := newTestBuilding(t)
	b.signIn(t)
	ap2, ap5 := newTestApartment(t), newTestApartment(t)

	if rec := ap2.link(b.ts.URL, b.code(t, "Ap. 2", 1), "000000"); rec.Code != http.StatusConflict {
		t.Fatalf("linking with a wrong PIN: %d", rec.Code)
	}
	rec := ap2.link(b.ts.URL, strings.ToLower(b.code(t, "Ap. 2", 1)), "849201")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"Ap. 2"`) || !strings.Contains(rec.Body.String(), `"building":"Bloc A"`) {
		t.Fatalf("link Ap. 2: %d %s", rec.Code, rec.Body)
	}
	if rec := ap5.link(strings.TrimPrefix(b.ts.URL, "http://"), b.code(t, "Ap. 5", 2), "849201"); rec.Code != http.StatusOK {
		t.Fatalf("link Ap. 5 (address without http://): %d %s", rec.Code, rec.Body)
	}
	waitFor(t, "both apartments online at the building", func() bool {
		st := b.state(t)
		return len(st.Apartments) == 2 && st.Apartments[0].Online && st.Apartments[1].Online && st.Apartments[0].Sim
	})
	if v := ap2.srv.BuildState().Building; v == nil || !v.Linked || !v.Online || v.Name != "Ap. 2" || v.Floor != 1 {
		t.Fatalf("Ap. 2 sees its link as %+v", v)
	}

	if ap2.srv.Emergency() || ap5.srv.Emergency() {
		t.Fatal("an emergency before any alarm")
	}

	// A fire on floor 2: the building knows where, the neighbours only the floor.
	_ = ap5.f.sim.Inject("heat", "on")
	waitFor(t, "Ap. 2 warned of a fire on floor 2", func() bool {
		v := ap2.srv.BuildState().Building
		return len(v.Alarms) == 1 && v.Alarms[0].Kind == "fire" && v.Alarms[0].Floor == 2
	})
	if !ap2.srv.Emergency() || !ap5.srv.Emergency() {
		t.Fatal("no emergency in the house on fire or at its neighbour")
	}
	st := b.state(t)
	if st.Apartments[1].Name != "Ap. 5" || st.Apartments[1].Fire == nil || !st.Unacked {
		t.Fatalf("the building's screen: %+v", st)
	}
	if v := ap5.srv.BuildState().Building; len(v.Alarms) != 0 {
		t.Fatalf("Ap. 5 was warned of its own fire: %+v", v.Alarms)
	}
	if e := ap2.f.ev.Query(0, 50, "building", true); len(e) == 0 || !strings.Contains(e[0].Msg, "FIRE in the building, on floor 2") {
		t.Fatalf("Ap. 2's log: %+v", e)
	}
	// What the building keeps never names the household.
	for _, e := range b.ev.Query(0, 500, "", false) {
		if strings.Contains(e.Msg, "Casa Popescu") {
			t.Fatalf("the building's log names the household: %q", e.Msg)
		}
	}
	if raw, _ := json.Marshal(b.state(t)); strings.Contains(string(raw), "Casa Popescu") {
		t.Fatal("the building's screen names the household")
	}
	if rec := b.do(http.MethodPost, "/api/building/ack", `{}`, fromThePi); rec.Code != http.StatusOK || b.state(t).Unacked {
		t.Fatalf("acknowledge: %d", rec.Code)
	}

	// Removed at the building: the apartment's key opens nothing any more.
	id := b.state(t).Apartments[0].ID
	if rec := b.do(http.MethodPost, "/api/building/apartments/"+id+"/remove", `{"pin":"849201"}`, fromThePi); rec.Code != http.StatusOK {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body)
	}
	waitFor(t, "Ap. 2 told it was removed", func() bool { v := ap2.srv.BuildState().Building; return v.Removed && !v.Online })
	if ap2.srv.Emergency() {
		t.Fatal("the emergency outlived the link")
	}
}

func TestBuildingAnswersTheNetworkOnlyOverTheEncryptedChannel(t *testing.T) {
	b := newTestBuilding(t)
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{http.MethodGet, "/api/state", "", http.StatusForbidden},
		{http.MethodGet, "/api/events", "", http.StatusForbidden},
		{http.MethodPost, "/api/auth/pin-session", `{"pin":"849201"}`, http.StatusForbidden},
		{http.MethodPost, "/api/building/apartments/code", `{"name":"Ap. 1","floor":0,"pin":"849201"}`, http.StatusForbidden},
		{http.MethodPost, "/api/building/test", `{"on":true}`, http.StatusForbidden},
		{http.MethodPost, "/api/pair", `{"code":"x","name":"old app"}`, http.StatusForbidden},
		{http.MethodGet, "/", "", http.StatusNotFound},
		{http.MethodGet, "/api/health", "", http.StatusOK},
		{http.MethodGet, "/api/building/key", "", http.StatusOK},
	} {
		if rec := b.do(c.method, c.path, c.body, fromTheLAN); rec.Code != c.want {
			t.Errorf("%s %s from the LAN: %d, want %d", c.method, c.path, rec.Code, c.want)
		}
	}
	// On its own computer the screen still needs the PIN; five wrong ones block it.
	if rec := b.do(http.MethodGet, "/api/state", "", fromThePi); rec.Code != http.StatusUnauthorized {
		t.Fatalf("screen without a session: %d", rec.Code)
	}
	for i := range 5 {
		if rec := b.do(http.MethodPost, "/api/auth/pin-session", `{"pin":"111111"}`, fromThePi); rec.Code != http.StatusUnauthorized {
			t.Fatalf("wrong PIN %d: %d", i, rec.Code)
		}
	}
	if rec := b.do(http.MethodPost, "/api/auth/pin-session", `{"pin":"849201"}`, fromThePi); rec.Code != http.StatusUnauthorized ||
		!strings.Contains(rec.Body.String(), "wait a minute") {
		t.Fatalf("right PIN while blocked: %d %s", rec.Code, rec.Body)
	}
	// A container's screen port counts as the computer's own.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "172.18.0.1:50000"
	rec := httptest.NewRecorder()
	ScreenListener(b.h).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("the screen listener: %d", rec.Code)
	}
}

func TestLinkCodesAndWhatAnApartmentCanDo(t *testing.T) {
	b := newTestBuilding(t)
	b.signIn(t)
	home := newTestApartment(t)
	ctx := context.Background()
	code := b.code(t, "Ap. 3", 1)
	secret, print, err := parseLinkCode(code)
	if err != nil {
		t.Fatal(err)
	}

	// A code with another building's print: the apartment refuses before
	// it sends anything.
	other := strings.Repeat("Z", 8)
	if _, err := home.srv.pairWithBuilding(ctx, b.ts.URL, secret, other); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("a print that does not match: %v", err)
	}
	// A wrong secret does not spend the code; the right one works once.
	if _, err := home.srv.pairWithBuilding(ctx, b.ts.URL, "00000000", print); err == nil || !strings.Contains(err.Error(), "wrong, used or expired") {
		t.Fatalf("a wrong code: %v", err)
	}
	saved, err := home.srv.pairWithBuilding(ctx, b.ts.URL, secret, print)
	if err != nil || saved.Name != "Ap. 3" || saved.Floor != 1 || saved.Building != "Bloc A" {
		t.Fatalf("link: %+v %v", saved, err)
	}
	if _, err := newTestApartment(t).srv.pairWithBuilding(ctx, b.ts.URL, secret, print); err == nil {
		t.Fatal("a code worked twice")
	}

	// Inside its session an apartment reports; it cannot drive the building.
	peer, _ := b64.DecodeString(saved.Key)
	c, err := newSecClient(saved.URL, home.srv.hubKey, peer, saved.ID)
	if err != nil || c.hello(ctx) != nil {
		t.Fatalf("hello: %v", err)
	}
	if st, _, err := c.call(ctx, http.MethodPost, "/api/apt/report", map[string]bool{"gas": true}); err != nil || st != http.StatusOK {
		t.Fatalf("report: %d %v", st, err)
	}
	for _, path := range []string{"/api/building/apartments/code", "/api/building/test", "/api/state", "/api/auth/pin-session"} {
		if st, _, err := c.call(ctx, http.MethodPost, path, map[string]any{"pin": "849201", "on": true}); err != nil || st != http.StatusNotFound && st != http.StatusForbidden {
			t.Fatalf("an apartment called %s: %d %v", path, st, err)
		}
	}
	if st := b.state(t); st.Apartments[0].Gas == nil || st.Test != nil {
		t.Fatalf("after the report: %+v", st)
	}

	// Silent for 75 s: the building's screen says so, alarm and all.
	b.srv.bld.mu.Lock()
	b.srv.bld.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	b.srv.bld.mu.Unlock()
	b.srv.noteAll(b.srv.bld.sweep(b.srv.aptInfos()))
	if st := b.state(t); st.Apartments[0].Online {
		t.Fatal("still online after 2 minutes of silence")
	}
	if e := b.ev.Query(0, 1, "", false); !strings.Contains(e[0].Msg, "Ap. 3 (floor 1) stopped answering during an alarm") {
		t.Fatalf("the building's log: %q", e[0].Msg)
	}
}

func TestLinkCodeReadsAsTyped(t *testing.T) {
	for _, c := range []struct {
		in, secret, print string
		ok                bool
	}{
		{"ABCD-EFGH-JKMN-PQRS", "ABCDEFGH", "JKMNPQRS", true},
		{" abcd efgh jkmn pqrs ", "ABCDEFGH", "JKMNPQRS", true},
		{"O0IL-0000-0000-0000", "00110000", "00000000", true},
		{"ABCD-EFGH-JKMN-PQR", "", "", false},
		{"ABCD-EFGH-JKMN-PQRU", "", "", false},
	} {
		s, p, err := parseLinkCode(c.in)
		if (err == nil) != c.ok || s != c.secret || p != c.print {
			t.Errorf("%q: %q %q %v", c.in, s, p, err)
		}
	}
	if got := crockfordEncode([]byte{0xff, 0, 0, 0, 0x01}); got != "ZW000001" {
		t.Fatalf("crockford: %q", got)
	}
	for _, c := range []struct{ in, want string }{
		{"192.168.0.50", "http://192.168.0.50:8091"},
		{"http://192.168.0.50:9000/", "http://192.168.0.50:9000"},
		{"https://bloc-a.local", "https://bloc-a.local:8091"},
	} {
		if got, err := normalizeBuildingURL(c.in); err != nil || got != c.want {
			t.Errorf("%q: %q %v", c.in, got, err)
		}
	}
	for _, bad := range []string{"", "ftp://x", "http://x/api", "http://u:p@x", "http://x?a=1"} {
		if _, err := normalizeBuildingURL(bad); err == nil {
			t.Errorf("%q was taken as an address", bad)
		}
	}
}
