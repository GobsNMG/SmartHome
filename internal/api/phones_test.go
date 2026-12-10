package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type phoneFixture struct {
	*kioskFixture
	data string
	addr []string
}

func newPhoneFixture(t *testing.T, dataDir string, addrs ...string) *phoneFixture {
	t.Helper()
	if len(addrs) == 0 {
		addrs = []string{"127.0.0.1:8080", "192.168.0.103:8080"}
	}
	f := newFixture(t, false, 5, 2)
	k := &kioskFixture{f: f}
	k.api = NewServer(ServerConfig{
		Home: f.home, Events: f.ev, SSE: f.sse, Cam: f.cam, SnapDir: f.snapDir, BearerToken: testBearerToken,
		DataDir: dataDir, HomeName: "Casa demo", Addrs: addrs,
	})
	k.h = k.api.Handler()
	return &phoneFixture{kioskFixture: k, data: dataDir, addr: addrs}
}

func withToken(tok string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+tok) }
}

type pairingShown struct {
	Home    string    `json:"home"`
	Hubs    []string  `json:"hubs"`
	Payload string    `json:"payload"`
	QR      qrPicture `json:"qr"`
}

type pairPayload struct {
	Type string   `json:"type"`
	V    int      `json:"v"`
	Home string   `json:"home"`
	Hubs []string `json:"hubs"`
	Code string   `json:"code"`
}

// showQR asks for a pairing code the way the Pi's screen does.
func (p *phoneFixture) showQR(t *testing.T) pairPayload {
	t.Helper()
	rec := p.do(http.MethodPost, "/api/phones/pairing", `{"pin":"849201"}`, fromThePi, withToken(testBearerToken))
	if rec.Code != http.StatusOK {
		t.Fatalf("pairing code: status %d: %s", rec.Code, rec.Body)
	}
	var shown pairingShown
	if err := json.Unmarshal(rec.Body.Bytes(), &shown); err != nil {
		t.Fatal(err)
	}
	var pl pairPayload
	if err := json.Unmarshal([]byte(shown.Payload), &pl); err != nil {
		t.Fatal(err)
	}
	if shown.QR.Size < 21 || !strings.HasPrefix(shown.QR.Path, "M0 0h") {
		t.Fatalf("no QR drawn: size %d path %.20q", shown.QR.Size, shown.QR.Path)
	}
	return pl
}

func (p *phoneFixture) pair(code, name string) *pairResult {
	rec := p.do(http.MethodPost, "/api/pair", `{"code":"`+code+`","name":"`+name+`"}`, fromTheLAN, nil)
	r := &pairResult{Code: rec.Code, Body: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &r.JSON)
	return r
}

type pairResult struct {
	Code int
	Body string
	JSON map[string]string
}

func TestPairingCodeOnlyFromThePiWithThePIN(t *testing.T) {
	p := newPhoneFixture(t, "")
	if rec := p.do(http.MethodPost, "/api/phones/pairing", `{"pin":"849201"}`, fromTheLAN, withToken(testBearerToken)); rec.Code != http.StatusForbidden {
		t.Fatalf("from the LAN: status %d", rec.Code)
	}
	if rec := p.do(http.MethodPost, "/api/phones/pairing", `{"pin":"000000"}`, fromThePi, withToken(testBearerToken)); rec.Code != http.StatusConflict {
		t.Fatalf("wrong PIN: status %d", rec.Code)
	}
	if rec := p.do(http.MethodPost, "/api/phones/pairing", `{"pin":"849201"}`, fromThePi, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("signed out: status %d", rec.Code)
	}
	pl := p.showQR(t)
	if pl.Type != pairPayloadTag || pl.V != 1 || pl.Home != "Casa demo" || len(pl.Code) < 20 {
		t.Fatalf("payload %+v", pl)
	}
	if len(pl.Hubs) != 1 || pl.Hubs[0] != "http://192.168.0.103:8080" {
		t.Fatalf("hubs %v: the phone needs the LAN address, never 127.0.0.1", pl.Hubs)
	}
}

func TestPairingNeedsAnAddressPhonesCanReach(t *testing.T) {
	p := newPhoneFixture(t, "", "127.0.0.1:8080")
	rec := p.do(http.MethodPost, "/api/phones/pairing", `{"pin":"849201"}`, fromThePi, withToken(testBearerToken))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "SMARTHOME_ADDR") {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
}

func TestPhonePairsOnceAndUsesItsOwnToken(t *testing.T) {
	p := newPhoneFixture(t, "")
	pl := p.showQR(t)
	r := p.pair(pl.Code, "Pixel 8")
	if r.Code != http.StatusOK || len(r.JSON["token"]) < 40 || r.JSON["home"] != "Casa demo" || r.JSON["name"] != "Pixel 8" {
		t.Fatalf("pair: status %d: %s", r.Code, r.Body)
	}
	if again := p.pair(pl.Code, "Other"); again.Code != http.StatusUnauthorized {
		t.Fatalf("the same code twice: status %d", again.Code)
	}
	tok := r.JSON["token"]
	rec := p.do(http.MethodGet, "/api/state", "", fromTheLAN, withToken(tok))
	if rec.Code != http.StatusOK {
		t.Fatalf("state with the phone's token: status %d", rec.Code)
	}
	var st struct {
		Home   string      `json:"home"`
		Phones []PhoneInfo `json:"phones"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Home != "Casa demo" || len(st.Phones) != 1 || st.Phones[0].Name != "Pixel 8" {
		t.Fatalf("state: home %q phones %+v", st.Home, st.Phones)
	}
	if strings.Contains(rec.Body.String(), tok) || strings.Contains(rec.Body.String(), hashSecret(tok)) {
		t.Fatal("the state shows a phone's token or its hash")
	}
	// What a phone does is logged with its name.
	if rec := p.do(http.MethodPost, "/api/security/arm", `{}`, fromTheLAN, withToken(tok)); rec.Code != http.StatusOK {
		t.Fatalf("arm from the phone: status %d", rec.Code)
	}
	if e := p.f.ev.Query(0, 1, "", false)[0]; !strings.Contains(e.Msg, `phone "Pixel 8" (192.168.0.50)`) {
		t.Fatalf("event %q does not name the phone", e.Msg)
	}
	// The shared token keeps working next to the phones' own.
	if rec := p.do(http.MethodGet, "/api/state", "", fromTheLAN, withToken(testBearerToken)); rec.Code != http.StatusOK {
		t.Fatalf("shared token: status %d", rec.Code)
	}
	if rec := p.do(http.MethodGet, "/api/state", "", fromTheLAN, withToken(tok+"x")); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a wrong token: status %d", rec.Code)
	}
}

func TestPairingAndRemovalReachTheScreenAtOnce(t *testing.T) {
	p := newPhoneFixture(t, "")
	c, ok := p.f.sse.Add()
	if !ok {
		t.Fatal("no SSE slot")
	}
	defer p.f.sse.Remove(c)
	// The next state pushed; log lines travel the same stream.
	pushed := func() string {
		for {
			select {
			case m := <-c:
				if strings.HasPrefix(string(m), "event: state\n") {
					return string(m)
				}
			case <-time.After(time.Second):
				return ""
			}
		}
	}
	p.pair(p.showQR(t).Code, "Pixel 8")
	if m := pushed(); !strings.Contains(m, `"name":"Pixel 8"`) {
		t.Fatalf("after pairing: %.80q", m)
	}
	id := p.api.phones.list()[0].ID
	p.do(http.MethodPost, "/api/phones/"+id+"/remove", `{"pin":"849201"}`, fromThePi, withToken(testBearerToken))
	if m := pushed(); !strings.Contains(m, `"phones":[]`) {
		t.Fatalf("after removing: %.80q", m)
	}
}

func TestPairingCodeExpiresAndANewOneCancelsTheOld(t *testing.T) {
	p := newPhoneFixture(t, "")
	now := time.Now()
	p.api.phones.now = func() time.Time { return now }
	first := p.showQR(t)
	second := p.showQR(t)
	if r := p.pair(first.Code, "Old QR"); r.Code != http.StatusUnauthorized {
		t.Fatalf("a replaced code: status %d", r.Code)
	}
	now = now.Add(pairCodeTTL)
	if r := p.pair(second.Code, "Late"); r.Code != http.StatusUnauthorized {
		t.Fatalf("an expired code: status %d", r.Code)
	}
	if r := p.pair("", "Nothing"); r.Code != http.StatusUnauthorized {
		t.Fatalf("no code: status %d", r.Code)
	}
	warnings := 0
	for _, e := range p.f.ev.Query(0, 20, "", false) {
		if strings.Contains(e.Msg, "tried to pair") {
			warnings++
		}
	}
	// One warning per 30 s: the first try, then the one after the clock moved.
	if warnings != 2 {
		t.Fatalf("%d warnings for 3 tries, want 2", warnings)
	}
}

func TestRemovedPhoneIsLockedOut(t *testing.T) {
	p := newPhoneFixture(t, "")
	tok := p.pair(p.showQR(t).Code, "Lost phone").JSON["token"]
	id := p.api.phones.list()[0].ID
	if rec := p.do(http.MethodPost, "/api/phones/"+id+"/remove", `{"pin":"000000"}`, fromTheLAN, withToken(testBearerToken)); rec.Code != http.StatusConflict {
		t.Fatalf("remove with a wrong PIN: status %d", rec.Code)
	}
	if rec := p.do(http.MethodPost, "/api/phones/"+id+"/remove", `{"pin":"849201"}`, fromTheLAN, withToken(testBearerToken)); rec.Code != http.StatusOK {
		t.Fatalf("remove: status %d: %s", rec.Code, rec.Body)
	}
	if rec := p.do(http.MethodGet, "/api/state", "", fromTheLAN, withToken(tok)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("removed phone: status %d", rec.Code)
	}
	if rec := p.do(http.MethodPost, "/api/phones/"+id+"/remove", `{"pin":"849201"}`, fromTheLAN, withToken(testBearerToken)); rec.Code != http.StatusNotFound {
		t.Fatalf("remove twice: status %d", rec.Code)
	}
	if e := p.f.ev.Query(0, 1, "", false)[0]; !strings.Contains(e.Msg, `Phone "Lost phone" removed`) {
		t.Fatalf("event %q", e.Msg)
	}
}

func TestPhonesSurviveRestartWithoutTokensOnDisk(t *testing.T) {
	dir := t.TempDir()
	p := newPhoneFixture(t, dir)
	tok := p.pair(p.showQR(t).Code, "Pixel 8").JSON["token"]
	raw, err := os.ReadFile(filepath.Join(dir, "phones.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), tok) {
		t.Fatal("phones.json holds the token itself")
	}
	if fi, _ := os.Stat(filepath.Join(dir, "phones.json")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("phones.json mode %v", fi.Mode().Perm())
	}
	again := newPhoneFixture(t, dir)
	if rec := again.do(http.MethodGet, "/api/state", "", fromTheLAN, withToken(tok)); rec.Code != http.StatusOK {
		t.Fatalf("after a restart: status %d", rec.Code)
	}
}

func TestPhonesHaveALimit(t *testing.T) {
	a := newPhoneAuth("")
	for i := 0; i < maxPhones; i++ {
		code, _, _ := a.newCode()
		if _, _, err := a.pair(code, "Phone"); err != nil {
			t.Fatalf("phone %d: %v", i+1, err)
		}
	}
	code, _, _ := a.newCode()
	if _, _, err := a.pair(code, "One too many"); err != errPhonesFull {
		t.Fatalf("phone %d: %v", maxPhones+1, err)
	}
}

func TestPhoneNames(t *testing.T) {
	for in, want := range map[string]string{
		"  Pixel   8 ":          "Pixel 8",
		"":                      "Phone",
		"a\nb\tc":               "a b c",
		strings.Repeat("é", 50): strings.Repeat("é", phoneNameMax),
	} {
		if got := cleanPhoneName(in); got != want {
			t.Errorf("cleanPhoneName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPhoneURLs(t *testing.T) {
	got := phoneURLs([]string{"127.0.0.1:8080", "localhost:8080", "[::1]:8080", "192.168.0.103:8080", "10.8.0.1:8080", "192.168.0.103:8080"})
	want := []string{"http://192.168.0.103:8080", "http://10.8.0.1:8080"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, u := range phoneURLs([]string{"0.0.0.0:9090"}) {
		if !strings.HasSuffix(u, ":9090") || strings.Contains(u, "127.0.0.1") {
			t.Fatalf("wildcard address gave %q", u)
		}
	}
}
