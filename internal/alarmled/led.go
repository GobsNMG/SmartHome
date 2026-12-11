// Package alarmled blinks the lamp wired to one of the Pi's own GPIO pins
// while there is an emergency. The Arduino has no part in it.
package alarmled

import (
	"context"
	"log"
	"time"
)

// Half a blink. The whole, 0.8 s, stays far from the 3 flashes a second that
// can harm people with photosensitive epilepsy.
const half = 400 * time.Millisecond

// Run blinks the lamp while alarm says so, until ctx ends, and leaves it off.
func Run(ctx context.Context, set func(on bool) error, alarm func() bool) {
	tick := time.NewTicker(half)
	defer tick.Stop()
	blink(ctx, tick.C, set, alarm)
}

func blink(ctx context.Context, tick <-chan time.Time, set func(on bool) error, alarm func() bool) {
	lit, failed := false, false
	put := func(on bool) {
		err := set(on)
		if err != nil && !failed {
			log.Printf("alarm lamp: %v", err)
		}
		lit, failed = on, err != nil
	}
	put(false)
	defer put(false)
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
			if on := alarm() && !lit; on != lit {
				put(on)
			}
		}
	}
}
