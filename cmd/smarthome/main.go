// Command smarthome is the central Raspberry Pi 4 SmartHome backend: it talks
// to the Arduino MEGA over USB Serial, enforces local safety/security rules,
// runs Pi camera motion + pure-Go YOLOX-nano person detection, monitors host
// health, and exposes the authenticated REST + SSE API.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"smarthome/internal/api"
	"smarthome/internal/camera"
	"smarthome/internal/config"
	"smarthome/internal/events"
	"smarthome/internal/hub"
	"smarthome/internal/monitor"
	"smarthome/internal/serial"
	"smarthome/web"
)

func main() {
	log.SetFlags(log.Ltime | log.Lmicroseconds)

	cfg, err := config.Load(os.Args[1:], os.Getenv)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	log.Printf("smarthome starting: %s", cfg.RedactedSummary())

	verifier, err := serial.NewVerifier(cfg.SigMode, cfg.SigKey)
	if err != nil {
		log.Fatalf("signature: %v", err)
	}

	snapDir := filepath.Join(cfg.DataDir, "snapshots")
	if err := os.MkdirAll(snapDir, 0o700); err != nil {
		log.Fatal(err)
	}
	evLog, err := events.OpenEventLog(filepath.Join(cfg.DataDir, "events.jsonl"))
	if err != nil {
		log.Fatal(err)
	}
	defer evLog.Close()

	users, err := hub.OpenUserStore(filepath.Join(cfg.DataDir, "users.json"))
	if err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	sseHub := api.NewSSEHub(cfg.MaxSSEClients)
	evLog.Subscribe(func(e events.Event) { sseHub.Broadcast("event", e) })

	var cam *camera.Camera
	if cfg.CameraEnabled {
		cam = camera.NewCamera(camera.CameraConfig{
			Width:     cfg.CamWidth,
			Height:    cfg.CamHeight,
			FPS:       cfg.CamFPS,
			Threshold: cfg.MotionThreshold,
		}, snapDir)
	}

	dirty := make(chan struct{}, 1)
	notify := func() {
		select {
		case dirty <- struct{}{}:
		default:
		}
	}

	var pinHash [32]byte
	pinConfigured := cfg.PIN != ""
	if pinConfigured {
		pinHash = hub.HashPIN(cfg.PIN)
	}

	var link *serial.Link
	send := func(c serial.Command) error { return link.Send(c) }
	home := hub.NewHome(hub.HomeConfig{
		UnlockMs:       cfg.UnlockMs,
		ExitDelay:      cfg.ExitDelay,
		GasAlarmBelow:  cfg.GasAlarmBelow,
		RFIDAuthority:  cfg.RFIDAuthority,
		PINHash:        pinHash,
		PINConfigured:  pinConfigured,
		TempAlarmAbove: cfg.TempAlarmAbove,
		Sim:            cfg.Sim,
	}, verifier, users, evLog, hub.NewAppliances(), cam, send, notify)

	var simA *serial.SimArduino
	var dial serial.Dialer
	if cfg.Sim {
		simA = serial.NewSimArduino(verifier)
		dial = simA.Dial(ctx)
		log.Printf("running with the SIMULATED Arduino (-sim)")
	} else {
		dial = serial.SerialDialer(cfg.SerialPort, cfg.Baud)
	}
	link = serial.NewLink(dial, verifier, home.LastSeq, home.HandleLine, home.OnConnect)

	if cam != nil {
		cam.SetMotionHandler(home.OnCameraMotion)
		go cam.Run(ctx)
		if cfg.PersonModel != "" {
			ai := camera.NewPersonWatch(cam, time.Second, func() (camera.Detector, error) {
				return camera.NewPersonDetector(cfg.PersonModel, cfg.AIThreads, cfg.PersonThreshold, cfg.CamWidth, cfg.CamHeight)
			})
			ai.SetWanted(func() bool { return home.WatchForPeople() || cam.Viewers() > 0 })
			ai.SetHandler(home.OnPersons)
			home.SetPersonWatch(ai)
			go ai.Run(ctx)
		}
	}

	webFS, err := web.FS()
	if err != nil {
		log.Fatalf("web assets: %v", err)
	}
	webVer := web.HashFS(webFS)

	mon := monitor.NewCollector(cfg.Env, cfg.Sim, cfg.DataDir)
	srv := api.NewServer(api.ServerConfig{
		Home:        home,
		Events:      evLog,
		SSE:         sseHub,
		Cam:         cam,
		Sim:         simA,
		Monitor:     mon,
		SerialPort:  cfg.SerialPort,
		SnapDir:     snapDir,
		BearerToken: cfg.APIToken,
		MaxMJPEG:    cfg.MaxMJPEG,
		WebFS:       webFS,
		WebVersion:  webVer,
	})

	go link.Run(ctx)
	go func() {
		tick := time.NewTicker(200 * time.Millisecond)
		push := time.NewTicker(160 * time.Millisecond)
		defer tick.Stop()
		defer push.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tick.C:
				home.Tick(now)
			case <-push.C:
				select {
				case <-dirty:
					sseHub.Broadcast("state", srv.BuildState())
				default:
				}
			}
		}
	}()

	httpSrv := api.NewHTTPServer(cfg.Addr, srv.Handler())
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(sctx)
	}()

	evLog.Add(events.LevelInfo, "system", "Smart home hub started (env="+cfg.Env+", signature mode="+verifier.Name()+")", nil)
	log.Printf("listening on http://%s (Bearer auth required on /api/* except /api/health)", cfg.Addr)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
