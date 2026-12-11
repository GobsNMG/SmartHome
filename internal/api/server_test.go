package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"smarthome/internal/camera"
	"smarthome/internal/energy"
	"smarthome/internal/events"
	"smarthome/internal/hub"
	"smarthome/internal/monitor"
	"smarthome/internal/serial"
)

const testBearerToken = "0123456789abcdef0123456789abcdef0123456789abcdef"

type apiFixture struct {
	home    *hub.Home
	ev      *events.EventLog
	sse     *SSEHub
	cam     *camera.Camera
	sim     *serial.SimArduino
	snapDir string
	srv     *httptest.Server
}

func newFixture(t *testing.T, withSim bool, maxSSE, maxMJPEG int) *apiFixture {
	t.Helper()
	dir := t.TempDir()
	snapDir := filepath.Join(dir, "snapshots")
	if err := os.MkdirAll(snapDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ev, err := events.OpenEventLog(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ev.Close)
	users, err := hub.OpenUserStore(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	v, _ := serial.NewVerifier("fnv16", "test-secret")
	cam := camera.NewCamera(camera.CameraConfig{Width: 64, Height: 48, FPS: 10, Threshold: 0.03}, snapDir)
	sse := NewSSEHub(maxSSE)
	ev.Subscribe(func(e events.Event) { sse.Broadcast("event", e) })

	var link *serial.Link
	send := func(c serial.Command) error {
		if link == nil {
			return nil
		}
		return link.Send(c)
	}

	h := hub.NewHome(hub.HomeConfig{
		UnlockMs:       5000,
		ExitDelay:      0,
		GasAlarmBelow:  100,
		TempAlarmAbove: 40,
		RFIDAuthority:  "pi",
		PINHash:        hub.HashPIN("849201"),
		PINConfigured:  true,
		Sim:            withSim,
	}, v, users, ev, hub.NewAppliances(), cam, send, func() {})

	var simA *serial.SimArduino
	if withSim {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		simA = serial.NewSimArduino(v)
		link = serial.NewLink(simA.Dial(ctx), v, h.LastSeq, h.HandleLine, h.OnConnect)
		go link.Run(ctx)
	} else {
		h.OnConnect(true, nil)
		tc, hm := 22.5, 45.0
		h.HandleLine(serial.EncodeFrame(serial.Telemetry{Seq: 1, Temp: &tc, Hum: &hm, Gas: 1015, RFID: "NONE", Trigger: serial.TriggerInit}, v))
	}

	mon := monitor.NewCollector("test", withSim, dir)
	webFS := fstest.MapFS{
		"index.html":        {Data: []byte("<!doctype html><div id=\"root\"></div>")},
		"favicon.svg":       {Data: []byte("<svg></svg>")},
		"assets/app-123.js": {Data: []byte("console.log('ok');")},
	}
	apiSrv := NewServer(ServerConfig{
		Home:        h,
		Events:      ev,
		SSE:         sse,
		Cam:         cam,
		Sim:         simA,
		Monitor:     mon,
		Energy:      energy.Open(energy.Config{Appliances: func() float64 { return 100 }}),
		SerialPort:  "auto",
		SnapDir:     snapDir,
		BearerToken: testBearerToken,
		MaxMJPEG:    maxMJPEG,
		WebFS:       webFS,
		WebVersion:  "abcdef123456",
	})
	ts := httptest.NewServer(apiSrv.Handler())
	t.Cleanup(ts.Close)
	return &apiFixture{home: h, ev: ev, sse: sse, cam: cam, sim: simA, snapDir: snapDir, srv: ts}
}

func makeJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 32, 24))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func authReq(method, url string, body []byte) *http.Request {
	req, _ := http.NewRequest(method, url, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testBearerToken)
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("X-Smarthome", "1")
		req.Header.Set("Content-Type", "application/json")
	}
	return req
}

func TestWeatherNeedsTheToken(t *testing.T) {
	f := newFixture(t, false, 10, 4)
	for want, get := range map[int]func() (*http.Response, error){
		http.StatusOK: func() (*http.Response, error) {
			return http.DefaultClient.Do(authReq(http.MethodGet, f.srv.URL+"/api/weather", nil))
		},
		http.StatusUnauthorized: func() (*http.Response, error) { return http.Get(f.srv.URL + "/api/weather") },
	} {
		res, err := get()
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("status %d, want %d", res.StatusCode, want)
		}
	}
}

func TestEnergyReport(t *testing.T) {
	f := newFixture(t, false, 10, 4)
	for query, want := range map[string]int{"": 24, "?range=today": 24, "?range=7d": 7, "?range=30d": 30} {
		res, err := http.DefaultClient.Do(authReq(http.MethodGet, f.srv.URL+"/api/energy"+query, nil))
		if err != nil {
			t.Fatal(err)
		}
		var r energy.Report
		err = json.NewDecoder(res.Body).Decode(&r)
		res.Body.Close()
		if err != nil || res.StatusCode != http.StatusOK || r.Now.HouseW <= 100 || r.Now.Price <= 0 {
			t.Errorf("%q: %d %v %+v", query, res.StatusCode, err, r.Now)
		}
		// Two days a year have 23 or 25 hours.
		if n := len(r.Points); n != want && !(want == 24 && n >= 23 && n <= 25) {
			t.Errorf("%q: %d points, want %d", query, n, want)
		}
	}
	res, err := http.DefaultClient.Do(authReq(http.MethodGet, f.srv.URL+"/api/energy?range=year", nil))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("an unknown range: %d, want 400", res.StatusCode)
	}
	if res, err = http.Get(f.srv.URL + "/api/energy"); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("without a token: %d, want 401", res.StatusCode)
	}
}

func TestHealthPublicAndNoLoopbackBypassOrQueryToken(t *testing.T) {
	f := newFixture(t, false, 10, 4)

	// GET /api/health is public and includes security headers.
	res, err := http.Get(f.srv.URL + "/api/health")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("health status=%d nosniff=%q", res.StatusCode, res.Header.Get("X-Content-Type-Options"))
	}

	// Loopback request WITHOUT Authorization must receive 401 (no loopback bypass).
	res, err = http.Get(f.srv.URL + "/api/state")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on loopback without Bearer token, got %d", res.StatusCode)
	}

	// Token in URL query string (?token=...) must be rejected with 401.
	res, err = http.Get(f.srv.URL + "/api/state?token=" + testBearerToken)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for ?token= query auth, got %d", res.StatusCode)
	}

	// Valid Bearer header succeeds and returns sensors + system monitor data.
	res, err = http.DefaultClient.Do(authReq(http.MethodGet, f.srv.URL+"/api/state", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("state with Bearer: %d", res.StatusCode)
	}
	var payload StatePayload
	if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if payload.Sensors == nil || payload.Sensors.Gas != 1015 || payload.System == nil || payload.System.BackendStatus != "ok" {
		t.Fatalf("unexpected state payload: %+v", payload)
	}
}

func TestSSEStreamHelloStateEventAndConcurrencyLimit(t *testing.T) {
	f := newFixture(t, false, 1, 2)

	res, err := http.DefaultClient.Do(authReq(http.MethodGet, f.srv.URL+"/api/stream", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("stream status %d", res.StatusCode)
	}

	sc := bufio.NewScanner(res.Body)
	sc.Buffer(nil, 1<<20)
	var lines []string
	for len(lines) < 5 && sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if len(lines) < 5 || lines[0] != "retry: 2000" || lines[1] != "event: hello" || lines[4] != "event: state" {
		t.Fatalf("unexpected SSE prelude: %q", lines)
	}

	// Second concurrent SSE client exceeds maxSSE=1 and must receive 503.
	res2, err := http.DefaultClient.Do(authReq(http.MethodGet, f.srv.URL+"/api/stream", nil))
	if err != nil {
		t.Fatal(err)
	}
	res2.Body.Close()
	if res2.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when SSE limit exceeded, got %d", res2.StatusCode)
	}
}

func TestCameraJPEGTouchViewerMJPEGLimitAndSnapshots(t *testing.T) {
	f := newFixture(t, false, 5, 1)
	jpg := makeJPEG(t)
	f.cam.PublishFrame(jpg, 10)

	// /api/camera.jpg returns JPEG and activates TouchViewer lease.
	res, err := http.DefaultClient.Do(authReq(http.MethodGet, f.srv.URL+"/api/camera.jpg", nil))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("camera.jpg status=%d ct=%q", res.StatusCode, res.Header.Get("Content-Type"))
	}
	if f.cam.Viewers() != 1 {
		t.Fatalf("expected TouchViewer to activate Viewers()==1, got %d", f.cam.Viewers())
	}

	// /api/snapshots/{name}: valid snapshot served, traversal blocked.
	snap := f.cam.Snapshot("intruder")
	if snap == "" {
		t.Fatal("failed to save test snapshot")
	}
	res, err = http.DefaultClient.Do(authReq(http.MethodGet, f.srv.URL+"/api/snapshots/"+snap, nil))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("valid snapshot got %d", res.StatusCode)
	}
	res, err = http.DefaultClient.Do(authReq(http.MethodGet, f.srv.URL+"/api/snapshots/..%2Fevents.jsonl", nil))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("path traversal should return 404, got %d", res.StatusCode)
	}

	// /api/camera.mjpg enforces maxMJPEG=1.
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	req1 := authReq(http.MethodGet, f.srv.URL+"/api/camera.mjpg", nil).WithContext(ctx1)
	res1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatal(err)
	}
	defer res1.Body.Close()
	if res1.StatusCode != http.StatusOK {
		t.Fatalf("first mjpeg status %d", res1.StatusCode)
	}
	// Read one header line to confirm the first stream has acquired its slot.
	br := bufio.NewReader(res1.Body)
	if line, err := br.ReadString('\n'); err != nil || !strings.Contains(line, "--frame") {
		t.Fatalf("first mjpeg frame header: %q err=%v", line, err)
	}

	res2, err := http.DefaultClient.Do(authReq(http.MethodGet, f.srv.URL+"/api/camera.mjpg", nil))
	if err != nil {
		t.Fatal(err)
	}
	res2.Body.Close()
	if res2.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for second mjpeg stream when limit=1, got %d", res2.StatusCode)
	}
}

func TestBodyLimitUnknownFieldAndCSRFGuard(t *testing.T) {
	f := newFixture(t, false, 5, 2)

	// Missing X-Smarthome header on POST -> 403.
	req, _ := http.NewRequest(http.MethodPost, f.srv.URL+"/api/security/arm", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+testBearerToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("missing X-Smarthome got %d, want 403", res.StatusCode)
	}

	// Unknown JSON field -> 400.
	res, err = http.DefaultClient.Do(authReq(http.MethodPost, f.srv.URL+"/api/security/arm", []byte(`{"unexpected":1}`)))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown field got %d, want 400", res.StatusCode)
	}

	// Oversized body (> 16 KiB) -> 413.
	huge := append([]byte(`{"name":"`), bytes.Repeat([]byte("a"), 20<<10)...)
	huge = append(huge, []byte(`"}`)...)
	res, err = http.DefaultClient.Do(authReq(http.MethodPost, f.srv.URL+"/api/users/enroll", huge))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body got %d, want 413", res.StatusCode)
	}
}

func TestEndToEndSimulatorGasAlertNeverOpensDoor(t *testing.T) {
	f := newFixture(t, true, 5, 2)

	// Wait for simulator telemetry to arrive over serial.Link.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if f.home.State().Link.Online {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !f.home.State().Link.Online {
		t.Fatal("simulator telemetry did not come online")
	}

	// Inject simulated gas leak via API.
	res, err := http.DefaultClient.Do(authReq(http.MethodPost, f.srv.URL+"/api/sim/gas", []byte(`{"on":true}`)))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("sim gas inject status %d", res.StatusCode)
	}

	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		st := f.home.State()
		if st.Security.GasEmergency {
			if st.Door.Relay != 0 {
				t.Fatalf("door relay opened during gas emergency: %+v", st.Door)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("gas emergency was not triggered by simulator: %+v", f.home.State())
}

func TestStaticWebServingStrictCSPAndAPISeparation(t *testing.T) {
	f := newFixture(t, false, 5, 2)

	// 1. Static dashboard index is publicly readable with no-cache and strict CSP.
	res, err := http.Get(f.srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), `<div id="root">`) {
		t.Fatalf("GET /: status=%d body=%q", res.StatusCode, string(body))
	}
	if cc := res.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("GET / Cache-Control=%q, want no-cache", cc)
	}
	csp := res.Header.Get("Content-Security-Policy")
	for _, must := range []string{"script-src 'self'", "img-src 'self' blob:", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, must) {
			t.Fatalf("CSP %q missing %q", csp, must)
		}
	}

	// 2. Hashed static asset gets immutable caching.
	res, err = http.Get(f.srv.URL + "/assets/app-123.js")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(res.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("GET /assets/app-123.js: status=%d cc=%q", res.StatusCode, res.Header.Get("Cache-Control"))
	}

	// 3. Mutating method on static route returns 405.
	res, err = http.Post(f.srv.URL+"/", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST / got %d, want 405", res.StatusCode)
	}

	// 4. Unknown /api/* without auth returns 401 JSON (never index.html).
	res, err = http.Get(f.srv.URL + "/api/does-not-exist")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized || strings.Contains(string(body), "<html") {
		t.Fatalf("unauth unknown API: status=%d body=%q", res.StatusCode, string(body))
	}

	// 5. Unknown /api/* (including Phase 5 /api/history) WITH valid Bearer returns 404 JSON (never index.html).
	for _, p := range []string{"/api/does-not-exist", "/api/history"} {
		res, err = http.DefaultClient.Do(authReq(http.MethodGet, f.srv.URL+p, nil))
		if err != nil {
			t.Fatal(err)
		}
		body, _ = io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound || !strings.Contains(res.Header.Get("Content-Type"), "application/json") || strings.Contains(string(body), "<html") {
			t.Fatalf("auth %s: status=%d ct=%q body=%q", p, res.StatusCode, res.Header.Get("Content-Type"), string(body))
		}
	}

	// 6. SSE hello includes the embedded web version hash.
	res, err = http.DefaultClient.Do(authReq(http.MethodGet, f.srv.URL+"/api/stream", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(nil, 1<<20)
	var helloData string
	for range 6 {
		if !sc.Scan() {
			break
		}
		line := sc.Text()
		if strings.HasPrefix(line, "data: ") && helloData == "" {
			helloData = strings.TrimPrefix(line, "data: ")
		}
	}
	if !strings.Contains(helloData, `"web":"abcdef123456"`) {
		t.Fatalf("SSE hello missing web hash: %q", helloData)
	}
}

func TestDashboardControlEndpointsEndToEnd(t *testing.T) {
	f := newFixture(t, true, 5, 2)

	// Wait for simulator telemetry online.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if f.home.State().Link.Online {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !f.home.State().Link.Online {
		t.Fatal("simulator telemetry did not come online")
	}

	mustPost := func(path, payload string, wantStatus int) map[string]any {
		t.Helper()
		res, err := http.DefaultClient.Do(authReq(http.MethodPost, f.srv.URL+path, []byte(payload)))
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		if res.StatusCode != wantStatus {
			t.Fatalf("POST %s got %d (want %d), body=%v", path, res.StatusCode, wantStatus, out)
		}
		return out
	}

	// Door unlock & lock.
	mustPost("/api/door/unlock", `{}`, http.StatusOK)
	mustPost("/api/door/lock", `{}`, http.StatusOK)

	// Security arm, wrong PIN disarm (409), correct PIN disarm (200).
	mustPost("/api/security/arm", `{}`, http.StatusOK)
	if f.home.State().Security.Mode != "AWAY" {
		t.Fatalf("expected AWAY mode after arm, got %s", f.home.State().Security.Mode)
	}
	mustPost("/api/security/disarm", `{"pin":"000000"}`, http.StatusConflict)
	mustPost("/api/security/disarm", `{"pin":"849201"}`, http.StatusOK)
	if f.home.State().Security.Mode != "HOME" {
		t.Fatalf("expected HOME mode after disarm, got %s", f.home.State().Security.Mode)
	}

	// Security lockdown engage & release (with PIN) + ack + replay/spoof self-tests.
	mustPost("/api/security/lockdown", `{"on":true}`, http.StatusOK)
	mustPost("/api/security/lockdown", `{"on":false,"pin":"849201"}`, http.StatusOK)
	mustPost("/api/security/ack", `{}`, http.StatusOK)
	for _, kind := range []string{"replay", "spoof"} {
		out := mustPost("/api/security/test", `{"kind":"`+kind+`"}`, http.StatusOK)
		if v, _ := out["verdict"].(string); v == "" {
			t.Fatalf("security test %s returned empty verdict: %v", kind, out)
		}
	}

	// Appliances patch (light dimmer, ac setpoint/mode, fan speed).
	mustPost("/api/appliances/light-living", `{"on":true,"level":60}`, http.StatusOK)
	mustPost("/api/appliances/ac-living", `{"on":true,"target":23.5,"mode":"cool"}`, http.StatusOK)
	mustPost("/api/appliances/fan-kitchen", `{"on":true,"level":2}`, http.StatusOK)
	if f.home.State().PowerW <= 0 {
		t.Fatalf("expected positive power_w after turning appliances on, got %v", f.home.State().PowerW)
	}

	// Users enroll + simulated RFID scan + disable/enable + delete.
	mustPost("/api/users/enroll", `{"name":"Alice","pin":"849201"}`, http.StatusOK)
	if f.home.State().Enroll == nil || f.home.State().Enroll.Name != "Alice" {
		t.Fatalf("expected enroll active for Alice, got %+v", f.home.State().Enroll)
	}
	mustPost("/api/sim/rfid", `{"tag":"A1B2C3D4"}`, http.StatusOK)
	deadline = time.Now().Add(3 * time.Second)
	var userID string
	for time.Now().Before(deadline) {
		users := f.home.State().Users
		if len(users) == 1 {
			userID = users[0].ID
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if userID == "" {
		t.Fatalf("expected enrolled user after simulated RFID scan, got %+v", f.home.State().Users)
	}
	mustPost("/api/users/"+userID+"/enable", `{"on":false,"pin":"849201"}`, http.StatusOK)
	mustPost("/api/users/"+userID+"/enable", `{"on":true,"pin":"849201"}`, http.StatusOK)
	mustPost("/api/users/"+userID+"/delete", `{"pin":"849201"}`, http.StatusOK)
	if len(f.home.State().Users) != 0 {
		t.Fatalf("expected 0 users after delete, got %+v", f.home.State().Users)
	}

	// Cancel enroll endpoint & sim motion endpoint.
	mustPost("/api/users/enroll", `{"name":"Bob","pin":"849201"}`, http.StatusOK)
	mustPost("/api/users/enroll/cancel", `{}`, http.StatusOK)
	if f.home.State().Enroll != nil {
		t.Fatalf("expected enroll cleared after cancel, got %+v", f.home.State().Enroll)
	}
	mustPost("/api/sim/motion", `{}`, http.StatusOK)
}
