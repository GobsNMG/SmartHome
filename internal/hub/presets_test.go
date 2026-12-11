package hub

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"smarthome/internal/serial"
)

// presetsRig is a house with the ready-made buttons and vacation modes, kept
// in path, and a temperature outside that the test can change.
func presetsRig(t *testing.T, path string, outside *float64) *rig {
	t.Helper()
	r := newRig(t)
	p, err := OpenPresets(path)
	if err != nil {
		t.Fatal(err)
	}
	r.h.SetPresets(p, func(time.Time) *float64 { return outside })
	r.frame(nil)
	return r
}

func (r *rig) appliance(id string) Appliance {
	r.t.Helper()
	list, _ := r.h.appl.Snapshot()
	for _, x := range list {
		if x.ID == id {
			return x
		}
	}
	r.t.Fatalf("no appliance %q", id)
	return Appliance{}
}

// at sends a reading of the temperature inside and looks at the house one second later.
func (r *rig) at(temp float64) {
	r.frame(func(t *serial.Telemetry) { t.Temp = &temp })
	r.h.mu.Lock()
	r.h.presetsAt = time.Time{}
	r.h.mu.Unlock()
	r.h.Tick(time.Now())
}

func (r *rig) vacation() VacationNow {
	r.t.Helper()
	v := r.h.State().Vacation.Active
	if v == nil {
		r.t.Fatal("no vacation is on")
	}
	return *v
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestButtonPreparesTheHouseAtOnce(t *testing.T) {
	r := presetsRig(t, filepath.Join(t.TempDir(), "presets.json"), nil)
	must(t, r.h.RunScene("warm-home", 0, "test"))
	heat, light := r.appliance("heater-bedroom"), r.appliance("light-living")
	if !heat.On || heat.Target != 22 || !light.On || light.Level != 60 {
		t.Fatalf("heating %+v, light %+v", heat, light)
	}
	if e := r.lastEvent(); e.Kind != "scene" || !strings.Contains(e.Msg, "Heating ON 22.0°C, Living room lights ON 60%") {
		t.Fatal(e.Msg)
	}
	if cmds := r.commands(); cmds != "" {
		t.Fatalf("a button must never send a command to the door, sent %s", cmds)
	}
}

func TestButtonStartsInTimeForTheArrival(t *testing.T) {
	path := filepath.Join(t.TempDir(), "presets.json")
	r := presetsRig(t, path, nil)
	must(t, r.h.RunScene("warm-home", 60, "test")) // it needs 45 minutes
	start := time.Now().Add(15 * time.Minute)
	if p := r.h.State().Scenes[0].Planned; p == nil || p.StartAt.Sub(start).Abs() > 2*time.Second || p.ArriveAt.Sub(p.StartAt) != 45*time.Minute {
		t.Fatalf("plan %+v", p)
	}

	// A power cut in between: the plan is on the disk.
	r = presetsRig(t, path, nil)
	r.h.Tick(start.Add(-time.Minute))
	if r.appliance("heater-bedroom").On {
		t.Fatal("started too soon")
	}
	r.h.Tick(start.Add(2 * time.Second))
	if !r.appliance("heater-bedroom").On || r.h.State().Scenes[0].Planned != nil {
		t.Fatal("not started for the arrival")
	}

	// Planned with less time than it needs: it starts right away.
	must(t, r.h.RunScene("cool-home", 10, "test"))
	r.h.Tick(start.Add(4 * time.Second))
	if !r.appliance("ac-living").On {
		t.Fatal("a short plan must start at once")
	}

	must(t, r.h.RunScene("evening-lights", 30, "test"))
	must(t, r.h.CancelScene("evening-lights", "test"))
	r.h.Tick(start.Add(2 * time.Hour))
	if r.appliance("light-kitchen").On {
		t.Fatal("a cancelled plan started")
	}
}

func TestPlanTheHubSleptThroughIsDropped(t *testing.T) {
	r := presetsRig(t, filepath.Join(t.TempDir(), "presets.json"), nil)
	must(t, r.h.RunScene("warm-home", 60, "test"))
	r.h.Tick(time.Now().Add(4*time.Hour + 2*time.Minute))
	if r.appliance("heater-bedroom").On || r.h.State().Scenes[0].Planned != nil {
		t.Fatal("a plan from hours ago must not start")
	}
	if e := r.lastEvent(); e.Level != "warn" || !strings.Contains(e.Msg, "could not start in time") {
		t.Fatal(e.Msg)
	}
}

func TestGasComesBeforeTheButtons(t *testing.T) {
	r := presetsRig(t, filepath.Join(t.TempDir(), "presets.json"), nil)
	must(t, r.h.RunScene("evening-lights", 1, "test"))
	for range 3 {
		r.frame(func(t *serial.Telemetry) { t.Gas = 40 })
	}
	if err := r.h.RunScene("warm-home", 0, "test"); err == nil || !strings.Contains(err.Error(), "gas") {
		t.Fatal(err)
	}
	r.h.Tick(time.Now().Add(time.Minute))
	if r.appliance("light-living").On {
		t.Fatal("a light was switched on during the gas alarm")
	}
	r.h.mu.Lock()
	r.h.gasStart = time.Now().Add(-time.Minute)
	r.h.mu.Unlock()
	for range 20 {
		r.frame(func(t *serial.Telemetry) { t.Gas = 1017 })
	}
	r.h.Tick(time.Now().Add(2 * time.Minute))
	if !r.appliance("light-living").On {
		t.Fatal("the plan must start once the alarm is over")
	}
}

func TestButtonsCanBeMadeChangedAndDeleted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "presets.json")
	r := presetsRig(t, path, nil)
	id, err := r.h.SaveScene("", Scene{Name: "  Cină  ", Icon: "moon", LeadMin: 20, Actions: []SceneAction{{ID: "light-kitchen", AppliancePatch: AppliancePatch{On: ptr(true), Level: ptr(90)}}}}, "test")
	must(t, err)
	must(t, r.h.RunScene(id, 120, "test"))
	_, err = r.h.SaveScene(id, Scene{Name: "Cină", Icon: "moon", Pinned: true, LeadMin: 60, Actions: []SceneAction{{ID: "light-kitchen", AppliancePatch: AppliancePatch{On: ptr(false), Level: ptr(90)}}}}, "test")
	must(t, err)

	r = presetsRig(t, path, nil)
	list := r.h.State().Scenes
	s := list[len(list)-1]
	if len(list) != 4 || s.ID != id || s.Name != "Cină" || !s.Pinned || s.Actions[0].Level != nil {
		t.Fatalf("after a restart: %+v", s)
	}
	if s.Planned == nil || s.Planned.ArriveAt.Sub(s.Planned.StartAt) != time.Hour {
		t.Fatalf("the plan must follow the new lead time: %+v", s.Planned)
	}
	for _, x := range list {
		must(t, r.h.DeleteScene(x.ID, "test"))
	}
	if r = presetsRig(t, path, nil); r.h.State().Scenes == nil || len(r.h.State().Scenes) != 0 {
		t.Fatal("deleted buttons came back")
	}

	on := func(id string, p AppliancePatch) []SceneAction { p.On = ptr(true); return []SceneAction{{id, p}} }
	light := on("light-living", AppliancePatch{})
	for what, bad := range map[string]Scene{
		"no name":           {Icon: "home", Actions: light},
		"two lines":         {Name: "A\nB", Icon: "home", Actions: light},
		"long name":         {Name: strings.Repeat("x", 25), Icon: "home", Actions: light},
		"icon":              {Name: "A", Icon: "<b>", Actions: light},
		"lead":              {Name: "A", Icon: "home", LeadMin: 181, Actions: light},
		"nothing to do":     {Name: "A", Icon: "home"},
		"unknown appliance": {Name: "A", Icon: "home", Actions: on("door", AppliancePatch{})},
		"twice":             {Name: "A", Icon: "home", Actions: append(light, light...)},
		"neither on or off": {Name: "A", Icon: "home", Actions: []SceneAction{{ID: "light-living"}}},
		"on at 0%":          {Name: "A", Icon: "home", Actions: on("light-living", AppliancePatch{Level: ptr(0)})},
		"too hot":           {Name: "A", Icon: "home", Actions: on("heater-bedroom", AppliancePatch{Target: ptr(31.0)})},
		"cold cooling":      {Name: "A", Icon: "home", Actions: on("ac-living", AppliancePatch{Target: ptr(5.0)})},
	} {
		if _, err := r.h.SaveScene("", bad, "test"); err == nil {
			t.Errorf("%s: accepted", what)
		}
	}
	for range maxScenes {
		_, err := r.h.SaveScene("", Scene{Name: "A", Icon: "home", Actions: light}, "test")
		must(t, err)
	}
	if _, err := r.h.SaveScene("", Scene{Name: "A", Icon: "home", Actions: light}, "test"); err == nil {
		t.Fatal("there must be a limit")
	}
	if err := r.h.RunScene("nope", 0, "test"); err == nil {
		t.Fatal("an unknown button ran")
	}
	for _, in := range []int{-1, maxPlanMin + 1} {
		if err := r.h.RunScene(r.h.State().Scenes[0].ID, in, "test"); err == nil {
			t.Errorf("planned %d minutes ahead", in)
		}
	}
}

func TestWinterVacationKeepsThePipesFromFreezing(t *testing.T) {
	outside := -2.0
	r := presetsRig(t, filepath.Join(t.TempDir(), "presets.json"), &outside)
	heater := AppliancePatch{On: ptr(true), Target: ptr(21.5)}
	must(t, r.h.SetAppliance("heater-bedroom", heater, "test"))
	must(t, r.h.SetAppliance("fan-kitchen", AppliancePatch{On: ptr(true), Level: ptr(2)}, "test"))
	must(t, r.h.SetAppliance("light-living", AppliancePatch{On: ptr(true)}, "test"))

	must(t, r.h.StartVacation("winter", "", 0, "test"))
	if x := r.appliance("heater-bedroom"); !x.On || x.Target != 13 || x.Active {
		t.Fatalf("21 °C inside: %+v", x)
	}
	if v := r.vacation(); v.Doing != "holding" || v.Msg != "The heating starts below 13 °C: 21 °C inside, -2 °C outside" {
		t.Fatal(v.Msg)
	}
	if r.appliance("light-living").On || r.appliance("fan-kitchen").On || r.h.State().Security.Mode != "AWAY" {
		t.Fatal("the lights and the ventilation must go off and the alarm on")
	}

	r.at(11)
	if x, v := r.appliance("heater-bedroom"), r.vacation(); !x.Active || v.Doing != "heating" || v.Msg != "Heating to 13 °C: 11 °C inside, -2 °C outside" {
		t.Fatalf("%+v %s", x, v.Msg)
	}
	outside = -7
	r.at(14)
	if x, v := r.appliance("heater-bedroom"), r.vacation(); !x.Active || x.Target != 15 || v.Msg != "Heating to 15 °C (2 °C more, for the hard frost): 14 °C inside, -7 °C outside" {
		t.Fatalf("%+v %s", x, v.Msg)
	}

	// Nobody switches the heating off by mistake; the lights stay free.
	if err := r.h.SetAppliance("heater-bedroom", AppliancePatch{On: ptr(false)}, "test"); err == nil || !strings.Contains(err.Error(), "end the vacation first") {
		t.Fatal(err)
	}
	must(t, r.h.SetAppliance("light-kitchen", AppliancePatch{On: ptr(true)}, "test"))
	if err := r.h.DeleteVacationMode("winter", "test"); err == nil {
		t.Fatal("the mode that runs was deleted")
	}
	m := r.h.State().Vacation.Modes[0]
	m.MinTemp = ptr(8.0)
	_, err := r.h.SaveVacationMode("winter", m, "test")
	must(t, err)
	if x := r.appliance("heater-bedroom"); x.Target != 10 {
		t.Fatalf("a change of the mode that runs must count at once: %+v", x)
	}

	must(t, r.h.EndVacation("test"))
	if h, f := r.appliance("heater-bedroom"), r.appliance("fan-kitchen"); !h.On || h.Target != 21.5 || !f.On || f.Level != 2 {
		t.Fatalf("not as before: %+v %+v", h, f)
	}
	if r.h.State().Vacation.Active != nil || r.h.State().Security.Mode != "AWAY" {
		t.Fatal("ending the vacation must not disarm")
	}
	if err := r.h.EndVacation("test"); err == nil {
		t.Fatal("ended twice")
	}
}

func TestAlarmsComeBeforeTheVacation(t *testing.T) {
	r := presetsRig(t, filepath.Join(t.TempDir(), "presets.json"), nil)
	must(t, r.h.StartVacation("winter", "", 0, "test"))
	for range 3 {
		r.frame(func(t *serial.Telemetry) { t.Gas = 40 })
	}
	r.at(8)
	if h, f, v := r.appliance("heater-bedroom"), r.appliance("fan-kitchen"), r.vacation(); h.On || !f.On || f.Level != 3 || v.Doing != "paused" {
		t.Fatalf("during gas: %+v %+v %+v", h, f, v)
	}
	if err := r.h.EndVacation("test"); err == nil || !r.appliance("fan-kitchen").On {
		t.Fatal("the end of the vacation must not stop the ventilation during gas")
	}
	if err := r.h.StartVacation("summer", "", 0, "test"); err == nil {
		t.Fatal("what the alarm set would be put back after the vacation")
	}
	r.h.mu.Lock()
	r.h.gasStart = time.Now().Add(-time.Minute)
	r.h.mu.Unlock()
	for range 20 {
		r.frame(func(t *serial.Telemetry) { t.Gas = 1017 })
	}
	r.at(8)
	if h, f := r.appliance("heater-bedroom"), r.appliance("fan-kitchen"); !h.Active || h.Target != 13 || f.On {
		t.Fatalf("after the gas the heating must come back: %+v %+v", h, f)
	}

	// Fire: the air the vacation was blowing in stops.
	outside := 20.0
	r = presetsRig(t, filepath.Join(t.TempDir(), "presets.json"), &outside)
	r.h.cfg.TempAlarmAbove = 40
	must(t, r.h.StartVacation("summer", "", 0, "test"))
	r.at(35)
	if f := r.appliance("fan-kitchen"); !f.On || r.vacation().Doing != "ventilating" {
		t.Fatalf("%+v %+v", f, r.vacation())
	}
	for range 3 {
		r.at(45)
	}
	if f, a := r.appliance("fan-kitchen"), r.appliance("ac-living"); f.On || a.On || r.vacation().Msg != "Paused until the fire alarm is over" {
		t.Fatalf("during the fire: %+v %+v %s", f, a, r.vacation().Msg)
	}
}

func TestSummerVacationFollowsTheTemperatureOutside(t *testing.T) {
	m := VacationMode{MaxTemp: ptr(28.0)}
	for _, c := range []struct {
		inside, outside *float64
		was, want       string
	}{
		{ptr(26.0), ptr(35.0), "holding", "holding"},
		{ptr(28.0), ptr(35.0), "holding", "holding"},
		{ptr(29.0), ptr(35.0), "holding", "cooling"},
		{ptr(29.0), nil, "holding", "cooling"},
		{ptr(29.0), ptr(22.0), "holding", "ventilating"},
		{ptr(29.0), ptr(27.5), "holding", "cooling"},         // not cool enough to ventilate
		{ptr(29.0), ptr(27.5), "ventilating", "ventilating"}, // but enough to go on
		{ptr(29.0), ptr(28.5), "ventilating", "cooling"},
		{ptr(27.5), ptr(35.0), "cooling", "cooling"}, // down to 27.3, so it rests for a while
		{ptr(27.5), ptr(35.0), "holding", "holding"},
		{ptr(27.3), ptr(35.0), "cooling", "holding"},
		{nil, ptr(35.0), "cooling", "holding"},
	} {
		k := m.decide(c.inside, c.outside, c.was)
		if k.doing != c.want || *k.heater.On || *k.ac.On != (c.want == "cooling") || *k.fan.On != (c.want == "ventilating") {
			t.Errorf("inside %v, outside %v, was %s: %s (%s), want %s", c.inside, c.outside, c.was, k.doing, k.msg, c.want)
		}
	}
	if k := (VacationMode{MinTemp: ptr(13.0)}).decide(nil, nil, ""); k.doing != "heating" || k.msg != "Heating to 13 °C: no reading inside" {
		t.Errorf("without a reading the heating must run on its thermostat: %s", k.msg)
	}
	if s := deg(-0.04); s != "0 °C" {
		t.Error(s)
	}
}

func TestVacationSurvivesAPowerCut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "presets.json")
	r := presetsRig(t, path, nil)
	must(t, r.h.SetAppliance("heater-bedroom", AppliancePatch{On: ptr(true), Target: ptr(20.0)}, "test"))
	must(t, r.h.StartVacation("winter", "", 0, "test"))

	r = presetsRig(t, path, nil)
	if v := r.vacation(); v.Name != "Winter" {
		t.Fatalf("%+v", v)
	}
	r.at(10)
	if x := r.appliance("heater-bedroom"); !x.Active || x.Target != 13 {
		t.Fatalf("%+v", x)
	}
	if s := r.h.State().Security; s.Mode != "AWAY" || s.Armed {
		t.Fatalf("the sensor is still warming up: %+v", s)
	}
	r.h.Tick(time.Now().Add(rearmDelay + time.Second))
	if !r.h.State().Security.Armed {
		t.Fatal("the alarm must come back on")
	}
	must(t, r.h.EndVacation("test"))
	if x := r.appliance("heater-bedroom"); !x.On || x.Target != 20 {
		t.Fatalf("the settings from before must survive too: %+v", x)
	}

	// A neighbour came in with a known tag and disarmed: a power cut does not arm.
	must(t, r.h.StartVacation("winter", "", 0, "test"))
	must(t, r.h.Disarm("4321", "test"))
	r = presetsRig(t, path, nil)
	if r.h.State().Security.Mode != "HOME" || r.vacation().Name != "Winter" {
		t.Fatal("disarmed, but the vacation must go on")
	}
}

func TestButtonForTheReturnEndsTheVacation(t *testing.T) {
	r := presetsRig(t, filepath.Join(t.TempDir(), "presets.json"), nil)
	must(t, r.h.RunScene("cool-home", 30, "test")) // from before: it would end the vacation
	must(t, r.h.StartVacation("winter", "warm-home", 3*24*60, "test"))
	s := r.h.State().Scenes
	if s[0].Planned == nil || s[1].Planned != nil {
		t.Fatalf("only the return must stay planned: %+v %+v", s[0].Planned, s[1].Planned)
	}
	r.h.Tick(time.Now().Add(2 * 24 * time.Hour))
	if r.h.State().Vacation.Active == nil {
		t.Fatal("ended too soon")
	}
	r.h.Tick(time.Now().Add(3 * 24 * time.Hour))
	if x := r.appliance("heater-bedroom"); r.h.State().Vacation.Active != nil || !x.On || x.Target != 22 {
		t.Fatalf("%+v", x)
	}

	must(t, r.h.StartVacation("winter", "warm-home", 60, "test"))
	must(t, r.h.EndVacation("test"))
	if r.h.State().Scenes[0].Planned != nil {
		t.Fatal("the plan for the return must go with the vacation")
	}
	for _, bad := range []func() error{
		func() error { return r.h.StartVacation("nope", "", 0, "test") },
		func() error { return r.h.StartVacation("winter", "warm-home", 0, "test") },
		func() error { return r.h.StartVacation("winter", "", 60, "test") },
		func() error { return r.h.StartVacation("winter", "nope", 60, "test") },
	} {
		if bad() == nil || r.h.State().Vacation.Active != nil {
			t.Error("a wrong vacation started")
		}
	}
}

func TestVacationModesAreChecked(t *testing.T) {
	r := presetsRig(t, filepath.Join(t.TempDir(), "presets.json"), nil)
	for what, bad := range map[string]VacationMode{
		"too cold":   {Name: "A", Icon: "home", MinTemp: ptr(4.0)},
		"too warm":   {Name: "A", Icon: "home", MaxTemp: ptr(32.0)},
		"no room":    {Name: "A", Icon: "home", MinTemp: ptr(20.0), MaxTemp: ptr(22.0)},
		"no name":    {Icon: "home"},
		"two lines":  {Name: "A B", Icon: "home"},
		"wrong icon": {Name: "A", Icon: "Home!"},
	} {
		if _, err := r.h.SaveVacationMode("", bad, "test"); err == nil {
			t.Errorf("%s: accepted", what)
		}
	}
	id, err := r.h.SaveVacationMode("", VacationMode{Name: "Plants", Icon: "leaf", MinTemp: ptr(15.0), MaxTemp: ptr(26.0)}, "test")
	must(t, err)
	must(t, r.h.StartVacation(id, "", 0, "test"))
	if r.h.State().Security.Mode != "HOME" {
		t.Fatal("this mode does not arm")
	}
	must(t, r.h.EndVacation("test"))
	must(t, r.h.DeleteVacationMode(id, "test"))
	if len(r.h.State().Vacation.Modes) != 3 {
		t.Fatal("not deleted")
	}
}

func TestUnreadablePresetsAreSetAside(t *testing.T) {
	path := filepath.Join(t.TempDir(), "presets.json")
	must(t, os.WriteFile(path, []byte(`{"scenes": [`), 0o600))
	p, err := OpenPresets(path)
	must(t, err)
	if len(p.Scenes) != 3 || len(p.Modes) != 3 {
		t.Fatalf("%+v", p)
	}
	if raw, err := os.ReadFile(path + ".unreadable"); err != nil || string(raw) != `{"scenes": [` {
		t.Fatal("the old file must be kept aside")
	}
}
