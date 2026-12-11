package api

import (
	"bufio"
	"bytes"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testPhone is the phone's side of the encrypted channel, as an app does it.
type testPhone struct {
	t      *testing.T
	p      *phoneFixture
	priv   *ecdh.PrivateKey
	hubPub []byte
	key    []byte // shared with the Pi
	id     string
	sid    []byte
	skey   []byte // this session's key
	seq    uint64
	from   string
}

type securePayload struct {
	pairPayload
	Key string `json:"key"`
}

// showSecureQR reads the QR code with the Pi's key in it.
func (p *phoneFixture) showSecureQR(t *testing.T) securePayload {
	t.Helper()
	rec := p.do(http.MethodPost, "/api/phones/pairing", `{"pin":"849201"}`, fromThePi, withToken(testBearerToken))
	var shown pairingShown
	var pl securePayload
	if err := json.Unmarshal(rec.Body.Bytes(), &shown); err != nil {
		t.Fatalf("pairing code: status %d: %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal([]byte(shown.Payload), &pl); err != nil {
		t.Fatal(err)
	}
	return pl
}

func newTestPhone(t *testing.T, p *phoneFixture, hubKey string) *testPhone {
	t.Helper()
	priv, _ := ecdh.X25519().GenerateKey(rand.Reader)
	hubPub, err := b64.DecodeString(hubKey)
	if err != nil || len(hubPub) != 32 {
		t.Fatalf("the QR has no Pi key: %q", hubKey)
	}
	ph := &testPhone{t: t, p: p, priv: priv, hubPub: hubPub, from: fromTheLAN}
	ph.key = ph.sharedWith(hubPub)
	return ph
}

func (ph *testPhone) sharedWith(hubPub []byte) []byte {
	pub, _ := ecdh.X25519().NewPublicKey(hubPub)
	dh, err := ph.priv.ECDH(pub)
	if err != nil {
		ph.t.Fatal(err)
	}
	k, _ := hkdf.Key(sha256.New, dh, nil, secLabelStatic+string(hubPub)+string(ph.priv.PublicKey().Bytes()), 32)
	return k
}

func (ph *testPhone) post(path string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.RemoteAddr = ph.from
	req.Header.Set("X-Smarthome", "1")
	rec := httptest.NewRecorder()
	ph.p.h.ServeHTTP(rec, req)
	return rec
}

func (ph *testPhone) postJSON(path string, v any) (*httptest.ResponseRecorder, map[string]string) {
	b, _ := json.Marshal(v)
	rec := ph.post(path, b)
	var out map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

// pairWith seals the code to the Pi's key; only that Pi can answer.
func (ph *testPhone) pairWith(code, name string) int {
	pub := ph.priv.PublicKey().Bytes()
	inner, _ := json.Marshal(map[string]string{"code": code, "name": name})
	rec, out := ph.postJSON("/api/pair", map[string]string{
		"pub": b64.EncodeToString(pub),
		"box": b64.EncodeToString(seal(ph.key, inner, []byte(secLabelPair), pub)),
	})
	if rec.Code != http.StatusOK {
		return rec.Code
	}
	if strings.Contains(rec.Body.String(), "token") {
		ph.t.Fatal("an encrypted pairing handed out a token")
	}
	box, _ := b64.DecodeString(out["box"])
	pt, err := open(ph.key, box, []byte(secLabelPaired), pub)
	if err != nil {
		ph.t.Fatal("the Pi's reply does not open with the key from the QR")
	}
	var reply map[string]string
	_ = json.Unmarshal(pt, &reply)
	if reply["id"] != out["id"] || reply["home"] != "Casa demo" {
		ph.t.Fatalf("reply %v, id %q", reply, out["id"])
	}
	ph.id = reply["id"]
	return rec.Code
}

func (ph *testPhone) helloBody() (map[string]string, []byte, *ecdh.PrivateKey) {
	np := make([]byte, 32)
	_, _ = rand.Read(np)
	eph, _ := ecdh.X25519().GenerateKey(rand.Reader)
	ep := eph.PublicKey().Bytes()
	return map[string]string{
		"id":  ph.id,
		"n":   b64.EncodeToString(np),
		"e":   b64.EncodeToString(ep),
		"box": b64.EncodeToString(seal(ph.key, []byte("hello"), []byte(secLabelHello), []byte(ph.id), np, ep)),
	}, np, eph
}

// hello opens a session, checking the Pi proves its key.
func (ph *testPhone) hello() int {
	body, np, eph := ph.helloBody()
	rec, out := ph.postJSON("/api/s/hello", body)
	if rec.Code != http.StatusOK {
		return rec.Code
	}
	sid, _ := b64.DecodeString(out["sid"])
	nh, _ := b64.DecodeString(out["n"])
	he, _ := b64.DecodeString(out["e"])
	box, _ := b64.DecodeString(out["box"])
	ep := eph.PublicKey().Bytes()
	if _, err := open(ph.key, box, []byte(secLabelHelloOK), []byte(ph.id), np, ep, sid, nh, he); err != nil {
		ph.t.Fatal("the Pi did not prove its key")
	}
	hePub, err := ecdh.X25519().NewPublicKey(he)
	if err != nil {
		ph.t.Fatal(err)
	}
	dh, _ := eph.ECDH(hePub)
	ph.skey, _ = hkdf.Key(sha256.New, append(append([]byte{}, ph.key...), dh...), append(append([]byte{}, np...), nh...),
		secLabelSession+string(sid)+string(ep)+string(he), 32)
	ph.sid, ph.seq = sid, 0
	return rec.Code
}

func (ph *testPhone) envelope(seq uint64, method, path, body string) []byte {
	in := map[string]any{"m": method, "p": path}
	if body != "" {
		in["b"] = json.RawMessage(body)
	}
	pt, _ := json.Marshal(in)
	env := append(append([]byte{}, ph.sid...), u64(seq)...)
	return append(env, seal(ph.skey, pt, []byte(secLabelReq), ph.sid, u64(seq))...)
}

func (ph *testPhone) postEnvelope(path string, env []byte) *httptest.ResponseRecorder {
	return ph.post(path, []byte(b64.EncodeToString(env)))
}

type sealedReply struct {
	HTTP   int // the outer status: 200 when the envelope was taken
	Status int // the route's own status
	Type   string
	Body   []byte
}

func (ph *testPhone) send(seq uint64, env []byte) sealedReply {
	rec := ph.postEnvelope("/api/s", env)
	if rec.Code != http.StatusOK {
		return sealedReply{HTTP: rec.Code, Body: rec.Body.Bytes()}
	}
	box, err := b64.DecodeString(rec.Body.String())
	if err != nil {
		ph.t.Fatalf("a reply that is not base64url text: %.40q", rec.Body)
	}
	pt, err := open(ph.skey, box, []byte(secLabelRes), ph.sid, u64(seq))
	if err != nil {
		ph.t.Fatal("a sealed reply does not open")
	}
	n := binary.BigEndian.Uint32(pt[:4])
	var head struct {
		S int    `json:"s"`
		T string `json:"t"`
	}
	_ = json.Unmarshal(pt[4:4+n], &head)
	return sealedReply{HTTP: 200, Status: head.S, Type: head.T, Body: pt[4+n:]}
}

func (ph *testPhone) call(method, path, body string) sealedReply {
	ph.seq++
	return ph.send(ph.seq, ph.envelope(ph.seq, method, path, body))
}

// pairedPhone pairs a new encrypted phone and opens a session.
func pairedPhone(t *testing.T, p *phoneFixture, name string) *testPhone {
	t.Helper()
	pl := p.showSecureQR(t)
	ph := newTestPhone(t, p, pl.Key)
	if code := ph.pairWith(pl.Code, name); code != http.StatusOK {
		t.Fatalf("encrypted pairing: status %d", code)
	}
	if code := ph.hello(); code != http.StatusOK {
		t.Fatalf("hello: status %d", code)
	}
	return ph
}

func TestEncryptedPhonePairsAndUsesEveryRoute(t *testing.T) {
	p := newPhoneFixture(t, t.TempDir())
	pl := p.showSecureQR(t)
	if pl.Key != b64.EncodeToString(p.api.hubKey.PublicKey().Bytes()) {
		t.Fatal("the QR does not carry the Pi's public key")
	}
	ph := newTestPhone(t, p, pl.Key)
	if code := ph.pairWith(pl.Code, "Pixel 8"); code != http.StatusOK {
		t.Fatalf("pair: status %d", code)
	}
	if code := newTestPhone(t, p, pl.Key).pairWith(pl.Code, "Second"); code != http.StatusUnauthorized {
		t.Fatalf("the same code twice: status %d", code)
	}
	if code := ph.hello(); code != http.StatusOK {
		t.Fatalf("hello: status %d", code)
	}

	r := ph.call(http.MethodGet, "/api/state", "")
	var st struct {
		Home   string      `json:"home"`
		Phones []PhoneInfo `json:"phones"`
	}
	if err := json.Unmarshal(r.Body, &st); err != nil || r.Status != 200 || st.Home != "Casa demo" {
		t.Fatalf("state: %d %s", r.Status, r.Body)
	}
	if len(st.Phones) != 1 || !st.Phones[0].Encrypted || st.Phones[0].Name != "Pixel 8" {
		t.Fatalf("phones %+v", st.Phones)
	}
	if r := ph.call(http.MethodPost, "/api/security/arm", `{}`); r.Status != 200 {
		t.Fatalf("arm: %d %s", r.Status, r.Body)
	}
	if e := p.f.ev.Query(0, 1, "", false)[0]; !strings.Contains(e.Msg, `phone "Pixel 8" (192.168.0.50)`) {
		t.Fatalf("event %q does not name the phone", e.Msg)
	}
	if r := ph.call(http.MethodPost, "/api/security/disarm", `{"pin":"000000"}`); r.Status != http.StatusConflict {
		t.Fatalf("disarm with a wrong PIN: %d", r.Status)
	}
	if r := ph.call(http.MethodGet, "/api/events?limit=2", ""); r.Status != 200 || !bytes.HasPrefix(r.Body, []byte("[")) {
		t.Fatalf("events with a query: %d %.60s", r.Status, r.Body)
	}
	frame := []byte("\xff\xd8 a camera frame \xff\xd9")
	p.f.cam.PublishFrame(frame, 10)
	if r := ph.call(http.MethodGet, "/api/camera.jpg", ""); r.Status != 200 || r.Type != "image/jpeg" || !bytes.Equal(r.Body, frame) {
		t.Fatalf("camera: %d %q %d bytes", r.Status, r.Type, len(r.Body))
	}
	if r := ph.call(http.MethodGet, "/api/nothing-here", ""); r.Status != http.StatusNotFound {
		t.Fatalf("unknown route: %d", r.Status)
	}

	// The Pi keeps the phone's public key: no token, no hash, no shared key.
	raw, _ := os.ReadFile(filepath.Join(p.data, "phones.json"))
	if !bytes.Contains(raw, []byte(b64.EncodeToString(ph.priv.PublicKey().Bytes()))) || bytes.Contains(raw, []byte(`"hash"`)) ||
		bytes.Contains(raw, []byte(b64.EncodeToString(ph.key))) {
		t.Fatalf("phones.json: %s", raw)
	}
}

func TestEncryptedChannelRefusesWhatAnotherDeviceOnTheWiFiCouldTry(t *testing.T) {
	p := newPhoneFixture(t, "")
	ph := pairedPhone(t, p, "Pixel 8")

	// A recorded request, sent again, does nothing.
	env := ph.envelope(1, http.MethodPost, "/api/door/unlock", `{}`)
	if r := ph.send(1, env); r.Status != 200 {
		t.Fatalf("unlock: %d %s", r.Status, r.Body)
	}
	if r := ph.send(1, env); r.HTTP != http.StatusBadRequest {
		t.Fatalf("a replayed request: %d", r.HTTP)
	}
	// One changed byte, and nothing opens.
	env = ph.envelope(2, http.MethodGet, "/api/state", "")
	env[len(env)-1] ^= 1
	if r := ph.send(2, env); r.HTTP != http.StatusBadRequest {
		t.Fatalf("a changed request: %d", r.HTTP)
	}
	// The counter is checked only once the seal holds: 2 is still free, and
	// requests may arrive out of order.
	ph.seq = 4
	if r := ph.call(http.MethodGet, "/api/state", ""); r.Status != 200 {
		t.Fatalf("seq 5: %d", r.Status)
	}
	if r := ph.send(2, ph.envelope(2, http.MethodGet, "/api/state", "")); r.Status != 200 {
		t.Fatalf("seq 2 after 5: %d", r.Status)
	}
	// Under a session id the Pi never gave: refused before anything opens.
	other := append([]byte{}, env...)
	copy(other[:16], bytes.Repeat([]byte{7}, 16))
	if r := ph.send(2, other); r.HTTP != http.StatusUnauthorized {
		t.Fatalf("an unknown session: %d", r.HTTP)
	}
	for _, junk := range []string{"short", "not base64 !!", b64.EncodeToString([]byte("short"))} {
		if r := ph.post("/api/s", []byte(junk)); r.Code != http.StatusBadRequest {
			t.Fatalf("garbage %q: %d", junk, r.Code)
		}
	}
	if r := ph.post("/api/s", bytes.Repeat([]byte("A"), 100<<10)); r.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("a huge envelope: %d", r.Code)
	}

	// A recorded hello opens nothing, and a key the Pi does not know neither.
	body, _, _ := ph.helloBody()
	if rec, _ := ph.postJSON("/api/s/hello", body); rec.Code != http.StatusOK {
		t.Fatalf("hello: %d", rec.Code)
	}
	if rec, _ := ph.postJSON("/api/s/hello", body); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a replayed hello: %d", rec.Code)
	}
	stranger := newTestPhone(t, p, b64.EncodeToString(ph.hubPub))
	stranger.id = ph.id // claims to be the paired phone, without its key
	if code := stranger.hello(); code != http.StatusUnauthorized {
		t.Fatalf("a hello without the phone's key: %d", code)
	}

	// A pairing sealed to another key (a device posing as the Pi in between)
	// does not open, and does not spend the code.
	pl := p.showSecureQR(t)
	fake, _ := ecdh.X25519().GenerateKey(rand.Reader)
	impostor := newTestPhone(t, p, b64.EncodeToString(fake.PublicKey().Bytes()))
	if code := impostor.pairWith(pl.Code, "Mallory"); code != http.StatusUnauthorized {
		t.Fatalf("pairing sealed to another key: %d", code)
	}
	if code := newTestPhone(t, p, pl.Key).pairWith(pl.Code, "Tablet"); code != http.StatusOK {
		t.Fatalf("the code after a bad try: %d", code)
	}
	// Plain requests from the Wi-Fi still need a token.
	if rec := p.do(http.MethodGet, "/api/state", "", fromTheLAN, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token, no envelope: %d", rec.Code)
	}
}

func TestTunnelKeepsTheScreensRoutesOnThePi(t *testing.T) {
	p := newPhoneFixture(t, "")
	ph := pairedPhone(t, p, "Pixel 8")
	ph.from = fromThePi // even a phone that reaches the Pi as 127.0.0.1
	for _, path := range []string{"/api/phones/pairing", "/api/kiosk/close", "/api/kiosk/unlock", "/api/pair", "/api/auth/kiosk-session", "/api/%70air", "/api/s", "/api/s/hello", "/api/stream", "/api/camera.mjpg"} {
		if r := ph.call(http.MethodPost, path, `{"pin":"849201"}`); r.Status != http.StatusForbidden {
			t.Errorf("%s through the tunnel: %d %s", path, r.Status, r.Body)
		}
	}
	for _, path := range []string{"/api/../api/pair", "//pi/api/state", "http://pi/api/state", "/static", "api/state"} {
		if r := ph.call(http.MethodGet, path, ""); r.HTTP != http.StatusBadRequest {
			t.Errorf("%s: outer %d inner %d", path, r.HTTP, r.Status)
		}
	}
	if r := ph.call(http.MethodDelete, "/api/state", ""); r.HTTP != http.StatusBadRequest {
		t.Errorf("DELETE: %d", r.HTTP)
	}
	// Routes with {id} get the id: a phone can remove itself, with the PIN.
	if r := ph.call(http.MethodPost, "/api/phones/ph_nobody/remove", `{"pin":"849201"}`); r.Status != http.StatusNotFound {
		t.Fatalf("an unknown id: %d", r.Status)
	}
	if r := ph.call(http.MethodPost, "/api/phones/"+ph.id+"/remove", `{"pin":"849201"}`); r.Status != 200 {
		t.Fatalf("remove itself: %d %s", r.Status, r.Body)
	}
	if r := ph.call(http.MethodGet, "/api/state", ""); r.HTTP != http.StatusUnauthorized {
		t.Fatalf("after removing itself: %d", r.HTTP)
	}
}

func TestEncryptedStreamIsSealedAndEndsWhenThePhoneIsRemoved(t *testing.T) {
	p := newPhoneFixture(t, "")
	ph := pairedPhone(t, p, "Pixel 8")
	srv := httptest.NewServer(p.h)
	defer srv.Close()

	ph.seq++
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/s/stream", strings.NewReader(b64.EncodeToString(ph.envelope(ph.seq, http.MethodGet, "/api/stream", ""))))
	req.Header.Set("X-Smarthome", "1")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream: %d %q", res.StatusCode, res.Header.Get("Content-Type"))
	}
	lines := make(chan string, 64)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(res.Body)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	var n uint64
	next := func() string {
		for {
			select {
			case l, ok := <-lines:
				if !ok {
					return ""
				}
				if !strings.HasPrefix(l, "data: ") {
					if l != "" && l != "retry: 2000" {
						t.Fatalf("a line outside the seal: %q", l)
					}
					continue
				}
				box, _ := b64.DecodeString(strings.TrimPrefix(l, "data: "))
				n++
				pt, err := open(ph.skey, box, []byte(secLabelSSE), ph.sid, u64(ph.seq), u64(n))
				if err != nil {
					t.Fatalf("frame %d does not open", n)
				}
				return string(pt)
			case <-time.After(3 * time.Second):
				t.Fatal("the stream went quiet")
			}
		}
	}
	if m := next(); !strings.HasPrefix(m, "event: hello\n") {
		t.Fatalf("first frame %.40q", m)
	}
	if m := next(); !strings.HasPrefix(m, "event: state\n") || !strings.Contains(m, `"encrypted":true`) {
		t.Fatalf("second frame %.60q", m)
	}
	p.f.sse.Broadcast("state", map[string]string{"probe": "after"})
	if m := next(); !strings.Contains(m, `"probe":"after"`) {
		t.Fatalf("a pushed state: %.60q", m)
	}
	// Removing the phone ends its stream and its sessions at once.
	p.do(http.MethodPost, "/api/phones/"+ph.id+"/remove", `{"pin":"849201"}`, fromThePi, withToken(testBearerToken))
	for {
		select {
		case _, ok := <-lines:
			if !ok {
				goto ended
			}
		case <-time.After(3 * time.Second):
			t.Fatal("the stream outlived the phone")
		}
	}
ended:
	if r := ph.call(http.MethodGet, "/api/state", ""); r.HTTP != http.StatusUnauthorized {
		t.Fatalf("after removal: %d", r.HTTP)
	}
	if code := ph.hello(); code != http.StatusUnauthorized {
		t.Fatalf("hello after removal: %d", code)
	}
}

func TestEncryptedOnlyClosesTheWiFiToTokens(t *testing.T) {
	f := newFixture(t, false, 5, 2)
	k := &kioskFixture{f: f}
	k.api = NewServer(ServerConfig{
		Home: f.home, Events: f.ev, SSE: f.sse, Cam: f.cam, SnapDir: f.snapDir, BearerToken: testBearerToken,
		HomeName: "Casa demo", Addrs: []string{"127.0.0.1:8080", "192.168.0.103:8080"}, EncryptedOnly: true,
	})
	k.h = k.api.Handler()
	p := &phoneFixture{kioskFixture: k}

	pl := p.showSecureQR(t) // the Pi's own screen still works
	if r := p.pair(pl.Code, "Old app"); r.Code != http.StatusForbidden {
		t.Fatalf("token pairing from the Wi-Fi: %d", r.Code)
	}
	if rec := p.do(http.MethodGet, "/api/state", "", fromTheLAN, withToken(testBearerToken)); rec.Code != http.StatusForbidden {
		t.Fatalf("the shared token from the Wi-Fi: %d", rec.Code)
	}
	if rec := p.do(http.MethodGet, "/api/health", "", fromTheLAN, nil); rec.Code != http.StatusOK {
		t.Fatalf("health: %d", rec.Code)
	}
	if rec := p.do(http.MethodGet, "/api/state", "", fromThePi, withToken(testBearerToken)); rec.Code != http.StatusOK {
		t.Fatalf("the token on the Pi itself: %d", rec.Code)
	}
	ph := newTestPhone(t, p, pl.Key)
	if code := ph.pairWith(pl.Code, "New app"); code != http.StatusOK {
		t.Fatalf("encrypted pairing: %d", code)
	}
	if code := ph.hello(); code != http.StatusOK {
		t.Fatalf("hello: %d", code)
	}
	if r := ph.call(http.MethodPost, "/api/door/lock", `{}`); r.Status != 200 {
		t.Fatalf("lock over the channel: %d %s", r.Status, r.Body)
	}
}

func TestPiKeySurvivesRestartAndPhonesKeepWorking(t *testing.T) {
	dir := t.TempDir()
	p := newPhoneFixture(t, dir)
	ph := pairedPhone(t, p, "Pixel 8")
	info, err := os.Stat(filepath.Join(dir, "hub_key"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("hub_key: %v %v", info, err)
	}
	again := newPhoneFixture(t, dir)
	if !bytes.Equal(again.api.hubKey.PublicKey().Bytes(), p.api.hubKey.PublicKey().Bytes()) {
		t.Fatal("the Pi got a new key after a restart: every phone would have to pair again")
	}
	ph.p = again
	if code := ph.hello(); code != http.StatusOK {
		t.Fatalf("hello after restart: %d", code)
	}
	if r := ph.call(http.MethodGet, "/api/state", ""); r.Status != 200 {
		t.Fatalf("state after restart: %d", r.Status)
	}
	// Pairing again with the same key keeps one place for the phone.
	pl := again.showSecureQR(t)
	if code := ph.pairWith(pl.Code, "Pixel 8 Pro"); code != http.StatusOK {
		t.Fatalf("pair again: %d", code)
	}
	if list := again.api.phones.list(); len(list) != 1 || list[0].Name != "Pixel 8 Pro" {
		t.Fatalf("phones %+v", list)
	}
}

func TestUnreadablePiKeyIsNeverOverwritten(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "hub_key")
	first := loadHubKey(keyPath)
	if err := os.Chmod(keyPath, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(keyPath, 0o600) })
	if _, err := os.ReadFile(keyPath); err == nil {
		t.Skip("running as root: the file stays readable")
	}
	if k := loadHubKey(keyPath); bytes.Equal(k.PublicKey().Bytes(), first.PublicKey().Bytes()) {
		t.Fatal("got the old key from an unreadable file")
	}
	_ = os.Chmod(keyPath, 0o600)
	if k := loadHubKey(keyPath); !bytes.Equal(k.PublicKey().Bytes(), first.PublicKey().Bytes()) {
		t.Fatal("an unreadable key file was replaced: every phone would have to pair again")
	}
	// A file that holds no key is replaced, since no phone can use it anyway.
	if err := os.WriteFile(keyPath, []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	k := loadHubKey(keyPath)
	if again := loadHubKey(keyPath); !bytes.Equal(again.PublicKey().Bytes(), k.PublicKey().Bytes()) {
		t.Fatal("a broken key file was not replaced with a lasting key")
	}
}

func TestSessionsExpireAndStayFew(t *testing.T) {
	p := newPhoneFixture(t, "")
	now := time.Now()
	p.api.sessions.now = func() time.Time { return now }
	ph := pairedPhone(t, p, "Pixel 8")
	first := *ph
	for range secSessionsPerPh {
		now = now.Add(time.Second)
		if code := ph.hello(); code != http.StatusOK {
			t.Fatalf("hello: %d", code)
		}
	}
	if r := first.call(http.MethodGet, "/api/state", ""); r.HTTP != http.StatusUnauthorized {
		t.Fatalf("a fifth session should close the oldest: %d", r.HTTP)
	}
	if r := ph.call(http.MethodGet, "/api/state", ""); r.Status != 200 {
		t.Fatalf("newest session: %d", r.Status)
	}
	now = now.Add(secSessionTTL + time.Second)
	if r := ph.call(http.MethodGet, "/api/state", ""); r.HTTP != http.StatusUnauthorized {
		t.Fatalf("an idle session: %d", r.HTTP)
	}
	ph.hello()
	for range 25 {
		now = now.Add(time.Hour)
		ph.call(http.MethodGet, "/api/health", "")
	}
	if r := ph.call(http.MethodGet, "/api/state", ""); r.HTTP != http.StatusUnauthorized {
		t.Fatalf("a session past a day: %d", r.HTTP)
	}
}

func TestReplayWindow(t *testing.T) {
	var s secSession
	for _, c := range []struct {
		seq uint64
		ok  bool
	}{{0, false}, {1, true}, {1, false}, {3, true}, {2, true}, {2, false}, {100, true}, {37, true}, {36, false}, {37, false}, {99, true}, {1000, true}, {100, false}} {
		if got := s.accept(c.seq); got != c.ok {
			t.Fatalf("seq %d: %v, want %v", c.seq, got, c.ok)
		}
	}
}
