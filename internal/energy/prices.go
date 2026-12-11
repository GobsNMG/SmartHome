package energy

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync"
	"time"
)

// Two public pages, no account and no key. The hub only downloads them: it
// sends the country and the days it wants, nothing about the house.
const (
	// Romania's day-ahead market, every quarter of an hour, in EUR/MWh.
	marketURL = "https://api.energy-charts.info/price"
	// The National Bank of Romania's rates of the day.
	rateURL = "https://curs.bnr.ro/nbrfxrates.xml"
)

const (
	retryAfter    = 5 * time.Minute
	tomorrowEvery = time.Hour
	// Tomorrow's prices are out in the early afternoon.
	tomorrowFrom = 14
)

// usualPrice, in RON/kWh by hour of the day, stands in for an hour the market
// price is not known for: close to the averages of autumn 2026.
var usualPrice = [24]float64{
	1.24, 1.26, 1.25, 1.25, 1.24, 1.25, 1.34, 1.54, 1.65, 1.53, 1.44, 1.39,
	1.35, 1.35, 1.42, 1.55, 1.77, 1.84, 1.84, 1.82, 1.79, 1.70, 1.55, 1.38,
}

// marketData is also what prices.json holds, so the hub knows the prices it
// has seen when it starts without internet.
type marketData struct {
	Rate     float64           `json:"rate"` // RON for 1 EUR
	RateDate string            `json:"rate_date"`
	EUR      map[int64]float64 `json:"eur_mwh"` // by hour since 1970
}

type prices struct {
	path      string // "" = memory only
	loc       *time.Location
	client    *http.Client
	marketURL string
	rateURL   string

	mu    sync.Mutex
	data  marketData
	tried time.Time
}

func openPrices(path string, loc *time.Location) *prices {
	p := &prices{
		path: path, loc: loc, client: &http.Client{Timeout: 20 * time.Second},
		marketURL: marketURL, rateURL: rateURL,
	}
	if path != "" {
		raw, err := os.ReadFile(path)
		if err == nil {
			err = json.Unmarshal(raw, &p.data)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("energy: the kept prices are unreadable, asking again: %v", err)
			p.data = marketData{}
		}
	}
	return p
}

// at is the price of one kWh in RON for an hour, and whether the market gave it.
func (p *prices) at(hour int64) (ron float64, market bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if eur, ok := p.data.EUR[hour]; ok && p.data.Rate > 0 {
		return eur * p.data.Rate / 1000, true
	}
	return usualPrice[time.Unix(hour*3600, 0).In(p.loc).Hour()], false
}

// due says whether to ask the market now: for a day with missing hours, or in
// the afternoon for tomorrow.
func (p *prices) due(now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	since := now.Sub(p.tried)
	today := midnight(now.In(p.loc))
	missing := func(day time.Time) bool {
		for _, h := range hoursOf(day) {
			if _, ok := p.data.EUR[h]; !ok {
				return true
			}
		}
		return false
	}
	if p.data.Rate <= 0 || missing(today) {
		return since >= retryAfter
	}
	return now.In(p.loc).Hour() >= tomorrowFrom && since >= tomorrowEvery && missing(today.AddDate(0, 0, 1))
}

// refresh downloads the prices of the last two months, and tomorrow's if they
// are out, with the day's exchange rate.
func (p *prices) refresh(ctx context.Context, now time.Time) error {
	p.mu.Lock()
	p.tried = now
	kept := p.data
	p.mu.Unlock()

	today := midnight(now.In(p.loc))
	q := url.Values{
		"bzn":   {"RO"},
		"start": {today.AddDate(0, 0, -keepDays).Format(time.DateOnly)},
		"end":   {today.AddDate(0, 0, 1).Format(time.DateOnly)},
	}
	raw, err := p.get(ctx, p.marketURL+"?"+q.Encode())
	if err != nil {
		return err
	}
	eur, err := parseMarket(raw)
	if err != nil {
		return err
	}
	var rate float64
	var rateDate string
	raw, err = p.get(ctx, p.rateURL)
	if err == nil {
		rate, rateDate, err = parseRate(raw)
	}
	if err != nil {
		if kept.Rate <= 0 {
			return err
		}
		log.Printf("energy: keeping the exchange rate of %s: %v", kept.RateDate, err)
		rate, rateDate = kept.Rate, kept.RateDate
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	p.data = marketData{Rate: rate, RateDate: rateDate, EUR: eur}
	if p.path != "" {
		if err := writeJSON(p.path, p.data); err != nil {
			log.Printf("energy: could not keep the prices: %v", err)
		}
	}
	return nil
}

func (p *prices) get(ctx context.Context, address string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "smarthome-hub")
	res, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %s", req.URL.Host, res.Status)
	}
	return io.ReadAll(io.LimitReader(res.Body, 2<<20))
}

// parseMarket averages the quarters of each hour.
func parseMarket(raw []byte) (map[int64]float64, error) {
	var in struct {
		Seconds []int64    `json:"unix_seconds"`
		Price   []*float64 `json:"price"`
		Unit    string     `json:"unit"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("market prices: %w", err)
	}
	if len(in.Seconds) != len(in.Price) || in.Unit != "EUR / MWh" {
		return nil, fmt.Errorf("market prices: %d times, %d prices, unit %q", len(in.Seconds), len(in.Price), in.Unit)
	}
	sum, n := map[int64]float64{}, map[int64]float64{}
	for i, v := range in.Price {
		// The market's own limits are -500 and 4000 EUR/MWh, raised at times.
		if v == nil || *v < -1000 || *v > 10000 {
			continue
		}
		h := in.Seconds[i] / 3600
		sum[h] += *v
		n[h]++
	}
	if len(sum) == 0 {
		return nil, errors.New("market prices: none in the answer")
	}
	for h := range sum {
		sum[h] /= n[h]
	}
	return sum, nil
}

func parseRate(raw []byte) (float64, string, error) {
	var in struct {
		Cube struct {
			Date  string `xml:"date,attr"`
			Rates []struct {
				Currency string `xml:"currency,attr"`
				Value    string `xml:",chardata"`
			} `xml:"Rate"`
		} `xml:"Body>Cube"`
	}
	if err := xml.Unmarshal(raw, &in); err != nil {
		return 0, "", fmt.Errorf("exchange rate: %w", err)
	}
	for _, r := range in.Cube.Rates {
		if r.Currency != "EUR" {
			continue
		}
		v, err := strconv.ParseFloat(r.Value, 64)
		if err != nil || !(v > 1 && v < 50) {
			return 0, "", fmt.Errorf("exchange rate: %q RON for 1 EUR", r.Value)
		}
		return v, in.Cube.Date, nil
	}
	return 0, "", errors.New("exchange rate: no EUR in the answer")
}
