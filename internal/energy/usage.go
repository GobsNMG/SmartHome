package energy

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"sync"
	"time"
)

// What the house uses has two parts. The appliances on the dashboard are
// metered for real: their draw is added up every few seconds and kept by the
// hour. The rest of the house (fridge, kitchen, TV) is a mock, and so is what
// the appliances used in the hours this hub was not watching.

// Watts by hour of the day.
var (
	restOfHouse = [24]float64{
		130, 115, 110, 110, 115, 150, 280, 390, 310, 220, 200, 230,
		310, 270, 220, 220, 250, 350, 500, 570, 540, 450, 320, 190,
	}
	usualAppliances = [24]float64{
		60, 50, 50, 50, 60, 120, 260, 280, 140, 70, 60, 60,
		70, 70, 70, 90, 180, 290, 340, 360, 340, 290, 180, 90,
	}
)

func fromTable(table *[24]float64, t time.Time, salt uint64) float64 {
	next := t.Add(time.Hour)
	f := float64(t.Minute()) / 60
	w := table[t.Hour()]*(1-f) + table[next.Hour()]*f
	year, month, day := t.Date()
	date := time.Date(year, month, day, 0, 0, 0, 0, time.UTC).Unix() / 86400
	return w * (0.8 + 0.4*noise(date, salt)) * (0.85 + 0.3*smooth(t, 25*time.Minute, salt+1))
}

func restWatts(t time.Time) float64  { return fromTable(&restOfHouse, t, 10) }
func usualWatts(t time.Time) float64 { return fromTable(&usualAppliances, t, 20) }

// metered is what the dashboard's appliances really used in one hour, and for
// how many seconds of it the hub was watching.
type metered struct {
	Wh      float64 `json:"wh"`
	Seconds float64 `json:"s"`
}

type meter struct {
	mu    sync.Mutex
	path  string // "" = memory only
	hours map[int64]metered
	dirty bool
}

func openMeter(path string) *meter {
	m := &meter{path: path, hours: map[int64]metered{}}
	if path == "" {
		return m
	}
	raw, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(raw, &m.hours)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("energy: starting a new meter: %v", err)
	}
	if m.hours == nil {
		m.hours = map[int64]metered{}
	}
	return m
}

func (m *meter) add(now time.Time, watts float64, d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.hours[hourOf(now)]
	h.Wh += watts * d.Hours()
	h.Seconds += d.Seconds()
	m.hours[hourOf(now)] = h
	m.dirty = true
}

func (m *meter) at(hour int64) metered {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hours[hour]
}

func (m *meter) save(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.path == "" || !m.dirty {
		return
	}
	for h := range m.hours {
		if h < hourOf(now)-keepHours {
			delete(m.hours, h)
		}
	}
	if err := writeJSON(m.path, m.hours); err != nil {
		log.Printf("energy: could not keep the meter: %v", err)
		return
	}
	m.dirty = false
}

// writeJSON replaces path in one step, so that a power cut leaves the old
// file or the new one.
func writeJSON(path string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
