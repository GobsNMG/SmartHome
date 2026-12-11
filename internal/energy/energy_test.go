package energy

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var bucharest = func() *time.Location {
	l, err := time.LoadLocation("Europe/Bucharest")
	if err != nil {
		panic(err)
	}
	return l
}()

var noon = time.Date(2026, 12, 11, 12, 40, 0, 0, bucharest)

func testEnergy(t *testing.T, dir string, watts float64) *Energy {
	t.Helper()
	return Open(Config{DataDir: dir, Appliances: func() float64 { return watts }, Location: bucharest})
}

func near(a, b, within float64) bool { return math.Abs(a-b) <= within }

func TestSolarFollowsTheSun(t *testing.T) {
	at := func(month time.Month, day, hour int) float64 {
		return solarWatts(time.Date(2026, month, day, hour, 0, 0, 0, bucharest))
	}
	for _, hour := range []int{0, 5, 18, 23} {
		if w := at(12, 11, hour); w != 0 {
			t.Errorf("December %d:00: %.0f W in the dark", hour, w)
		}
	}
	var winter, summer float64
	for day := 1; day <= 28; day++ {
		if w := at(12, day, 12); w <= 0 || w > PanelsKWp*1000 {
			t.Errorf("December %d, noon: %.0f W from %.0f kWp", day, w, PanelsKWp)
		}
		for hour := range 24 {
			winter += at(12, day, hour)
			summer += at(6, day, hour)
		}
	}
	// PVGIS gives about 2 and 5 kWh a day for 1 kWp in Galați.
	winter, summer = winter/28/1000/PanelsKWp, summer/28/1000/PanelsKWp
	if winter < 1 || winter > 3 || summer < 2.5 || summer > 6 || summer <= winter {
		t.Errorf("kWh a day per kWp: %.1f in December, %.1f in June", winter, summer)
	}
}

func TestReportToday(t *testing.T) {
	r, err := testEnergy(t, "", 100).Report(Today, noon)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Points) != 24 {
		t.Fatalf("%d points, want 24 hours", len(r.Points))
	}
	var produced, used, worth float64
	for i, p := range r.Points {
		if p.Time.Hour() != i || p.Price <= 0 {
			t.Errorf("point %d: %+v", i, p)
		}
		if past := i <= 12; past != (p.Used != nil) || past != (p.Produced != nil) || p.Partial != (i == 12) {
			t.Errorf("%d:00 at 12:40: %+v", i, p)
		}
		if p.Used != nil {
			produced += p.Produced.KWh
			used += p.Used.KWh
			worth += (p.Produced.KWh - p.Used.KWh) * p.Price
		}
	}
	got := r.Total
	if !near(got.Produced.KWh, produced, 1e-9) || !near(got.Used.KWh, used, 1e-9) ||
		!near(got.Balance.KWh, produced-used, 1e-9) || !near(got.Balance.RON, worth, 1e-9) {
		t.Errorf("total %+v, points add up to %.3f produced, %.3f used, %.3f RON", got, produced, used, worth)
	}
	if r.Previous.Used.KWh <= 0 || r.Now.HouseW <= 100 || r.PriceSource != "simulated" || !r.Simulated {
		t.Errorf("report %+v", r)
	}
}

func TestReportDays(t *testing.T) {
	e := testEnergy(t, "", 0)
	for period, days := range map[string]int{Week: 7, Month: 30} {
		r, err := e.Report(period, noon)
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Points) != days || !r.Points[days-1].Time.Equal(time.Date(2026, 12, 10, 0, 0, 0, 0, bucharest)) {
			t.Errorf("%s: %d points, the last %v", period, len(r.Points), r.Points[len(r.Points)-1].Time)
		}
		if perDay := r.Total.Used.KWh / float64(days); perDay < 6 || perDay > 16 {
			t.Errorf("%s: %.1f kWh used a day", period, perDay)
		}
		again, _ := e.Report(period, noon)
		if again.Total != r.Total {
			t.Errorf("%s: the past changed: %+v, then %+v", period, r.Total, again.Total)
		}
	}
	if _, err := e.Report("year", noon); err == nil {
		t.Error("an unknown range was accepted")
	}
}

// The day the clocks go back has 25 hours.
func TestHoursWhenTheClocksChange(t *testing.T) {
	for day, want := range map[time.Time]int{
		time.Date(2026, 10, 25, 0, 0, 0, 0, bucharest): 25,
		time.Date(2026, 3, 29, 0, 0, 0, 0, bucharest):  23,
		time.Date(2026, 12, 11, 0, 0, 0, 0, bucharest): 24,
	} {
		if n := len(hoursOf(day)); n != want {
			t.Errorf("%s: %d hours, want %d", day.Format(time.DateOnly), n, want)
		}
	}
}

// What the dashboard's appliances really used replaces the made-up part of
// the hours the hub was watching, and survives a restart.
func TestMeteredAppliances(t *testing.T) {
	dir := t.TempDir()
	e := testEnergy(t, dir, 0)
	eleven := time.Date(2026, 12, 11, 11, 0, 0, 0, bucharest)
	used := func(e *Energy) float64 {
		r, err := e.Report(Today, noon)
		if err != nil {
			t.Fatal(err)
		}
		return r.Points[11].Used.KWh
	}
	before := used(e)
	var rest float64
	for m := range 60 {
		rest += restWatts(eleven.Add(time.Duration(m)*time.Minute)) / 60 / 1000
		e.meter.add(eleven.Add(time.Duration(m)*time.Minute), 1800, time.Minute)
	}
	if got := used(e); !near(got, rest+1.8, 0.01) || got <= before {
		t.Errorf("an hour of heating: %.3f kWh, want %.3f (%.3f before)", got, rest+1.8, before)
	}
	e.meter.save(noon)
	if got := used(testEnergy(t, dir, 0)); !near(got, rest+1.8, 0.01) {
		t.Errorf("after a restart: %.3f kWh, want %.3f", got, rest+1.8)
	}
	if info, err := os.Stat(filepath.Join(dir, "energy.json")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("energy.json: %v, %v", info, err)
	}
	// Two months on, the old hours are gone from the file.
	e.meter.add(noon.AddDate(0, 3, 0), 10, time.Minute)
	e.meter.save(noon.AddDate(0, 3, 0))
	if n := len(openMeter(filepath.Join(dir, "energy.json")).hours); n != 1 {
		t.Errorf("%d hours kept, want 1", n)
	}
}

type fakeMarket struct {
	*httptest.Server
	rateDown bool
	asked    string
}

// newFakeMarket sells at 200 EUR/MWh, and 300 in the last quarter of each hour.
func newFakeMarket(t *testing.T) *fakeMarket {
	f := &fakeMarket{}
	mux := http.NewServeMux()
	mux.HandleFunc("/price", func(w http.ResponseWriter, r *http.Request) {
		f.asked = r.URL.RawQuery
		start := midnight(noon).AddDate(0, 0, -keepDays).Unix()
		var seconds []int64
		var price []any
		for s := start; s < midnight(noon).AddDate(0, 0, 1).Unix(); s += 900 {
			seconds = append(seconds, s)
			price = append(price, map[bool]float64{true: 300, false: 200}[s%3600 == 2700])
		}
		seconds, price = append(seconds, seconds[len(seconds)-1]+900), append(price, nil)
		_ = json.NewEncoder(w).Encode(map[string]any{"unix_seconds": seconds, "price": price, "unit": "EUR / MWh"})
	})
	mux.HandleFunc("/rate", func(w http.ResponseWriter, r *http.Request) {
		if f.rateDown {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, `<?xml version="1.0"?><DataSet xmlns="https://www.bnr.ro/xsd"><Header><PublishingDate>2026-12-10</PublishingDate></Header>
			<Body><Cube date="2026-12-10"><Rate currency="AED">1.3</Rate><Rate currency="EUR">5.0000</Rate></Cube></Body></DataSet>`)
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func TestMarketPrices(t *testing.T) {
	dir := t.TempDir()
	f := newFakeMarket(t)
	e := testEnergy(t, dir, 0)
	e.prices.marketURL, e.prices.rateURL = f.URL+"/price", f.URL+"/rate"

	if !e.prices.due(noon) {
		t.Error("a hub without prices does not ask for them")
	}
	if err := e.prices.refresh(context.Background(), noon); err != nil {
		t.Fatal(err)
	}
	if want := "bzn=RO&end=2026-12-12&start=2026-10-11"; f.asked != want {
		t.Errorf("asked %q, want %q: the country and the days, nothing more", f.asked, want)
	}
	const want = 225 * 5.0 / 1000 // the hour's average, at 5 RON for 1 EUR
	for _, period := range []string{Today, Week, Month} {
		r, err := e.Report(period, noon)
		if err != nil {
			t.Fatal(err)
		}
		if !near(r.Now.Price, want, 1e-9) || !near(r.Total.Price, want, 1e-9) || r.PriceSource != "market" || r.RateDate != "2026-12-10" {
			t.Errorf("%s: price %.4f, average %.4f, %s, rate of %q", period, r.Now.Price, r.Total.Price, r.PriceSource, r.RateDate)
		}
		if !near(r.Total.Used.RON, r.Total.Used.KWh*want, 1e-6) {
			t.Errorf("%s: %.2f kWh cost %.2f RON at %.3f", period, r.Total.Used.KWh, r.Total.Used.RON, want)
		}
	}

	// Today is known: ask again only after 14:00, for tomorrow.
	for at, want := range map[time.Time]bool{
		noon.Add(time.Hour):                 false,
		noon.Add(2 * time.Hour):             true,
		noon.Add(2*time.Hour + time.Minute): true,
	} {
		if got := e.prices.due(at); got != want {
			t.Errorf("due at %s: %v, want %v", at.Format(time.TimeOnly), got, want)
		}
	}

	// The exchange rate fails: the last one stays in use.
	f.rateDown = true
	if err := e.prices.refresh(context.Background(), noon); err != nil {
		t.Errorf("the rate is down: %v", err)
	}
	// No internet after a restart: the kept prices answer.
	f.Close()
	again := testEnergy(t, dir, 0)
	if ron, market := again.prices.at(hourOf(noon)); !market || !near(ron, want, 1e-9) {
		t.Errorf("after a restart: %.4f, market %v", ron, market)
	}
	// The next day nothing is known yet: the usual price stands in.
	r, _ := again.Report(Today, noon.AddDate(0, 0, 1))
	if r.PriceSource != "simulated" || r.Now.Price != usualPrice[12] {
		t.Errorf("the next day: %s, %.2f", r.PriceSource, r.Now.Price)
	}
}

func TestMarketPricesRefused(t *testing.T) {
	for name, raw := range map[string]string{
		"not JSON":     `<html>`,
		"other unit":   `{"unix_seconds":[0],"price":[1],"unit":"EUR / kWh"}`,
		"lengths":      `{"unix_seconds":[0,900],"price":[1],"unit":"EUR / MWh"}`,
		"only missing": `{"unix_seconds":[0],"price":[null],"unit":"EUR / MWh"}`,
		"absurd":       `{"unix_seconds":[0],"price":[1e9],"unit":"EUR / MWh"}`,
	} {
		if got, err := parseMarket([]byte(raw)); err == nil {
			t.Errorf("%s: accepted as %v", name, got)
		}
	}
	for name, raw := range map[string]string{
		"not XML": `{}`,
		"no EUR":  `<DataSet><Body><Cube date="x"><Rate currency="USD">4</Rate></Cube></Body></DataSet>`,
		"absurd":  `<DataSet><Body><Cube date="x"><Rate currency="EUR">0.001</Rate></Cube></Body></DataSet>`,
		"words":   `<DataSet><Body><Cube date="x"><Rate currency="EUR">NaN</Rate></Cube></Body></DataSet>`,
	} {
		if v, _, err := parseRate([]byte(raw)); err == nil {
			t.Errorf("%s: accepted as %v", name, v)
		}
	}
}

func BenchmarkReportMonth(b *testing.B) {
	e := Open(Config{Appliances: func() float64 { return 0 }, Location: bucharest})
	for b.Loop() {
		if _, err := e.Report(Month, noon); err != nil {
			b.Fatal(err)
		}
	}
}
