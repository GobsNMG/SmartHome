package api

import (
	"bytes"
	"crypto/ecdh"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"smarthome/internal/camera"
	"smarthome/internal/energy"
	"smarthome/internal/events"
	"smarthome/internal/hub"
	"smarthome/internal/monitor"
	"smarthome/internal/serial"
	"smarthome/internal/weather"
)

const (
	maxJSONBodyBytes   = 16 << 10
	jsonWriteDeadline  = 15 * time.Second
	snapshotViewerTTL  = 5 * time.Second
	sseHeartbeatPeriod = 15 * time.Second
)

// ServerConfig configures the Phase 3 core HTTP/SSE server.
// Full multi-user authentication, RBAC, kiosk session cookies, and SQLite
// history/alerts are introduced in Phases 4-6; in Phase 3 every protected route
// enforces Authorization: Bearer <token> with NO loopback bypass and NO URL
// query token support.
type ServerConfig struct {
	Home        *hub.Home
	Events      *events.EventLog
	SSE         *SSEHub
	Cam         *camera.Camera
	Sim         *serial.SimArduino
	Monitor     *monitor.Collector
	Energy      *energy.Energy   // nil = no energy reports
	Weather     *weather.Weather // nil = no forecast
	SerialPort  string
	SnapDir     string
	BearerToken string
	MaxMJPEG    int
	WebFS       fs.FS
	WebVersion  string
	// DataDir keeps the kiosk sessions across restarts ("" = memory only).
	DataDir string
	// KioskBootstrap is the file for the one-time secret the Pi's screen signs
	// in with, readable by KioskGroup ("" = off; see kiosk_session.go).
	KioskBootstrap string
	KioskGroup     string
	// HomeName and Addrs go into the QR code phones pair with (phones.go):
	// which home this is, and the listen addresses (loopback left out).
	HomeName string
	Addrs    []string
	// EncryptedOnly: from the network, only the encrypted channel opens the
	// API (securechan.go); tokens then work from the Pi itself only.
	EncryptedOnly bool
}

type Server struct {
	home        *hub.Home
	events      *events.EventLog
	sse         *SSEHub
	cam         *camera.Camera
	sim         *serial.SimArduino
	mon         *monitor.Collector
	energy      *energy.Energy
	weather     *weather.Weather
	serialPort  string
	snapDir     string
	bearerToken string
	maxMJPEG    int32
	mjpegActive atomic.Int32
	webFS       fs.FS
	webVersion  string
	kiosk       *kioskAuth
	phones      *phoneAuth
	homeName    string
	listenAddrs []string
	hubKey      *ecdh.PrivateKey // the Pi's own key for the encrypted channel
	sessions    *secSessions
	secureOnly  bool
	// link: this home's link to its building's alarm hub (buildinglink.go);
	// bld: set when this hub IS a building's alarm hub (building.go).
	link *buildingLink
	bld  *building
}

func NewServer(cfg ServerConfig) *Server {
	maxMJPEG := cfg.MaxMJPEG
	if maxMJPEG < 1 {
		maxMJPEG = 4
	}
	sse := cfg.SSE
	if sse == nil {
		sse = NewSSEHub(20)
	}
	kioskStore, phoneStore, keyStore, linkStore := "", "", "", ""
	if cfg.DataDir != "" {
		kioskStore = filepath.Join(cfg.DataDir, "kiosk_sessions.json")
		phoneStore = filepath.Join(cfg.DataDir, "phones.json")
		keyStore = filepath.Join(cfg.DataDir, "hub_key")
		linkStore = filepath.Join(cfg.DataDir, "building.json")
	}
	homeName := cfg.HomeName
	if homeName == "" {
		homeName = "Smart Home"
	}
	return &Server{
		home:        cfg.Home,
		events:      cfg.Events,
		sse:         sse,
		cam:         cfg.Cam,
		sim:         cfg.Sim,
		mon:         cfg.Monitor,
		energy:      cfg.Energy,
		weather:     cfg.Weather,
		serialPort:  cfg.SerialPort,
		snapDir:     filepath.Clean(cfg.SnapDir),
		bearerToken: cfg.BearerToken,
		maxMJPEG:    int32(maxMJPEG),
		webFS:       cfg.WebFS,
		webVersion:  cfg.WebVersion,
		kiosk:       newKioskAuth(cfg.KioskBootstrap, cfg.KioskGroup, kioskStore),
		phones:      newPhoneAuth(phoneStore),
		homeName:    homeName,
		listenAddrs: cfg.Addrs,
		hubKey:      loadHubKey(keyStore),
		sessions:    newSecSessions(),
		secureOnly:  cfg.EncryptedOnly,
		link:        newBuildingLink(linkStore),
	}
}

// NewHTTPServer builds an *http.Server with safe timeouts that do not kill
// long-lived SSE or MJPEG streams (per-route write deadlines are applied via
// http.ResponseController).
func NewHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}

// StatePayload wraps hub.State with live Raspberry Pi / backend diagnostics.
type StatePayload struct {
	hub.State
	System *monitor.Snapshot `json:"system,omitempty"`
	// Home is this home's name; Phones the phones paired with it (no tokens).
	Home   string      `json:"home"`
	Phones []PhoneInfo `json:"phones"`
	// Building is the link to the building's alarm hub, with its warnings.
	Building *BuildingLinkView `json:"building,omitempty"`
}

// BuildState produces the unified state payload shared by GET /api/state and
// SSE state pushes.
func (s *Server) BuildState() StatePayload {
	st := s.home.State()
	payload := StatePayload{State: st, Home: s.homeName, Phones: s.phones.list(), Building: s.link.view()}
	if s.mon != nil {
		port := s.serialPort
		if st.Sim {
			port = "sim"
		}
		snap := s.mon.Collect(s.sse.Count(), int(s.mjpegActive.Load()), monitor.SerialStatus{
			Connected: st.Link.Connected,
			Online:    st.Link.Online,
			Port:      port,
			SigMode:   st.Link.SigMode,
			Seq:       st.Link.Seq,
		})
		payload.System = &snap
	}
	return payload
}

func (s *Server) Handler() http.Handler {
	if s.bld != nil {
		return s.buildingHandler()
	}
	mux := http.NewServeMux()

	// Public minimal health endpoint (no secrets, no sensitive internals).
	mux.HandleFunc("GET /api/health", s.withJSONDeadline(s.health))

	// The Pi's own screen trades its one-time secret for a session cookie.
	mux.HandleFunc("POST /api/auth/kiosk-session", s.withJSONDeadline(s.openKioskSession))
	// A phone trades the code of the QR on the Pi's screen for its own token;
	// the screen shows that QR, and any client removes a phone, with the PIN.
	mux.HandleFunc("POST /api/pair", s.withJSONDeadline(s.pairPhone))
	mux.HandleFunc("POST /api/phones/pairing", s.withJSONDeadline(s.onlyFromThePi(s.startPairing)))
	mux.HandleFunc("POST /api/phones/{id}/remove", s.withJSONDeadline(s.removePhone))

	// The encrypted channel (securechan.go): a session, then any route above
	// or below sealed inside POST /api/s, and the live stream sealed.
	mux.HandleFunc("POST /api/s/hello", s.withJSONDeadline(s.secHello))
	mux.HandleFunc("POST /api/s", s.withJSONDeadline(s.tunnel(mux)))
	mux.HandleFunc("POST /api/s/stream", s.secStream)

	// The building's alarm hub (buildinglink.go): linked from the Pi's screen
	// with a code from the building's screen and the PIN.
	mux.HandleFunc("POST /api/building/link", s.withJSONDeadline(s.onlyFromThePi(s.linkBuilding)))
	mux.HandleFunc("POST /api/building/unlink", s.withJSONDeadline(s.onlyFromThePi(s.unlinkBuilding)))

	// Monitoring endpoints (Bearer-authenticated; no loopback bypass).
	mux.HandleFunc("GET /api/state", s.withJSONDeadline(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, s.BuildState())
	}))
	mux.HandleFunc("GET /api/stream", s.stream)
	mux.HandleFunc("GET /api/events", s.withJSONDeadline(s.listEvents(false)))
	mux.HandleFunc("GET /api/alerts", s.withJSONDeadline(s.listEvents(true)))

	// Solar panels, consumption and the hourly price (internal/energy).
	mux.HandleFunc("GET /api/energy", s.withJSONDeadline(s.energyReport))
	// The forecast of the top bar (internal/weather).
	mux.HandleFunc("GET /api/weather", s.withJSONDeadline(s.weatherReport))

	// Camera & snapshot endpoints (Bearer-authenticated; no ?token= in URL).
	mux.HandleFunc("GET /api/camera.mjpg", s.mjpeg)
	mux.HandleFunc("GET /api/camera.jpg", s.withJSONDeadline(s.cameraJPEG))
	mux.HandleFunc("GET /api/snapshots/{name}", s.withJSONDeadline(s.snapshot))

	// Local control endpoints migrated from HackAtlonACIEE (Bearer + X-Smarthome: 1;
	// RBAC kiosk/admin separation will be enforced in Phase 5).
	mux.HandleFunc("POST /api/door/unlock", s.withJSONDeadline(s.act(func(r *http.Request, b body) error { return s.home.UnlockDoor(who(r), b.Ms) })))
	mux.HandleFunc("POST /api/door/lock", s.withJSONDeadline(s.act(func(r *http.Request, b body) error { return s.home.LockDoor(who(r)) })))
	mux.HandleFunc("POST /api/security/arm", s.withJSONDeadline(s.act(func(r *http.Request, b body) error { return s.home.Arm(who(r)) })))
	mux.HandleFunc("POST /api/security/disarm", s.withJSONDeadline(s.act(func(r *http.Request, b body) error { return s.home.Disarm(b.PIN, who(r)) })))
	mux.HandleFunc("POST /api/security/lockdown", s.withJSONDeadline(s.act(func(r *http.Request, b body) error { return s.home.SetLockdown(b.On, b.PIN, who(r)) })))
	// The dashboard on the Pi's screen closes itself (window.close()) once the
	// hub has checked the PIN: the hub never signals another program.
	mux.HandleFunc("POST /api/kiosk/close", s.withJSONDeadline(s.onlyFromThePi(s.act(func(r *http.Request, b body) error {
		return s.home.CloseKiosk(b.PIN, who(r))
	}))))
	// The dashboard on the Pi's screen locks its own touch; the hub checks the PIN that unlocks it.
	mux.HandleFunc("POST /api/kiosk/unlock", s.withJSONDeadline(s.onlyFromThePi(s.act(func(r *http.Request, b body) error {
		return s.home.UnlockKiosk(b.PIN, who(r))
	}))))
	mux.HandleFunc("POST /api/security/ack", s.withJSONDeadline(s.act(func(r *http.Request, b body) error { s.home.Acknowledge(who(r)); return nil })))
	mux.HandleFunc("POST /api/security/test", s.withJSONDeadline(func(w http.ResponseWriter, r *http.Request) {
		var b body
		if !readBody(w, r, &b) {
			return
		}
		verdict, err := s.home.SecurityTest(b.Kind)
		if err != nil {
			writeError(w, http.StatusConflict, "conflict", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"verdict": verdict})
	}))

	mux.HandleFunc("POST /api/appliances/{id}", s.withJSONDeadline(func(w http.ResponseWriter, r *http.Request) {
		var p hub.AppliancePatch
		if !readBody(w, r, &p) {
			return
		}
		if err := s.home.SetAppliance(r.PathValue("id"), p, who(r)); err != nil {
			writeError(w, http.StatusConflict, "conflict", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))

	// The family's buttons and vacation modes (presets.go).
	s.presetRoutes(mux)

	mux.HandleFunc("POST /api/users/enroll", s.withJSONDeadline(s.act(func(r *http.Request, b body) error { return s.home.StartEnroll(b.Name, b.PIN) })))
	mux.HandleFunc("POST /api/users/enroll/cancel", s.withJSONDeadline(s.act(func(r *http.Request, b body) error { s.home.CancelEnroll(); return nil })))
	mux.HandleFunc("POST /api/users/{id}/delete", s.withJSONDeadline(s.act(func(r *http.Request, b body) error { return s.home.DeleteUser(r.PathValue("id"), b.PIN) })))
	mux.HandleFunc("POST /api/users/{id}/enable", s.withJSONDeadline(s.act(func(r *http.Request, b body) error {
		return s.home.SetUserEnabled(r.PathValue("id"), b.On, b.PIN)
	})))

	mux.HandleFunc("POST /api/sim/{kind}", s.withJSONDeadline(s.act(func(r *http.Request, b body) error {
		if s.sim == nil {
			return errors.New("simulator not enabled (start with -sim)")
		}
		arg := b.Tag
		if k := r.PathValue("kind"); k == "gas" || k == "heat" {
			arg = map[bool]string{true: "on", false: "off"}[b.On]
		}
		return s.sim.Inject(r.PathValue("kind"), arg)
	})))

	// Unmatched /api/* routes MUST always return JSON 404 and never fall back to index.html.
	mux.HandleFunc("/api/", s.withJSONDeadline(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "API endpoint not found")
	}))

	// Embedded static dashboard (web/dist) served exclusively for non-/api/* paths
	// (method GET/HEAD is enforced by secure() middleware; method-less "/" stays
	// strictly less specific than "/api/" in Go's ServeMux).
	if s.webFS != nil {
		static := http.FileServerFS(s.webFS)
		mux.Handle("/", s.withJSONDeadline(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api" {
				writeError(w, http.StatusNotFound, "not_found", "API endpoint not found")
				return
			}
			static.ServeHTTP(w, r)
		}))
	}

	return s.secure(mux)
}

var snapName = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}\.[0-9]{3}-[a-z-]+\.jpg$`)

type body struct {
	Ms   int    `json:"ms,omitempty"`
	PIN  string `json:"pin,omitempty"`
	On   bool   `json:"on,omitempty"`
	Name string `json:"name,omitempty"`
	Kind string `json:"kind,omitempty"`
	Tag  string `json:"tag,omitempty"`
}

type apiErrorEnvelope struct {
	Error apiError `json:"error"`
}

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, apiErrorEnvelope{Error: apiError{Code: code, Message: msg}})
}

func (s *Server) withJSONDeadline(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.SetWriteDeadline(time.Now().Add(jsonWriteDeadline))
		next(w, r)
	}
}

func (s *Server) act(fn func(*http.Request, body) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var b body
		if !readBody(w, r, &b) {
			return
		}
		if err := fn(r, b); err != nil {
			writeError(w, http.StatusConflict, "conflict", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

func readBody(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds 16 KiB limit")
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
		return false
	}
	return true
}

// onlyFromThePi refuses a route to everyone but the Pi itself (loopback).
func (s *Server) onlyFromThePi(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isLoopback(r) {
			writeError(w, http.StatusForbidden, "forbidden", "only the Pi's own screen can do this")
			return
		}
		next(w, r)
	}
}

// bearerAuthorized lets in SMARTHOME_API_TOKEN or a paired phone's own token.
func (s *Server) bearerAuthorized(r *http.Request) (*http.Request, bool) {
	tok, hasBearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !hasBearer {
		return r, false
	}
	if s.bearerToken != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(s.bearerToken)) == 1 {
		return r, true
	}
	return s.phoneAuthorized(r, tok)
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func who(r *http.Request) string {
	if name, ok := r.Context().Value(phoneKey{}).(string); ok {
		return fmt.Sprintf("phone %q (%s)", name, clientIP(r))
	}
	return "api (" + clientIP(r) + ")"
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	st := s.home.State()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "ok",
		"mode":             "home",
		"backend_ok":       true,
		"serial_connected": st.Link.Connected,
		"serial_online":    st.Link.Online,
		"timestamp":        time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) listEvents(alerts bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 || limit > events.MaxQueryLimit {
			limit = 100
		}
		writeJSON(w, http.StatusOK, s.events.Query(since, limit, r.URL.Query().Get("kind"), alerts))
	}
}

// energyReport answers GET /api/energy?range=today|7d|30d.
func (s *Server) energyReport(w http.ResponseWriter, r *http.Request) {
	if s.energy == nil {
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "energy reports are off")
		return
	}
	period := r.URL.Query().Get("range")
	if period == "" {
		period = energy.Today
	}
	report, err := s.energy.Report(period, time.Now())
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, report)
}

// weatherReport answers GET /api/weather; without "now" there is no forecast.
func (s *Server) weatherReport(w http.ResponseWriter, r *http.Request) {
	var report weather.Report
	if s.weather != nil {
		report = s.weather.Report(time.Now())
	}
	writeJSON(w, http.StatusOK, report)
}

func (s *Server) cameraJPEG(w http.ResponseWriter, r *http.Request) {
	if s.cam == nil {
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "camera disabled")
		return
	}
	if s.cam.TouchViewer(snapshotViewerTTL) {
		s.home.PokeAI()
	}
	f, _ := s.cam.Latest()
	if f == nil {
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "no camera frame")
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(f)
}

func (s *Server) snapshot(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !snapName.MatchString(name) || s.snapDir == "" {
		writeError(w, http.StatusNotFound, "not_found", "snapshot not found")
		return
	}
	target := filepath.Clean(filepath.Join(s.snapDir, name))
	if filepath.Dir(target) != s.snapDir {
		writeError(w, http.StatusNotFound, "not_found", "snapshot not found")
		return
	}
	info, err := os.Stat(target)
	if err != nil || info.IsDir() {
		writeError(w, http.StatusNotFound, "not_found", "snapshot not found")
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	http.ServeFile(w, r, target)
}

// stream sends hello, state, event, and heartbeat messages over SSE.
func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	s.streamWith(w, r, func(msg []byte) []byte { return msg }, func() bool { return true })
}

// streamWith runs a stream, passing every message through frame (the
// encrypted stream seals it) and ending it once alive says no.
func (s *Server) streamWith(w http.ResponseWriter, r *http.Request, frame func([]byte) []byte, alive func() bool) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal_error", "streaming unsupported")
		return
	}
	c, ok := s.sse.Add()
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "too many concurrent SSE streams")
		return
	}
	defer s.sse.Remove(c)

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")

	st, sim := s.streamState()
	helloPayload := map[string]any{
		"server_time": time.Now().UTC().Format(time.RFC3339),
		"sim":         sim,
	}
	if s.webVersion != "" {
		helloPayload["web"] = s.webVersion
	}
	helloB, _ := json.Marshal(helloPayload)
	stateB, _ := json.Marshal(st)
	start := [][]byte{[]byte("retry: 2000\n"), frame(fmt.Appendf(nil, "event: hello\ndata: %s\n\n", helloB)), frame(fmt.Appendf(nil, "event: state\ndata: %s\n\n", stateB))}
	if _, err := w.Write(bytes.Join(start, nil)); err != nil {
		return
	}
	fl.Flush()

	ping := time.NewTicker(sseHeartbeatPeriod)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case msg := <-c:
			if !alive() {
				return
			}
			if _, err := w.Write(frame(msg)); err != nil {
				return
			}
		case now := <-ping.C:
			if !alive() {
				return
			}
			s.renewKiosk(r)
			hb, _ := json.Marshal(map[string]string{"ts": now.UTC().Format(time.RFC3339)})
			if _, err := w.Write(frame(fmt.Appendf(nil, "event: heartbeat\ndata: %s\n\n", hb))); err != nil {
				return
			}
		}
		fl.Flush()
	}
}

// streamState is what a live stream starts with: this home's state, or the
// building's.
func (s *Server) streamState() (any, bool) {
	if s.bld != nil {
		return s.buildingState(), false
	}
	st := s.BuildState()
	return st, st.Sim
}

// mjpeg serves the live camera as multipart/x-mixed-replace with a hard cap on
// concurrent streams.
func (s *Server) mjpeg(w http.ResponseWriter, r *http.Request) {
	if s.cam == nil {
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "camera disabled")
		return
	}
	if !s.acquireMJPEG() {
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "too many concurrent camera streams")
		return
	}
	defer s.mjpegActive.Add(-1)

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=frame")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	defer s.cam.Watch()()
	fl, _ := w.(http.Flusher)

	for {
		frame, next := s.cam.Latest()
		if frame != nil {
			if _, err := fmt.Fprintf(w, "--frame\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(frame)); err != nil {
				return
			}
			if _, err := w.Write(append(frame, '\r', '\n')); err != nil {
				return
			}
			if fl != nil {
				fl.Flush()
			}
		}
		select {
		case <-r.Context().Done():
			return
		case <-next:
		case <-time.After(2 * time.Second):
		}
	}
}

func (s *Server) acquireMJPEG() bool {
	for {
		cur := s.mjpegActive.Load()
		if cur >= s.maxMJPEG {
			return false
		}
		if s.mjpegActive.CompareAndSwap(cur, cur+1) {
			return true
		}
	}
}

// dashboardCSP restricts all executable scripts, stylesheets, fonts, and
// connections to same-origin ('self'). Two narrow exceptions are justified:
//   - img-src 'self' blob: allows authenticated fetch() Blob URL rendering of
//     /api/camera.mjpg, /api/camera.jpg, and /api/snapshots/{name} without URL tokens;
//   - style-src-attr 'unsafe-inline' allows dynamic runtime element positioning
//     (AI bounding boxes, progress meters, dock indicator) while style-src-elem 'self'
//     still blocks all <style> tag injection.
const dashboardCSP = "default-src 'self'; script-src 'self'; style-src 'self'; style-src-elem 'self'; style-src-attr 'unsafe-inline'; img-src 'self' blob:; font-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"

// secure enforces baseline security headers, strict Bearer authentication
// without any loopback bypass or query-string token support on all /api/*
// routes (except public GET /api/health), and CSRF guard on mutating requests.
// The one other way in is the kiosk session of the Pi's own screen
// (kiosk_session.go): a cookie traded for a one-time secret, accepted only
// from the Pi itself. POST /api/auth/kiosk-session carries that secret instead
// of a token.
// Static frontend files (GET/HEAD on non-/api/* paths) are served without
// Bearer auth so the browser can load the UI shell and authenticate via header.
// ownProof lists the POST routes that need no token: each carries its own proof.
var ownProof = map[string]bool{
	"/api/auth/kiosk-session": true,
	"/api/pair":               true,
	"/api/s/hello":            true,
	"/api/s":                  true,
	"/api/s/stream":           true,
}

func (s *Server) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")

		isAPI := strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api"
		if isAPI {
			h.Set("Cache-Control", "no-store")
			// Only GET /api/health is public. Every other /api/* route needs the
			// Bearer token, from anywhere, or the kiosk session cookie, from the
			// Pi itself: loopback alone opens nothing.
			if r.URL.Path != "/api/health" || r.Method != http.MethodGet {
				// The routes that carry their own proof instead: the screen's
				// kiosk secret, a phone's pairing code, and the encrypted channel.
				ok := r.Method == http.MethodPost && ownProof[r.URL.Path]
				switch {
				case !ok && s.secureOnly && !isLoopback(r):
					writeError(w, http.StatusForbidden, "encrypted_only", "this home answers phones only over the encrypted channel: update the app")
					return
				case ok:
				case r.Header.Get("Authorization") != "":
					// A token that is sent must be right: no falling back to the cookie.
					r, ok = s.bearerAuthorized(r)
				default:
					r, ok = s.kioskAuthorized(r)
				}
				if !ok {
					writeError(w, http.StatusUnauthorized, "unauthorized", "valid Authorization: Bearer token required")
					return
				}
			}
			if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("X-Smarthome") != "1" {
				writeError(w, http.StatusForbidden, "forbidden", "missing X-Smarthome header")
				return
			}
			next.ServeHTTP(w, r)
			return
		}

		// Non-API static frontend route: read-only GET/HEAD only, strict CSP.
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "only GET and HEAD are allowed on static routes")
			return
		}
		h.Set("Content-Security-Policy", dashboardCSP)
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			h.Set("Cache-Control", "no-cache")
		}
		next.ServeHTTP(w, r)
	})
}
