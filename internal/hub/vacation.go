package hub

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"smarthome/internal/events"
)

// How the hub runs what the family set up (presets.go): the buttons that
// prepare the house and the vacation modes. Nothing here opens the door,
// disarms the alarm or makes a sound, and both wait while gas or fire lasts.

const (
	// About 20 °F: the outside temperature at which field tests (University of
	// Illinois) saw pipes without insulation begin to freeze in unheated spaces.
	// The heating then keeps a little more.
	hardFrost  = -7.0
	frostExtra = 2.0

	// Air this much colder than the rooms cools them for 45 W, not 1100 W.
	airMargin = 2.0

	// A plan the hub slept through still runs until this long after the arrival.
	lateLimit = 3 * time.Hour
	// The motion sensor needs about a minute once the power is back.
	rearmDelay = 2 * time.Minute
)

// VacationNow is the vacation as the dashboard and the app show it.
type VacationNow struct {
	Mode    string    `json:"mode"`
	Name    string    `json:"name"`
	Since   time.Time `json:"since"`
	Doing   string    `json:"doing"` // heating, cooling, ventilating, holding, paused
	Msg     string    `json:"msg"`
	Outside *float64  `json:"outside"` // °C, from the forecast
}

type VacationView struct {
	Modes  []VacationMode `json:"modes"`
	Active *VacationNow   `json:"active"`
}

// keep is what a vacation mode asks of the house at this moment.
type keep struct {
	doing, msg      string
	heater, ac, fan AppliancePatch
}

// decide works with the temperature inside and outside, either of which may be
// unknown; was is what it decided last, so that cooling does not flicker.
func (m VacationMode) decide(inside, outside *float64, was string) keep {
	off := AppliancePatch{On: ptr(false)}
	k := keep{doing: "holding", heater: off, ac: off, fan: off}
	air := "no reading inside"
	if inside != nil {
		air = deg(*inside) + " inside"
	}
	if outside != nil {
		air += ", " + deg(*outside) + " outside"
	}

	if m.MinTemp != nil {
		low, why := *m.MinTemp, ""
		if outside != nil && *outside <= hardFrost {
			low, why = low+frostExtra, " ("+deg(frostExtra)+" more, for the hard frost)"
		}
		// The heating has its own thermostat: it needs no reading from the hub.
		k.heater = AppliancePatch{On: ptr(true), Target: &low}
		if inside == nil || *inside < low-0.3 {
			k.doing, k.msg = "heating", "Heating to "+deg(low)+why+": "+air
			return k
		}
	}
	if m.MaxTemp != nil && inside != nil {
		high, margin := *m.MaxTemp, airMargin
		if was == "ventilating" {
			margin /= 2
		}
		switch cooling := was == "cooling" || was == "ventilating"; {
		case *inside <= high && !(cooling && *inside > high-0.7):
		case outside != nil && *outside < *inside-margin:
			k.fan = AppliancePatch{On: ptr(true), Level: ptr(3)}
			k.doing, k.msg = "ventilating", "Ventilating with the cooler air outside: "+air
			return k
		default:
			k.ac = AppliancePatch{On: ptr(true), Target: ptr(high - 1), Mode: ptr("cool")}
			k.doing, k.msg = "cooling", "Cooling to "+deg(high-1)+": "+air
			return k
		}
	}
	switch {
	case m.MinTemp != nil && m.MaxTemp != nil:
		k.msg = "Kept between " + deg(*k.heater.Target) + " and " + deg(*m.MaxTemp) + ": " + air
	case m.MinTemp != nil:
		k.msg = "The heating starts below " + deg(*k.heater.Target) + ": " + air
	case m.MaxTemp != nil:
		k.msg = "The cooling starts above " + deg(*m.MaxTemp) + ": " + air
	default:
		k.msg = "Heating and cooling are off: " + air
	}
	return k
}

func deg(v float64) string {
	return strconv.FormatFloat(math.Round(v*10)/10+0, 'f', -1, 64) + " °C"
}

// clock is how the log writes a time: with the date when it is not today.
func clock(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if t.Format(time.DateOnly) == now.Format(time.DateOnly) {
		return t.Format("15:04")
	}
	return t.Format("2 Jan 15:04")
}

var (
	errNoPresets = errors.New("buttons and vacation modes are off on this hub")
	errNoScene   = errors.New("no such button")
	errNoMode    = errors.New("no such vacation mode")
)

// SetPresets connects the buttons and the vacation modes; outside gives the
// temperature outside, nil when it is not known. Call it before the link runs.
func (h *Home) SetPresets(p *Presets, outside func(time.Time) *float64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.presets, h.outside = p, outside
	if v := p.Vacation; v != nil {
		name := p.mode(v.Mode).Name
		h.vacation = VacationNow{Mode: v.Mode, Name: name, Since: v.Since, Doing: "paused", Msg: "Waiting for the first reading"}
		msg := "Vacation goes on after a restart (" + name + ")"
		if v.Armed {
			wait := max(h.cfg.ExitDelay, rearmDelay)
			h.mode, h.armAt = "AWAY", time.Now().Add(wait)
			msg += fmt.Sprintf(" — arming again in %s", wait)
		}
		h.events.Add(events.LevelInfo, "vacation", msg, nil)
	}
}

// savePresets keeps the change in memory even when the card cannot be
// written: a worn-out card must not stop the protection against frost.
func (h *Home) savePresets(next *Presets) {
	h.presets = next
	if err := next.save(); err != nil {
		h.limited("presets", time.Minute, events.LevelWarn, "system", "Buttons and vacation could not be saved, a restart will lose the change: "+err.Error(), nil)
	}
}

func (h *Home) onVacation() bool { return h.presets != nil && h.presets.Vacation != nil }

// emergency names the alarm the house is in: "gas", "fire" or "".
func (h *Home) emergency() string {
	switch {
	case h.gasEmergency:
		return "gas"
	case h.heatAlarm:
		return "fire"
	}
	return ""
}

// tendPresets starts the plans that are due and keeps the vacation's
// temperatures. Tick calls it once per second.
func (h *Home) tendPresets(now time.Time) (changed bool) {
	if h.presets == nil {
		return false
	}
	alarm := h.emergency()
	for _, s := range h.presets.Scenes {
		switch p := s.Planned; {
		case p == nil || now.Before(p.StartAt):
		case now.After(p.ArriveAt.Add(lateLimit)):
			next := h.presets.copy()
			next.scene(s.ID).Planned = nil
			h.savePresets(next)
			h.events.Add(events.LevelWarn, "scene", fmt.Sprintf("%q was planned for %s but could not start in time", s.Name, clock(p.ArriveAt, now)), nil)
			changed = true
		case alarm != "":
			h.limited("scene-waits", 10*time.Minute, events.LevelInfo, "scene", fmt.Sprintf("%q waits until the %s alarm is over", s.Name, alarm), nil)
		default:
			h.startScene(s, "for the arrival at "+clock(p.ArriveAt, now))
			changed = true
		}
	}

	if !h.onVacation() {
		return changed
	}
	v := h.presets.Vacation
	m := h.presets.mode(v.Mode)
	var inside, outside *float64
	if h.online {
		inside = h.tele.Temp
	}
	if h.outside != nil {
		outside = h.outside(now)
	}
	k := keep{doing: "paused", msg: "Paused until the " + alarm + " alarm is over"}
	switch alarm {
	case "gas": // nothing is switched: the alarm runs the ventilation
	case "fire": // air would feed it
		h.appl.Keep("ac", AppliancePatch{On: ptr(false)})
		h.appl.Keep("fan", AppliancePatch{On: ptr(false)})
	default:
		k = m.decide(inside, outside, h.vacation.Doing)
		h.appl.Keep("heater", k.heater)
		h.appl.Keep("ac", k.ac)
		h.appl.Keep("fan", k.fan)
		if k.doing == "heating" && inside != nil && *inside < 5 {
			h.limited("frost", 12*time.Hour, events.LevelWarn, "vacation", "Only "+deg(*inside)+" inside although the heating is on — the pipes can freeze", nil)
		}
	}
	if k.doing != h.vacation.Doing {
		h.limited("vacation-"+k.doing, 10*time.Minute, events.LevelInfo, "vacation", "Vacation ("+m.Name+"): "+k.msg, nil)
	}
	was := h.vacation
	h.vacation = VacationNow{Mode: m.ID, Name: m.Name, Since: v.Since, Doing: k.doing, Msg: k.msg, Outside: outside}
	return changed || was.Msg != k.msg || was.Name != m.Name
}

// startScene puts a button's settings in place. The family is coming home:
// a vacation ends first, so its temperatures do not stay.
func (h *Home) startScene(s Scene, why string) {
	next := h.presets.copy()
	next.scene(s.ID).Planned = nil
	ended := next.Vacation
	next.Vacation = nil
	h.savePresets(next)
	if ended != nil {
		h.putBack(ended, fmt.Sprintf("the button %q", s.Name))
	}
	done := make([]string, 0, len(s.Actions))
	for _, a := range s.Actions {
		msg, err := h.appl.Apply(a.ID, a.AppliancePatch)
		if err != nil {
			msg = err.Error()
		}
		done = append(done, msg)
	}
	h.events.Add(events.LevelInfo, "scene", fmt.Sprintf("%q started %s: %s", s.Name, why, strings.Join(done, ", ")), nil)
}

// putBack ends a vacation in the house itself: heating, cooling and
// ventilation as they were before it. The alarm stays as it is.
func (h *Home) putBack(v *Vacation, by string) {
	for _, a := range v.Before {
		_, _ = h.appl.Apply(a.ID, a.AppliancePatch)
	}
	h.vacation = VacationNow{}
	h.events.Add(events.LevelInfo, "vacation", "Vacation ended by "+by+" — heating, cooling and ventilation are as before", nil)
}

// vacationArmed remembers whether a power cut has to arm the alarm again.
func (h *Home) vacationArmed(armed bool) {
	if !h.onVacation() || h.presets.Vacation.Armed == armed {
		return
	}
	next := h.presets.copy()
	v := *next.Vacation
	v.Armed = armed
	next.Vacation = &v
	h.savePresets(next)
}

// ---------------------------------------------------------------- actions (UI / API)

// SaveScene changes a button, or makes a new one when id is empty.
func (h *Home) SaveScene(id string, in Scene, by string) (string, error) {
	err := h.do(func() error {
		if h.presets == nil {
			return errNoPresets
		}
		s, err := checkScene(in, h.appl)
		if err != nil {
			return err
		}
		next := h.presets.copy()
		if id == "" {
			if len(next.Scenes) >= maxScenes {
				return fmt.Errorf("there can be at most %d buttons", maxScenes)
			}
			id = newID()
			next.Scenes = append(next.Scenes, Scene{ID: id})
		}
		old := next.scene(id)
		if old == nil {
			return errNoScene
		}
		s.ID = id
		if p := old.Planned; p != nil {
			s.Planned = p.start(s.LeadMin, time.Now())
		}
		*old = s
		h.savePresets(next)
		h.events.Add(events.LevelInfo, "scene", fmt.Sprintf("Button %q saved by %s", s.Name, by), nil)
		return nil
	})
	return id, err
}

func (h *Home) DeleteScene(id, by string) error {
	return h.do(func() error {
		if h.presets == nil {
			return errNoPresets
		}
		s := h.presets.scene(id)
		if s == nil {
			return errNoScene
		}
		next := h.presets.copy()
		next.Scenes = slices.DeleteFunc(next.Scenes, func(x Scene) bool { return x.ID == id })
		h.savePresets(next)
		h.events.Add(events.LevelInfo, "scene", fmt.Sprintf("Button %q deleted by %s", s.Name, by), nil)
		return nil
	})
}

// notDuringAlarm: what a button or a vacation puts in place would undo what
// the alarm did (heating off, ventilation at maximum).
func (h *Home) notDuringAlarm() error {
	if alarm := h.emergency(); alarm != "" {
		return fmt.Errorf("not during the %s alarm", alarm)
	}
	return nil
}

// RunScene starts a button now (inMin 0), or plans it so that the house is
// ready when the family arrives, inMin minutes from now.
func (h *Home) RunScene(id string, inMin int, by string) error {
	return h.do(func() error {
		if h.presets == nil {
			return errNoPresets
		}
		s := h.presets.scene(id)
		if s == nil {
			return errNoScene
		}
		if inMin == 0 {
			if err := h.notDuringAlarm(); err != nil {
				return err
			}
			h.startScene(*s, "by "+by)
			return nil
		}
		next := h.presets.copy()
		if err := planReturn(next, id, inMin); err != nil {
			return err
		}
		h.savePresets(next)
		h.logPlan(id, by)
		return nil
	})
}

func planReturn(next *Presets, id string, inMin int) error {
	if inMin < 1 || inMin > maxPlanMin {
		return fmt.Errorf("the arrival must be 1-%d minutes from now", maxPlanMin)
	}
	s := next.scene(id)
	if s == nil {
		return errNoScene
	}
	s.Planned = s.plan(inMin, time.Now())
	return nil
}

func (h *Home) logPlan(id, by string) {
	s, now := h.presets.scene(id), time.Now()
	h.events.Add(events.LevelInfo, "scene", fmt.Sprintf("%q planned by %s: starts at %s, ready at %s", s.Name, by, clock(s.Planned.StartAt, now), clock(s.Planned.ArriveAt, now)), nil)
}

func (h *Home) CancelScene(id, by string) error {
	return h.do(func() error {
		if h.presets == nil {
			return errNoPresets
		}
		next := h.presets.copy()
		s := next.scene(id)
		if s == nil {
			return errNoScene
		}
		if s.Planned == nil {
			return nil
		}
		s.Planned = nil
		h.savePresets(next)
		h.events.Add(events.LevelInfo, "scene", fmt.Sprintf("The plan for %q was cancelled by %s", s.Name, by), nil)
		return nil
	})
}

// SaveVacationMode changes a vacation mode, also the one that runs, or makes
// a new one when id is empty.
func (h *Home) SaveVacationMode(id string, in VacationMode, by string) (string, error) {
	err := h.do(func() error {
		if h.presets == nil {
			return errNoPresets
		}
		m, err := checkMode(in)
		if err != nil {
			return err
		}
		next := h.presets.copy()
		if id == "" {
			if len(next.Modes) >= maxVacationModes {
				return fmt.Errorf("there can be at most %d vacation modes", maxVacationModes)
			}
			id = newID()
			next.Modes = append(next.Modes, VacationMode{ID: id})
		}
		old := next.mode(id)
		if old == nil {
			return errNoMode
		}
		m.ID = id
		*old = m
		h.savePresets(next)
		h.events.Add(events.LevelInfo, "vacation", fmt.Sprintf("Vacation mode %q saved by %s", m.Name, by), nil)
		h.tendPresets(time.Now())
		return nil
	})
	return id, err
}

func (h *Home) DeleteVacationMode(id, by string) error {
	return h.do(func() error {
		if h.presets == nil {
			return errNoPresets
		}
		m := h.presets.mode(id)
		if m == nil {
			return errNoMode
		}
		if v := h.presets.Vacation; v != nil && v.Mode == id {
			return errors.New("this vacation mode is on — end the vacation first")
		}
		next := h.presets.copy()
		next.Modes = slices.DeleteFunc(next.Modes, func(x VacationMode) bool { return x.ID == id })
		h.savePresets(next)
		h.events.Add(events.LevelInfo, "vacation", fmt.Sprintf("Vacation mode %q deleted by %s", m.Name, by), nil)
		return nil
	})
}

// StartVacation leaves the house to a vacation mode, or changes the mode of
// the vacation that runs. With a scene and backInMin, that button starts in
// time for the return and ends the vacation. Plans made before are dropped:
// one of them would end it too soon.
func (h *Home) StartVacation(mode, scene string, backInMin int, by string) error {
	return h.do(func() error {
		if h.presets == nil {
			return errNoPresets
		}
		m := h.presets.mode(mode)
		if m == nil {
			return errNoMode
		}
		if (scene == "") != (backInMin == 0) {
			return errors.New("the return needs both a button and a time")
		}
		if err := h.notDuringAlarm(); err != nil {
			return err
		}
		now := time.Now()
		next := h.presets.copy()
		for i := range next.Scenes {
			next.Scenes[i].Planned = nil
		}
		if scene != "" {
			if err := planReturn(next, scene, backInMin); err != nil {
				return err
			}
		}
		v := Vacation{Mode: mode, Since: now.UTC().Truncate(time.Second), Armed: h.mode == "AWAY", Before: h.appl.Settings("heater", "ac", "fan")}
		if old := next.Vacation; old != nil {
			v.Since, v.Before = old.Since, old.Before
		}
		next.Vacation = &v
		h.savePresets(next)
		h.events.Add(events.LevelInfo, "vacation", fmt.Sprintf("Vacation started by %s (%s)", by, m.Name), nil)
		if scene != "" {
			h.logPlan(scene, by)
		}
		h.appl.AllLights(false)
		if m.Arm {
			h.setMode("AWAY", by)
		}
		h.vacation = VacationNow{}
		h.tendPresets(now)
		return nil
	})
}

// EndVacation also drops the plan for the return. It does not disarm: that
// takes the PIN or a known tag, as always.
func (h *Home) EndVacation(by string) error {
	return h.do(func() error {
		if !h.onVacation() {
			return errors.New("no vacation is on")
		}
		if err := h.notDuringAlarm(); err != nil {
			return err
		}
		next := h.presets.copy()
		v := next.Vacation
		next.Vacation = nil
		for i := range next.Scenes {
			next.Scenes[i].Planned = nil
		}
		h.savePresets(next)
		h.putBack(v, by)
		return nil
	})
}
