package alarmled

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

func TestBlinksOnlyDuringAnAlarm(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	tick, ticked := make(chan time.Time), make(chan struct{})
	var alarm atomic.Bool
	var lamp []bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		blink(ctx, tick, func(on bool) error { lamp = append(lamp, on); return nil }, func() bool {
			defer func() { ticked <- struct{}{} }()
			return alarm.Load()
		})
	}()
	ticks := func(on bool, n int) {
		alarm.Store(on)
		for range n {
			tick <- time.Time{}
			<-ticked
		}
	}
	ticks(false, 3) // calm: dark
	ticks(true, 5)  // on, off, on, off, on
	ticks(false, 3) // over: off at once, and dark
	ticks(true, 1)
	cancel() // stopped while lit: off
	<-done
	if want := []bool{false, true, false, true, false, true, false, true, false}; !slices.Equal(lamp, want) {
		t.Fatalf("lamp %v, want %v", lamp, want)
	}
}

// The sizes the kernel expects are part of the ioctl numbers.
func TestKernelStructSizes(t *testing.T) {
	if n := unsafe.Sizeof(lineRequest{}); n != getLineIoctl>>16&0x3FFF {
		t.Errorf("line request: %d bytes", n)
	}
	if n := unsafe.Sizeof(lineValues{}); n != lineSetValuesIoctl>>16&0x3FFF {
		t.Errorf("line values: %d bytes", n)
	}
}
