package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"smarthome/internal/camera"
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
	apiSrv := NewServer(ServerConfig{
		Home:        h,
		Events:      ev,
		SSE:         sse,
		Cam:         cam,
		Sim:         simA,
		Monitor:     mon,
		SerialPort:  "auto",
		SnapDir:     snapDir,
		BearerToken: testBearerToken,
		MaxMJPEG:    maxMJPEG,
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
