package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"
)

// At boot the Wi-Fi may not have its address yet: the hub waits for it
// instead of failing, and stops waiting when it shuts down.
func TestServeWaitsForAnAddressThePiDoesNotHaveYet(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, &http.Server{}, "192.0.2.1:0", "test") }() // TEST-NET-1: never on this machine
	select {
	case err := <-done:
		t.Fatalf("gave up at once: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			t.Fatalf("after shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting after shutdown")
	}
}

// A port another program holds is a real error, reported at once.
func TestServeFailsOnAPortInUse(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := serve(context.Background(), &http.Server{}, ln.Addr().String(), "test"); err == nil || errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("port in use: %v", err)
	}
}
