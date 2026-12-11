// Package weather keeps the forecast the dashboard's top bar shows. It comes
// from Open-Meteo (no account, no key; CC BY 4.0). The hub sends the
// coordinates of the city, the same for every house in it, and nothing else.
package weather

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync"
	"time"
)

const (
	forecastURL = "https://api.open-meteo.com/v1/forecast"
	// The forecast covers a week, so a hub without internet still has one.
	forecastDays = 7
	refreshEvery = time.Hour
	retryAfter   = 5 * time.Minute

	localTime = "2006-01-02T15:04"
)

// Hour is the weather of one hour. Code is the WMO weather code.
type Hour struct {
	Time     time.Time `json:"t"`
	Temp     float64   `json:"temp"` // °C
	Code     int       `json:"code"`
	Day      bool      `json:"day"`      // the sun is up
	Humidity float64   `json:"humidity"` // %
	Wind     float64   `json:"wind"`     // km/h
}

// Day is the lowest and the highest temperature of a day.
type Day struct {
	Min float64 `json:"min"`
	Max float64 `json:"max"`
}

// Report has no Now while there is no forecast for this hour.
type Report struct {
	Place   string     `json:"place"`
	Now     *Hour      `json:"now,omitempty"`
	Today   *Day       `json:"today,omitempty"`
	Fetched *time.Time `json:"fetched,omitempty"`
}

type Config struct {
	Place     string
	Latitude  float64
	Longitude float64
	Path      string // where the forecast is kept; "" = memory only
}

// forecast is also what the file holds.
type forecast struct {
	Fetched time.Time      `json:"fetched"`
	Offset  int            `json:"utc_offset_s"` // the place's clock
	Hours   map[int64]Hour `json:"hours"`        // by hour since 1970
	Days    map[string]Day `json:"days"`         // by date
}

type Weather struct {
	cfg    Config
	url    string
	client *http.Client

	mu    sync.Mutex
	data  forecast
	tried time.Time
}

func Open(cfg Config) *Weather {
	w := &Weather{cfg: cfg, url: forecastURL, client: &http.Client{Timeout: 20 * time.Second}}
	if cfg.Path != "" {
		raw, err := os.ReadFile(cfg.Path)
		if err == nil {
			err = json.Unmarshal(raw, &w.data)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("weather: the kept forecast is unreadable, asking again: %v", err)
			w.data = forecast{}
		}
	}
	return w
}

// Report answers at once with the forecast the hub has and, when it is old,
// asks for a new one in the background. A hub nobody looks at asks nothing.
func (w *Weather) Report(now time.Time) Report {
	w.mu.Lock()
	defer w.mu.Unlock()
	if now.Sub(w.data.Fetched) >= refreshEvery && now.Sub(w.tried) >= retryAfter {
		w.tried = now
		go func() {
			if err := w.refresh(context.Background(), now); err != nil {
				log.Printf("weather: %v", err)
			}
		}()
	}

	r := Report{Place: w.cfg.Place}
	current, ok := w.data.Hours[now.Unix()/3600]
	if !ok {
		return r
	}
	fetched := w.data.Fetched
	r.Now, r.Fetched = &current, &fetched
	if d, ok := w.data.Days[now.In(time.FixedZone("", w.data.Offset)).Format(time.DateOnly)]; ok {
		r.Today = &d
	}
	return r
}

func (w *Weather) refresh(ctx context.Context, now time.Time) error {
	coordinate := func(v float64) string { return strconv.FormatFloat(v, 'f', 2, 64) }
	q := url.Values{
		"latitude":      {coordinate(w.cfg.Latitude)},
		"longitude":     {coordinate(w.cfg.Longitude)},
		"hourly":        {"temperature_2m,weather_code,is_day,relative_humidity_2m,wind_speed_10m"},
		"daily":         {"temperature_2m_max,temperature_2m_min"},
		"timezone":      {"auto"},
		"forecast_days": {strconv.Itoa(forecastDays)},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.url+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "smarthome-hub")
	res, err := w.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", req.URL.Host, res.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return err
	}
	data, err := parse(raw)
	if err != nil {
		return err
	}
	data.Fetched = now

	w.mu.Lock()
	defer w.mu.Unlock()
	w.data = data
	if w.cfg.Path != "" {
		if err := keep(w.cfg.Path, data); err != nil {
			log.Printf("weather: could not keep the forecast: %v", err)
		}
	}
	return nil
}

func parse(raw []byte) (forecast, error) {
	var in struct {
		Offset int `json:"utc_offset_seconds"`
		Hourly struct {
			Time []string   `json:"time"`
			Temp []*float64 `json:"temperature_2m"`
			Code []*int     `json:"weather_code"`
			Day  []*int     `json:"is_day"`
			Hum  []*float64 `json:"relative_humidity_2m"`
			Wind []*float64 `json:"wind_speed_10m"`
		} `json:"hourly"`
		Daily struct {
			Time []string   `json:"time"`
			Max  []*float64 `json:"temperature_2m_max"`
			Min  []*float64 `json:"temperature_2m_min"`
		} `json:"daily"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return forecast{}, fmt.Errorf("forecast: %w", err)
	}
	h, d := in.Hourly, in.Daily
	if n := len(h.Time); len(h.Temp) != n || len(h.Code) != n || len(h.Day) != n || len(h.Hum) != n || len(h.Wind) != n {
		return forecast{}, errors.New("forecast: the hours do not match")
	}
	if n := len(d.Time); len(d.Max) != n || len(d.Min) != n {
		return forecast{}, errors.New("forecast: the days do not match")
	}
	out := forecast{Offset: in.Offset, Hours: map[int64]Hour{}, Days: map[string]Day{}}
	zone := time.FixedZone("", in.Offset)
	for i, at := range h.Time {
		t, err := time.ParseInLocation(localTime, at, zone)
		if err != nil {
			return forecast{}, fmt.Errorf("forecast: %w", err)
		}
		// The last hours of a forecast may come empty.
		if h.Temp[i] == nil || h.Code[i] == nil || h.Day[i] == nil || h.Hum[i] == nil || h.Wind[i] == nil || math.Abs(*h.Temp[i]) > 70 {
			continue
		}
		out.Hours[t.Unix()/3600] = Hour{Time: t, Temp: *h.Temp[i], Code: *h.Code[i], Day: *h.Day[i] == 1, Humidity: *h.Hum[i], Wind: *h.Wind[i]}
	}
	for i, date := range d.Time {
		if d.Max[i] != nil && d.Min[i] != nil {
			out.Days[date] = Day{Min: *d.Min[i], Max: *d.Max[i]}
		}
	}
	if len(out.Hours) == 0 {
		return forecast{}, errors.New("forecast: no hours in the answer")
	}
	return out, nil
}

func keep(path string, data forecast) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
