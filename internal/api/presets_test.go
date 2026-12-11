package api

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"smarthome/internal/hub"
)

// A phone does all of this over the encrypted channel, as at home.
func TestPhoneSetsUpButtonsAndVacation(t *testing.T) {
	p := newPhoneFixture(t, t.TempDir())
	ph := pairedPhone(t, p, "Pixel 8")
	post := func(path, body string, want int) string {
		t.Helper()
		r := ph.call(http.MethodPost, path, body)
		if r.Status != want {
			t.Fatalf("%s %s: %d %s, want %d", path, body, r.Status, r.Body, want)
		}
		var out struct {
			ID    string `json:"id"`
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(r.Body, &out); err != nil {
			t.Fatal(err)
		}
		return out.ID + out.Error.Message
	}
	type state struct {
		Scenes   []hub.Scene       `json:"scenes"`
		Vacation *hub.VacationView `json:"vacation"`
	}
	get := func() (st state) {
		t.Helper()
		if err := json.Unmarshal(ph.call(http.MethodGet, "/api/state", "").Body, &st); err != nil {
			t.Fatal(err)
		}
		return st
	}

	// A hub without them says null, so the app can hide them.
	if st := get(); st.Scenes != nil || st.Vacation != nil {
		t.Fatalf("%+v", st)
	}
	post("/api/scenes/warm-home/run", `{}`, http.StatusConflict)

	presets, err := hub.OpenPresets(filepath.Join(t.TempDir(), "presets.json"))
	if err != nil {
		t.Fatal(err)
	}
	p.f.home.SetPresets(presets, func(time.Time) *float64 { return nil })
	if st := get(); len(st.Scenes) != 3 || len(st.Vacation.Modes) != 3 || st.Vacation.Active != nil {
		t.Fatalf("%+v", st)
	}

	id := post("/api/scenes", `{"name":"Dinner","icon":"moon","pinned":true,"lead_min":10,"actions":[{"id":"light-kitchen","on":true,"level":90}]}`, http.StatusOK)
	raw, _ := json.Marshal(get().Scenes[3])
	post("/api/scenes/"+id, strings.Replace(string(raw), "Dinner", "Late dinner", 1), http.StatusOK) // the whole object back
	post("/api/scenes/"+id+"/run", `{"in_min":90}`, http.StatusOK)
	if s := get().Scenes[3]; s.ID != id || s.Name != "Late dinner" || s.Planned == nil {
		t.Fatalf("%+v", s)
	}
	post("/api/scenes/"+id+"/cancel", `{}`, http.StatusOK)
	post("/api/scenes/"+id+"/run", `{}`, http.StatusOK)
	if s := get().Scenes[3]; s.Planned != nil {
		t.Fatalf("%+v", s)
	}
	if e := p.f.ev.Query(0, 1, "scene", false)[0]; !strings.Contains(e.Msg, `"Late dinner" started by phone "Pixel 8"`) {
		t.Fatal(e.Msg)
	}
	post("/api/scenes/"+id+"/delete", `{}`, http.StatusOK)
	if msg := post("/api/scenes/"+id+"/run", `{}`, http.StatusConflict); msg != "no such button" {
		t.Fatal(msg)
	}
	post("/api/scenes", `{"name":"Door","icon":"home","lead_min":0,"actions":[{"id":"door","on":true}]}`, http.StatusConflict)
	post("/api/scenes", `{"name":"Door","unlock":true}`, http.StatusBadRequest)

	mode := post("/api/vacation/modes", `{"name":"Plants","icon":"leaf","min_temp":15,"max_temp":26,"arm":false}`, http.StatusOK)
	post("/api/vacation/modes/"+mode, `{"name":"Plants","icon":"leaf","min_temp":16,"max_temp":null,"arm":false}`, http.StatusOK)
	post("/api/vacation/start", `{"mode":"`+mode+`","scene":"warm-home","back_in_min":2880}`, http.StatusOK)
	st := get()
	if v := st.Vacation.Active; v == nil || v.Name != "Plants" || v.Doing != "holding" || st.Scenes[0].Planned == nil {
		t.Fatalf("%+v", st)
	}
	if msg := post("/api/appliances/heater-bedroom", `{"on":false}`, http.StatusConflict); !strings.Contains(msg, "end the vacation first") {
		t.Fatal(msg)
	}
	post("/api/vacation/modes/"+mode+"/delete", `{}`, http.StatusConflict)
	post("/api/vacation/end", `{}`, http.StatusOK)
	post("/api/vacation/end", `{}`, http.StatusConflict)
	post("/api/vacation/modes/"+mode+"/delete", `{}`, http.StatusOK)
	if st := get(); st.Vacation.Active != nil || len(st.Vacation.Modes) != 3 || st.Scenes[0].Planned != nil {
		t.Fatalf("%+v", st)
	}
}

func TestButtonsNeedASignedInCaller(t *testing.T) {
	f := newFixture(t, false, 10, 4)
	for _, path := range []string{"/api/scenes", "/api/scenes/warm-home/run", "/api/vacation/start", "/api/vacation/end"} {
		res, err := http.Post(f.srv.URL+path, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s without a token: %d", path, res.StatusCode)
		}
	}
}
