package weather

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Two days in Galați, hour by hour: the temperature is the hour's number.
func answer() string {
	var times, temps, codes, day, hum, wind []string
	for i := range 48 {
		times = append(times, fmt.Sprintf(`"2026-12-%02dT%02d:00"`, 11+i/24, i%24))
		temps = append(temps, fmt.Sprint(i))
		codes = append(codes, "3")
		hum = append(hum, "87")
		wind = append(wind, "12.5")
		day = append(day, map[bool]string{true: "1", false: "0"}[i%24 >= 8 && i%24 < 16])
	}
	temps[47] = "null"
	list := func(v []string) string { return "[" + strings.Join(v, ",") + "]" }
	return `{"utc_offset_seconds":7200,"hourly":{"time":` + list(times) + `,"temperature_2m":` + list(temps) +
		`,"weather_code":` + list(codes) + `,"is_day":` + list(day) + `,"relative_humidity_2m":` + list(hum) + `,"wind_speed_10m":` + list(wind) +
		`},"daily":{"time":["2026-12-11","2026-12-12"],"temperature_2m_max":[4.2,1],"temperature_2m_min":[-1,-5.5]}}`
}

func TestReport(t *testing.T) {
	asked := make(chan string, 4)
	up := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- r.URL.RawQuery
		if !up {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, answer())
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "weather.json")
	w := Open(Config{Place: "Galați", Latitude: 45.44, Longitude: 28.05, Path: path})
	w.url = srv.URL

	now := time.Date(2026, 12, 11, 12, 40, 0, 0, time.FixedZone("", 7200))
	if r := w.Report(now); r.Now != nil || r.Place != "Galați" {
		t.Fatalf("before the first answer: %+v", r)
	}
	if q := <-asked; !strings.Contains(q, "latitude=45.44&longitude=28.05") {
		t.Fatalf("asked %q", q)
	}
	var r Report
	for deadline := time.Now().Add(5 * time.Second); r.Now == nil; r = w.Report(now) {
		if time.Now().After(deadline) {
			t.Fatal("no forecast")
		}
		time.Sleep(5 * time.Millisecond)
	}
	check := func(r Report) {
		t.Helper()
		if r.Now == nil || r.Now.Temp != 12 || !r.Now.Day || r.Now.Humidity != 87 || r.Now.Wind != 12.5 {
			t.Fatalf("report %+v", r)
		}
		if r.Today == nil || *r.Today != (Day{Min: -1, Max: 4.2}) {
			t.Fatalf("today %+v", r.Today)
		}
	}
	check(r)
	if len(asked) != 0 {
		t.Fatal("asked again within the hour")
	}

	// A hub that starts without internet still has the forecast it kept, and
	// asks once, not at every look.
	up = false
	again := Open(Config{Place: "Galați", Path: path})
	again.url = srv.URL
	check(again.Report(now))
	later := now.Add(2 * time.Hour)
	if r := again.Report(later); r.Now == nil || r.Now.Temp != 14 {
		t.Fatalf("two hours later: %+v", r.Now)
	}
	<-asked
	again.Report(later.Add(time.Minute))
	if len(asked) != 0 {
		t.Fatal("asked again a minute after a failure")
	}
	// A forecast that has run out is not shown as the weather.
	if r := again.Report(now.AddDate(0, 0, 3)); r.Now != nil {
		t.Fatalf("after the forecast: %+v", r.Now)
	}
}

func TestParseRefusesNonsense(t *testing.T) {
	for _, raw := range []string{
		``, `<html>`, `{}`,
		`{"hourly":{"time":["2026-12-11T00:00"],"temperature_2m":[],"weather_code":[],"is_day":[],"relative_humidity_2m":[],"wind_speed_10m":[]}}`,
		`{"hourly":{"time":["soon"],"temperature_2m":[1],"weather_code":[1],"is_day":[1],"relative_humidity_2m":[1],"wind_speed_10m":[1]}}`,
		`{"hourly":{"time":["2026-12-11T00:00"],"temperature_2m":[900],"weather_code":[1],"is_day":[1],"relative_humidity_2m":[1],"wind_speed_10m":[1]}}`,
	} {
		if _, err := parse([]byte(raw)); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}
