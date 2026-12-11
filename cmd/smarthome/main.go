// Command smarthome is the central Raspberry Pi 4 SmartHome backend: it talks
// to the Arduino MEGA over USB Serial, enforces local safety/security rules,
// runs Pi camera motion + pure-Go YOLOX-nano person detection, monitors host
// health, and exposes the authenticated REST + SSE API.
package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"smarthome/internal/alarmled"
	"smarthome/internal/api"
	"smarthome/internal/camera"
	"smarthome/internal/config"
	"smarthome/internal/energy"
	"smarthome/internal/events"
	"smarthome/internal/hub"
	"smarthome/internal/monitor"
	"smarthome/internal/serial"
	"smarthome/internal/weather"
	"smarthome/web"
)

func main() {
	log.SetFlags(log.Ltime | log.Lmicroseconds)

	cfg, err := config.Load(os.Args[1:], os.Getenv)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	log.Printf("smarthome starting: %s", cfg.RedactedSummary())
	if cfg.Mode == config.ModeBuilding {
		runBuilding(cfg)
		return
	}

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

	appliances := hub.NewAppliances()
	power := energy.Open(energy.Config{
		DataDir:      cfg.DataDir,
		Appliances:   func() float64 { _, watts := appliances.Snapshot(); return watts },
		MarketPrices: cfg.EnergyPrices,
	})
	defer power.Close()
	var forecast *weather.Weather
	if cfg.Weather {
		forecast = weather.Open(weather.Config{
			Place: energy.Place, Latitude: energy.Latitude, Longitude: energy.Longitude,
			Path: filepath.Join(cfg.DataDir, "weather.json"),
		})
	}
	if !cfg.Sim {
		// The simulated homes ask for the prices only once somebody looks.
		power.WantPrices()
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
	}, verifier, users, evLog, appliances, cam, send, notify)
	presets, err := hub.OpenPresets(filepath.Join(cfg.DataDir, "presets.json"))
	if err != nil {
		log.Fatal(err)
	}
	home.SetPresets(presets, func(now time.Time) *float64 {
		if forecast == nil {
			return nil
		}
		if r := forecast.Report(now); r.Now != nil {
			return &r.Now.Temp
		}
		return nil
	})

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
		Energy:      power,
		Weather:     forecast,
		SerialPort:  cfg.SerialPort,
		SnapDir:     snapDir,
		BearerToken: cfg.APIToken,
		MaxMJPEG:    cfg.MaxMJPEG,
		WebFS:       webFS,
		WebVersion:  webVer,
		DataDir:     cfg.DataDir,
		// The Pi's own screen signs in with a one-time secret (kiosk.sh).
		KioskBootstrap: cfg.KioskBootstrap,
		KioskGroup:     cfg.KioskGroup,
		// Phones pair through a QR code on the screen, with these in it.
		HomeName: cfg.HomeName, EncryptedOnly: cfg.EncryptedOnly,
		Addrs: cfg.Addrs(),
	})
	if cfg.KioskBootstrap != "" {
		if err := srv.StartKiosk(); err != nil {
			log.Printf("kiosk sign-in off, the Pi's screen will ask for the token: %v", err)
		} else {
			log.Printf("kiosk sign-in: one-time secret in %s", cfg.KioskBootstrap)
		}
	}

	go link.Run(ctx)
	go power.Run(ctx)
	go srv.RunBuildingLink(ctx)
	if cfg.AlarmLED != 0 {
		pin, err := alarmled.OpenPin(cfg.AlarmLED)
		if err != nil {
			log.Printf("alarm lamp off: %v", err)
		} else {
			log.Printf("alarm lamp on GPIO%d", cfg.AlarmLED)
			lampOff := make(chan struct{})
			go func() {
				defer close(lampOff)
				alarmled.Run(ctx, pin.Set, srv.Emergency)
			}()
			defer func() { <-lampOff; _ = pin.Close() }()
		}
	}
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

	httpSrv := api.NewHTTPServer("", srv.Handler())
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(sctx)
	}()

	evLog.Add(events.LevelInfo, "system", "Smart home hub started (env="+cfg.Env+", signature mode="+verifier.Name()+")", nil)
	addrs := cfg.Addrs()
	served := make(chan error, len(addrs))
	for _, addr := range addrs {
		go func() {
			served <- serve(ctx, httpSrv, addr, "Bearer token or the Pi's kiosk session on /api/* except /api/health")
		}()
	}
	for range addrs {
		if err := <-served; err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}
}

// serve listens on addr until shutdown. An address the Pi does not have yet
// (the Wi-Fi still connecting at boot) is tried again every 2 s, without
// holding up the others: the Pi's screen on 127.0.0.1 works at once.
func serve(ctx context.Context, srv *http.Server, addr, what string) error {
	var lc net.ListenConfig
	waiting := false
	for {
		ln, err := lc.Listen(ctx, "tcp", addr)
		if err == nil {
			log.Printf("listening on http://%s (%s)", addr, what)
			return srv.Serve(ln)
		}
		if !errors.Is(err, syscall.EADDRNOTAVAIL) {
			return err
		}
		if !waiting {
			log.Printf("waiting for the network to have %s", addr)
			waiting = true
		}
		select {
		case <-ctx.Done():
			return http.ErrServerClosed
		case <-time.After(2 * time.Second):
		}
	}
}
