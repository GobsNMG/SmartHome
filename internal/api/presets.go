package api

import (
	"net/http"

	"smarthome/internal/hub"
)

// presetRoutes are the buttons that prepare the house and the vacation modes
// (internal/hub/presets.go). GET /api/state shows them, as "scenes" and
// "vacation". A body may carry the whole object back: the id, the plan and
// whatever else only the hub sets are ignored.
func (s *Server) presetRoutes(mux *http.ServeMux) {
	post := func(path string, handler http.HandlerFunc) {
		mux.HandleFunc("POST "+path, s.withJSONDeadline(handler))
	}

	saveScene := saved(s.home.SaveScene)
	post("/api/scenes", saveScene)
	post("/api/scenes/{id}", saveScene)
	post("/api/scenes/{id}/delete", s.act(func(r *http.Request, _ body) error { return s.home.DeleteScene(r.PathValue("id"), who(r)) }))
	post("/api/scenes/{id}/cancel", s.act(func(r *http.Request, _ body) error { return s.home.CancelScene(r.PathValue("id"), who(r)) }))
	post("/api/scenes/{id}/run", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			InMin int `json:"in_min"` // minutes until the arrival; 0 = now
		}
		if readBody(w, r, &b) {
			done(w, s.home.RunScene(r.PathValue("id"), b.InMin, who(r)))
		}
	})

	saveMode := saved(s.home.SaveVacationMode)
	post("/api/vacation/modes", saveMode)
	post("/api/vacation/modes/{id}", saveMode)
	post("/api/vacation/modes/{id}/delete", s.act(func(r *http.Request, _ body) error { return s.home.DeleteVacationMode(r.PathValue("id"), who(r)) }))
	post("/api/vacation/start", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Mode      string `json:"mode"`
			Scene     string `json:"scene"`       // the button for the return, optional
			BackInMin int    `json:"back_in_min"` // minutes until the return, with scene
		}
		if readBody(w, r, &b) {
			done(w, s.home.StartVacation(b.Mode, b.Scene, b.BackInMin, who(r)))
		}
	})
	post("/api/vacation/end", s.act(func(r *http.Request, _ body) error { return s.home.EndVacation(who(r)) }))
}

// saved answers a POST that makes (no id in the path) or changes a T, with its id.
func saved[T hub.Scene | hub.VacationMode](save func(id string, in T, by string) (string, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in T
		if !readBody(w, r, &in) {
			return
		}
		id, err := save(r.PathValue("id"), in, who(r))
		if err != nil {
			done(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
	}
}

func done(w http.ResponseWriter, err error) {
	if err != nil {
		writeError(w, http.StatusConflict, "conflict", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
