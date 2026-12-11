// Package energy works out the house's electricity: what its solar panels
// give, what it uses, and what both are worth at the hour's price.
//
// The panels are a mock (solar.go), and so is the part of the house that is
// not on the dashboard (usage.go). The dashboard's appliances are metered,
// and the prices are those of Romania's day-ahead market (prices.go).
package energy

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"time"
)

const (
	// Two periods of 30 days, the second for comparison, and today.
	keepDays  = 61
	keepHours = (keepDays + 1) * 24

	sampleEvery = 5 * time.Second
	saveEvery   = 5 * time.Minute
)

// The ranges a report covers. Week and Month are full days, up to yesterday:
// half of today next to full days would look like a fall.
const (
	Today = "today"
	Week  = "7d"
	Month = "30d"
)

// Amount is an amount of electricity, in kWh, and its worth in RON.
type Amount struct {
	KWh float64 `json:"kwh"`
	RON float64 `json:"ron"`
}

// Point is one hour (Today) or one day of a report.
type Point struct {
	Time time.Time `json:"t"`
	// Produced and Used are missing for the hours still to come.
	Produced *Amount `json:"produced,omitempty"`
	Used     *Amount `json:"used,omitempty"`
	Price    float64 `json:"price"` // RON/kWh, the average of the point's hours
	// Partial: the hour is not over yet.
	Partial bool `json:"partial,omitempty"`
}

type Totals struct {
	Produced Amount  `json:"produced"`
	Used     Amount  `json:"used"`
	Balance  Amount  `json:"balance"` // Produced less Used; negative = from the grid
	Price    float64 `json:"price"`   // RON/kWh, the average of the period
}

// Now is the house at this moment.
type Now struct {
	SolarW float64 `json:"solar_w"`
	HouseW float64 `json:"house_w"`
	Price  float64 `json:"price"` // RON/kWh, this hour
}

type Report struct {
	Range    string    `json:"range"`
	At       time.Time `json:"at"`
	Now      Now       `json:"now"`
	Points   []Point   `json:"points"`
	Total    Totals    `json:"total"`
	Previous Totals    `json:"previous"` // yesterday up to this time, or the days before

	// PriceSource is "market", "simulated", or "mixed" when the market price
	// is missing for some of the hours.
	PriceSource string  `json:"price_source"`
	RateDate    string  `json:"rate_date,omitempty"` // of the EUR to RON rate
	PanelsKWp   float64 `json:"panels_kwp"`
	// Simulated: no meter and no inverter is wired to the hub.
	Simulated bool `json:"simulated"`
}

type Config struct {
	DataDir string // "" = memory only
	// Appliances is the draw of the dashboard's appliances now, in watts.
	Appliances func() float64
	// MarketPrices allows the two downloads of prices.go; without it every
	// price is simulated.
	MarketPrices bool
	Location     *time.Location // nil = the system's
}

type Energy struct {
	appliances func() float64
	market     bool
	loc        *time.Location
	meter      *meter
	prices     *prices
	wake       chan struct{}
}

func Open(cfg Config) *Energy {
	file := func(name string) string {
		if cfg.DataDir == "" {
			return ""
		}
		return filepath.Join(cfg.DataDir, name)
	}
	loc := cfg.Location
	if loc == nil {
		loc = time.Local
	}
	return &Energy{
		appliances: cfg.Appliances, market: cfg.MarketPrices, loc: loc,
		meter:  openMeter(file("energy.json")),
		prices: openPrices(file("prices.json"), loc),
		wake:   make(chan struct{}, 1),
	}
}

// Run meters the appliances until ctx ends, then keeps the last hour. The
// prices are downloaded from the first report on.
func (e *Energy) Run(ctx context.Context) {
	sample := time.NewTicker(sampleEvery)
	defer sample.Stop()
	if e.market {
		go e.followPrices(ctx)
	}
	last, saved := time.Now(), time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-sample.C:
			// At most a few missed ticks: a longer gap was not watched.
			e.meter.add(now, e.appliances(), min(now.Sub(last), 3*sampleEvery))
			last = now
			if now.Sub(saved) >= saveEvery {
				e.meter.save(now)
				saved = now
			}
		}
	}
}

// Close keeps what was metered since the last save.
func (e *Energy) Close() { e.meter.save(time.Now()) }

// WantPrices starts the downloads without waiting for a report.
func (e *Energy) WantPrices() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func (e *Energy) followPrices(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-e.wake:
	}
	check := time.NewTicker(time.Minute)
	defer check.Stop()
	for {
		if now := time.Now(); e.prices.due(now) {
			if err := e.prices.refresh(ctx, now); err != nil {
				log.Printf("energy: no market prices, trying again in %s: %v", retryAfter, err)
			} else {
				log.Printf("energy: market prices up to date")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-check.C:
		}
	}
}

// Report covers one of the ranges, as of now.
func (e *Energy) Report(period string, now time.Time) (Report, error) {
	e.WantPrices()
	now = now.In(e.loc)
	today := midnight(now)
	r := Report{Range: period, At: now, PanelsKWp: PanelsKWp, Simulated: true}

	var count sum
	switch period {
	case Today:
		for _, h := range hoursOf(today) {
			start := time.Unix(h*3600, 0).In(e.loc)
			p := Point{Time: start}
			var s sum
			s.price(e, h)
			if start.Before(now) {
				s.energy(e, h, now)
				t := s.totals()
				p.Produced, p.Used = &t.Produced, &t.Used
				p.Partial = now.Before(start.Add(time.Hour))
			}
			p.Price = s.totals().Price
			r.Points = append(r.Points, p)
			count.add(s)
		}
		r.Previous = e.day(today.AddDate(0, 0, -1), now.AddDate(0, 0, -1)).totals()
	case Week, Month:
		days := map[string]int{Week: 7, Month: 30}[period]
		var before sum
		for i := 2 * days; i >= 1; i-- {
			day := today.AddDate(0, 0, -i)
			s := e.day(day, now)
			if i > days {
				before.add(s)
				continue
			}
			t := s.totals()
			r.Points = append(r.Points, Point{Time: day, Produced: &t.Produced, Used: &t.Used, Price: t.Price})
			count.add(s)
		}
		r.Previous = before.totals()
	default:
		return Report{}, fmt.Errorf("range must be %s, %s or %s", Today, Week, Month)
	}

	r.Total = count.totals()
	var thisHour sum
	thisHour.price(e, hourOf(now))
	r.Now = Now{SolarW: solarWatts(now), HouseW: restWatts(now) + e.appliances(), Price: thisHour.totals().Price}
	count.add(thisHour)
	switch count.marketHours {
	case count.hours:
		r.PriceSource = "market"
	case 0:
		r.PriceSource = "simulated"
	default:
		r.PriceSource = "mixed"
	}
	if count.marketHours > 0 {
		e.prices.mu.Lock()
		r.RateDate = e.prices.data.RateDate
		e.prices.mu.Unlock()
	}
	return r, nil
}

// sum adds up hours.
type sum struct {
	produced, used     Amount
	prices             float64
	hours, marketHours int
}

func (s *sum) price(e *Energy, hour int64) {
	ron, market := e.prices.at(hour)
	s.prices += ron
	s.hours++
	if market {
		s.marketHours++
	}
}

// energy adds an hour's electricity, up to now.
func (s *sum) energy(e *Energy, hour int64, now time.Time) {
	const step = 5 * time.Minute
	start := time.Unix(hour*3600, 0).In(e.loc)
	end := start.Add(time.Hour)
	if now.Before(end) {
		end = now
	}
	var solar, rest, usual float64 // Wh
	for t := start; t.Before(end); t = t.Add(step) {
		d := min(step, end.Sub(t))
		mid := t.Add(d / 2)
		solar += solarWatts(mid) * d.Hours()
		rest += restWatts(mid) * d.Hours()
		usual += usualWatts(mid) * d.Hours()
	}
	m := e.meter.at(hour)
	watched := min(1, m.Seconds/max(1, end.Sub(start).Seconds()))
	ron, _ := e.prices.at(hour)
	produced := solar / 1000
	used := (rest + m.Wh + usual*(1-watched)) / 1000
	s.produced.KWh += produced
	s.produced.RON += produced * ron
	s.used.KWh += used
	s.used.RON += used * ron
}

func (s *sum) add(o sum) {
	s.produced.KWh += o.produced.KWh
	s.produced.RON += o.produced.RON
	s.used.KWh += o.used.KWh
	s.used.RON += o.used.RON
	s.prices += o.prices
	s.hours += o.hours
	s.marketHours += o.marketHours
}

func (s sum) totals() Totals {
	return Totals{
		Produced: s.produced, Used: s.used,
		Balance: Amount{s.produced.KWh - s.used.KWh, s.produced.RON - s.used.RON},
		Price:   s.prices / float64(max(1, s.hours)),
	}
}

// day adds up a day's hours, up to now. The price is the whole day's.
func (e *Energy) day(day, now time.Time) sum {
	var s sum
	for _, h := range hoursOf(day) {
		s.price(e, h)
		if time.Unix(h*3600, 0).Before(now) {
			s.energy(e, h, now)
		}
	}
	return s
}

func hourOf(t time.Time) int64 { return t.Unix() / 3600 }

func midnight(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}

// hoursOf lists a day's hours: 23 or 25 of them when the clocks change.
func hoursOf(day time.Time) []int64 {
	var out []int64
	for h, end := hourOf(day), hourOf(day.AddDate(0, 0, 1)); h < end; h++ {
		out = append(out, h)
	}
	return out
}
