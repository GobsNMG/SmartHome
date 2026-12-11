package hub

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxScenes        = 12
	maxVacationModes = 8
	maxLeadMin       = 180
	maxPlanMin       = 180 * 24 * 60 // half a year ahead
)

// Scene is a button the family sets up: what the house does before they get
// home. It starts at once, or ahead of an arrival time given to the hub.
type Scene struct {
	ID      string        `json:"id"`
	Name    string        `json:"name"`
	Icon    string        `json:"icon"`
	Pinned  bool          `json:"pinned"`   // also on the app's first page
	LeadMin int           `json:"lead_min"` // starts this many minutes before the arrival
	Actions []SceneAction `json:"actions"`
	Planned *Plan         `json:"planned"`
}

// SceneAction is the setting of one appliance.
type SceneAction struct {
	ID string `json:"id"`
	AppliancePatch
}

type Plan struct {
	ArriveAt time.Time `json:"arrive_at"`
	StartAt  time.Time `json:"start_at"`
}

// VacationMode keeps an empty house between two temperatures: warm enough for
// its pipes, cool enough for its plants (see vacation.go).
type VacationMode struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Icon    string   `json:"icon"`
	MinTemp *float64 `json:"min_temp"` // °C; null = the heating stays off
	MaxTemp *float64 `json:"max_temp"` // °C; null = no cooling
	Arm     bool     `json:"arm"`      // arm the alarm when it starts
}

// Vacation is the one that runs.
type Vacation struct {
	Mode  string    `json:"mode"`
	Since time.Time `json:"since"`
	// Armed: the alarm is on, and has to come back on after a power cut.
	Armed bool `json:"armed"`
	// Before are the settings of heating, cooling and ventilation to put back.
	Before []SceneAction `json:"before"`
}

// Presets is what the family set up, and what of it is planned or running. It
// is kept in a file (0600), so a power cut in an empty house changes nothing.
// A Presets is never changed in place: Home replaces it whole.
type Presets struct {
	Scenes   []Scene        `json:"scenes"`
	Modes    []VacationMode `json:"vacation_modes"`
	Vacation *Vacation      `json:"vacation"`

	path string
}

func ptr[T any](v T) *T { return &v }

// readyMade are the buttons and modes of a new hub, to use or to edit.
//
// 13 °C is the 55 °F usually advised for a heated house left empty in winter.
func readyMade() *Presets {
	on := func(id string, p AppliancePatch) SceneAction { p.On = ptr(true); return SceneAction{id, p} }
	return &Presets{
		Scenes: []Scene{
			{ID: "warm-home", Name: "Warm home", Icon: "flame", Pinned: true, LeadMin: 45, Actions: []SceneAction{
				on("heater-bedroom", AppliancePatch{Target: ptr(22.0)}),
				on("light-living", AppliancePatch{Level: ptr(60)}),
			}},
			{ID: "cool-home", Name: "Cool home", Icon: "snowflake", Pinned: true, LeadMin: 30, Actions: []SceneAction{
				on("ac-living", AppliancePatch{Target: ptr(24.0), Mode: ptr("cool")}),
				on("fan-kitchen", AppliancePatch{Level: ptr(1)}),
			}},
			{ID: "evening-lights", Name: "Evening lights", Icon: "lightbulb", Pinned: true, LeadMin: 5, Actions: []SceneAction{
				on("light-living", AppliancePatch{Level: ptr(70)}),
				on("light-kitchen", AppliancePatch{Level: ptr(80)}),
			}},
		},
		Modes: []VacationMode{
			{ID: "winter", Name: "Winter", Icon: "snowflake", MinTemp: ptr(13.0), Arm: true},
			{ID: "summer", Name: "Summer", Icon: "leaf", MaxTemp: ptr(28.0), Arm: true},
			{ID: "short-trip", Name: "Short trip", Icon: "luggage", MinTemp: ptr(16.0), MaxTemp: ptr(27.0), Arm: true},
		},
	}
}

func OpenPresets(path string) (*Presets, error) {
	p := readyMade()
	p.path = path
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	kept := &Presets{path: path}
	if err := json.Unmarshal(raw, kept); err != nil {
		// The rest of the house must still start: set the file aside.
		log.Printf("presets: unreadable, starting with the ready-made ones (the old file is %s.unreadable): %v", path, err)
		return p, os.Rename(path, path+".unreadable")
	}
	kept.Scenes, kept.Modes = append([]Scene{}, kept.Scenes...), append([]VacationMode{}, kept.Modes...)
	if v := kept.Vacation; v != nil && kept.mode(v.Mode) == nil {
		kept.Vacation = nil
	}
	return kept, nil
}

func (p *Presets) save() error {
	if p.path == "" {
		return nil
	}
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	tmp := p.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p.path)
}

// copy is safe to change field by field (see Presets).
func (p *Presets) copy() *Presets {
	next := *p
	next.Scenes, next.Modes = slices.Clone(p.Scenes), slices.Clone(p.Modes)
	return &next
}

func (p *Presets) scene(id string) *Scene {
	if i := slices.IndexFunc(p.Scenes, func(s Scene) bool { return s.ID == id }); i >= 0 {
		return &p.Scenes[i]
	}
	return nil
}

func (p *Presets) mode(id string) *VacationMode {
	if i := slices.IndexFunc(p.Modes, func(m VacationMode) bool { return m.ID == id }); i >= 0 {
		return &p.Modes[i]
	}
	return nil
}

func newID() string {
	id := make([]byte, 6)
	_, _ = rand.Read(id)
	return hex.EncodeToString(id)
}

var iconName = regexp.MustCompile(`^[a-z0-9-]{1,24}$`)

// label checks what a scene and a vacation mode have in common. The name ends
// up in the log, so it stays on one line.
func label(name, icon string) (string, error) {
	name = strings.TrimSpace(name)
	if n := utf8.RuneCountInString(name); n < 1 || n > 24 {
		return "", errors.New("the name must have 1-24 characters")
	}
	if !utf8.ValidString(name) || strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return "", errors.New("the name must be plain text on one line")
	}
	if !iconName.MatchString(icon) {
		return "", errors.New("the icon must be a name such as \"flame\"")
	}
	return name, nil
}

// checkScene returns the scene as it will be kept, without what only the hub sets.
func checkScene(in Scene, appl *Appliances) (Scene, error) {
	name, err := label(in.Name, in.Icon)
	if err != nil {
		return in, err
	}
	if in.LeadMin < 0 || in.LeadMin > maxLeadMin {
		return in, fmt.Errorf("lead_min must be 0-%d minutes", maxLeadMin)
	}
	if len(in.Actions) == 0 {
		return in, errors.New("choose at least one appliance")
	}
	out := Scene{Name: name, Icon: in.Icon, Pinned: in.Pinned, LeadMin: in.LeadMin}
	seen := map[string]bool{}
	for _, a := range in.Actions {
		if seen[a.ID] {
			return in, errors.New("each appliance can be there only once")
		}
		seen[a.ID] = true
		if a.On == nil {
			return in, errors.New("say whether each appliance is on or off")
		}
		if !*a.On { // its other settings do not matter
			a.AppliancePatch = AppliancePatch{On: a.On}
		}
		if err := appl.Check(a.ID, a.AppliancePatch); err != nil {
			return in, err
		}
		out.Actions = append(out.Actions, a)
	}
	return out, nil
}

func checkMode(in VacationMode) (VacationMode, error) {
	name, err := label(in.Name, in.Icon)
	if err != nil {
		return in, err
	}
	in.Name = name
	outside := func(v *float64, lo, hi float64) bool { return v != nil && (math.IsNaN(*v) || *v < lo || *v > hi) }
	switch {
	case outside(in.MinTemp, 5, 25):
		return in, errors.New("min_temp must be 5-25 °C")
	case outside(in.MaxTemp, 18, 31):
		return in, errors.New("max_temp must be 18-31 °C")
	case in.MinTemp != nil && in.MaxTemp != nil && *in.MaxTemp-*in.MinTemp < 3:
		return in, errors.New("max_temp must be at least 3 °C above min_temp")
	}
	return in, nil
}

// plan says when a scene has to start so the house is ready inMin minutes from now.
func (s Scene) plan(inMin int, now time.Time) *Plan {
	p := Plan{ArriveAt: now.Add(time.Duration(inMin) * time.Minute).UTC().Truncate(time.Second)}
	return p.start(s.LeadMin, now)
}

func (p Plan) start(leadMin int, now time.Time) *Plan {
	p.StartAt = p.ArriveAt.Add(-time.Duration(leadMin) * time.Minute)
	if now = now.UTC().Truncate(time.Second); p.StartAt.Before(now) {
		p.StartAt = now
	}
	return &p
}
