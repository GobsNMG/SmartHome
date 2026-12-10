package camera

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func flatImage(v uint8, box bool) image.Image {
	img := image.NewGray(image.Rect(0, 0, 320, 240))
	for y := 0; y < 240; y++ {
		for x := 0; x < 320; x++ {
			c := v
			if box && x >= 100 && x < 180 && y >= 60 && y < 160 { // a "person" entering
				c = 220
			}
			img.SetGray(x, y, color.Gray{c})
		}
	}
	return img
}

func TestMotionDetection(t *testing.T) {
	c := NewCamera(CameraConfig{Threshold: 0.03}, t.TempDir())
	for i := 0; i < 12; i++ { // warm-up on a static scene
		if s, ok := c.compare(lumaGrid(flatImage(60, false))); ok && s != 0 {
			t.Fatalf("static scene scored %v", s)
		}
	}
	s, ok := c.compare(lumaGrid(flatImage(60, true)))
	if !ok || s < 0.03 {
		t.Fatalf("object not detected: score %v", s)
	}
	t.Logf("motion score %.3f", s)
}

func TestSplitJPEG(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "two_frames.mjpg"))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	_ = splitJPEG(bytes.NewReader(data), func(f []byte) {
		if f[0] != 0xFF || f[1] != 0xD8 || f[len(f)-1] != 0xD9 {
			t.Fatal("bad frame boundaries")
		}
		n++
	})
	if n != 2 {
		t.Fatalf("got %d frames, want 2", n)
	}
}

// TestTouchViewerIsBoundedAndSpawnsNoGoroutines proves that repeated snapshot
// requests activate AI via a single atomic lease, clamp TTL to MaxViewerLease,
// expire cleanly, and do not leak goroutines or repeatedly re-run detection.
func TestTouchViewerIsBoundedAndSpawnsNoGoroutines(t *testing.T) {
	c := NewCamera(CameraConfig{}, t.TempDir())
	if c.Viewers() != 0 {
		t.Fatalf("initial viewers=%d, want 0", c.Viewers())
	}

	beforeG := runtime.NumGoroutine()
	var wg sync.WaitGroup
	var activations atomic.Int32
	for range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if c.TouchViewer(120 * time.Millisecond) {
				activations.Add(1)
			}
		}()
	}
	wg.Wait()
	afterG := runtime.NumGoroutine()

	if c.Viewers() != 1 {
		t.Fatalf("expected Viewers()==1 under concurrent TouchViewer, got %d", c.Viewers())
	}
	if c.ActiveStreams() != 0 {
		t.Fatalf("TouchViewer must not inflate ActiveStreams, got %d", c.ActiveStreams())
	}
	if activations.Load() != 1 {
		t.Fatalf("expected exactly 1 activation edge, got %d", activations.Load())
	}
	if afterG > beforeG+2 {
		t.Fatalf("TouchViewer leaked goroutines: before=%d after=%d", beforeG, afterG)
	}

	time.Sleep(160 * time.Millisecond)
	if c.Viewers() != 0 {
		t.Fatalf("TouchViewer lease did not expire, viewers=%d", c.Viewers())
	}

	// Oversized TTL must be clamped to MaxViewerLease.
	c.TouchViewer(time.Hour)
	until := time.Unix(0, c.viewerLeaseUntil.Load())
	if rem := time.Until(until); rem > MaxViewerLease+100*time.Millisecond {
		t.Fatalf("TTL not clamped: remaining=%v max=%v", rem, MaxViewerLease)
	}
}

func TestTouchViewerActivatesPersonWatchOncePerFrame(t *testing.T) {
	c := NewCamera(CameraConfig{}, t.TempDir())
	c.publish(grayJPEG(t, 64, 48), 10)
	var runs atomic.Int32
	p := NewPersonWatch(c, 20*time.Millisecond, func() (Detector, error) {
		return countingDetector{runs: &runs}, nil
	})
	p.SetWanted(func() bool { return c.Viewers() > 0 })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go p.Run(ctx)

	time.Sleep(80 * time.Millisecond)
	if runs.Load() != 0 {
		t.Fatalf("detector ran without viewer: %d", runs.Load())
	}

	// Simulate rapid snapshot polling on the same camera frame.
	for range 10 {
		if c.TouchViewer(250 * time.Millisecond) {
			p.Poke()
		}
	}
	time.Sleep(120 * time.Millisecond)
	if runs.Load() != 1 {
		t.Fatalf("expected exactly 1 detection for 1 frame despite 10 snapshot calls, got %d", runs.Load())
	}
}

type countingDetector struct{ runs *atomic.Int32 }

func (d countingDetector) Detect(image.Image) ([]PersonBox, error) {
	d.runs.Add(1)
	return []PersonBox{{X: 0.1, Y: 0.1, W: 0.2, H: 0.5, Score: 0.9}}, nil
}
func (d countingDetector) Name() string { return "counting" }
