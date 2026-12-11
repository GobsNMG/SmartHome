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
	"smarthome/internal/config"
	"smarthome/internal/events"
	"smarthome/web"
)

// runBuilding runs a building's alarm hub (SMARTHOME_MODE=building): no
// Arduino, camera or token. Apartments link to it over the encrypted channel
// on the listen addresses; its screen opens on ScreenAddr or loopback, with
// the building's PIN (internal/api/building.go).
func runBuilding(cfg config.Config) {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		log.Fatal(err)
	}
	evLog, err := events.OpenEventLog(filepath.Join(cfg.DataDir, "events.jsonl"))
	if err != nil {
		log.Fatal(err)
	}
	defer evLog.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	sseHub := api.NewSSEHub(cfg.MaxSSEClients)
	evLog.Subscribe(func(e events.Event) { sseHub.Broadcast("event", e) })

	webFS, err := web.FS()
	if err != nil {
		log.Fatalf("web assets: %v", err)
	}
	srv := api.NewBuildingServer(api.BuildingServerConfig{
		Events:     evLog,
		SSE:        sseHub,
		WebFS:      webFS,
		WebVersion: web.HashFS(webFS),
		DataDir:    cfg.DataDir,
		Name:       cfg.HomeName,
		PIN:        cfg.PIN,
		PublicURL:  cfg.BuildingURL,
		Addrs:      cfg.Addrs(),
	})
	go srv.RunBuilding(ctx)

	handler := srv.Handler()
	network := api.NewHTTPServer("", handler)
	screen := api.NewHTTPServer("", api.ScreenListener(handler))
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = network.Shutdown(sctx)
		_ = screen.Shutdown(sctx)
	}()

	evLog.Add(events.LevelInfo, "system", "Building alarm hub started: "+cfg.HomeName, nil)
	served := make(chan error, len(cfg.Addrs())+1)
	for _, addr := range cfg.Addrs() {
		go func() {
			served <- serve(ctx, network, addr, "apartments, over the encrypted channel only; the screen from this computer")
		}()
	}
	n := len(cfg.Addrs())
	if cfg.ScreenAddr != "" {
		n++
		go func() { served <- serve(ctx, screen, cfg.ScreenAddr, "the building's screen, with its PIN") }()
	}
	for range n {
		if err := <-served; err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}
}
