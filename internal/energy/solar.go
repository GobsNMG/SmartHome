package energy

import (
	"math"
	"time"
)

// The panels are a mock: no inverter is wired to the hub. What they give is
// worked out from the real position of the sun over the house and a made-up
// sky, the same for a given day every time it is asked.
const (
	// PanelsKWp is the size of the mock roof.
	PanelsKWp = 5.0

	tilt = 35.0 // facing south
	// Inverter, wiring, dust and heat.
	performance = 0.82
)

// The house: the middle of the city is close enough.
const (
	Place     = "Galați"
	Latitude  = 45.44
	Longitude = 28.05
)

// solarWatts is what the mock panels give at t.
func solarWatts(t time.Time) float64 {
	u := t.UTC()
	day := float64(u.YearDay())
	rad := math.Pi / 180
	decl := 23.45 * rad * math.Sin(2*math.Pi*(284+day)/365)
	b := 2 * math.Pi * (day - 81) / 364
	eqTime := 9.87*math.Sin(2*b) - 7.53*math.Cos(b) - 1.5*math.Sin(b) // minutes
	minutes := float64(u.Hour()*60+u.Minute()) + float64(u.Second())/60
	solar := minutes + 4*Longitude + eqTime
	hour := (solar/60 - 12) * 15 * rad

	lat := Latitude * rad
	sinEl := math.Sin(lat)*math.Sin(decl) + math.Cos(lat)*math.Cos(decl)*math.Cos(hour)
	if sinEl <= 0.01 {
		return 0
	}
	onPanel := math.Sin(decl)*math.Sin(lat-tilt*rad) + math.Cos(decl)*math.Cos(lat-tilt*rad)*math.Cos(hour)
	beam := 1361 * math.Pow(0.7, math.Pow(1/sinEl, 0.678))
	light := beam*math.Max(0, onPanel) + 0.1*beam*sinEl
	return min(PanelsKWp*light*performance, PanelsKWp*1000) * sky(t)
}

// sky is how much of a clear day's light gets through: one value a day, and
// passing clouds that matter most on the days in between.
func sky(t time.Time) float64 {
	day := t.Unix() / 86400
	clear := 0.18 + 0.82*math.Pow(noise(day, 1), 1.2)
	broken := 1 - math.Abs(2*clear-1)
	return clear * (1 - 0.45*broken*smooth(t, 40*time.Minute, 2))
}

// noise is a fixed value in [0, 1) for each n: the mock data is the same on
// every run and needs no file.
func noise(n int64, salt uint64) float64 {
	x := uint64(n) + salt*0x9E3779B97F4A7C15 // splitmix64
	x = (x ^ x>>30) * 0xBF58476D1CE4E5B9
	x = (x ^ x>>27) * 0x94D049BB133111EB
	return float64((x^x>>31)>>11) / (1 << 53)
}

// smooth is noise over time, without jumps: one value every step, joined.
func smooth(t time.Time, step time.Duration, salt uint64) float64 {
	at := float64(t.Unix()) / step.Seconds()
	n := math.Floor(at)
	f := at - n
	f = f * f * (3 - 2*f)
	return noise(int64(n), salt)*(1-f) + noise(int64(n)+1, salt)*f
}
