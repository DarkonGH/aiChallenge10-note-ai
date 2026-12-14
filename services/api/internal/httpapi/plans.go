package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"noteai/internal/store"
)

type planInput struct {
	Title string `json:"title"`
	DueAt string `json:"due_at"`
	Done  *bool  `json:"done"`
}

func (a *API) listPlans(w http.ResponseWriter, r *http.Request) {
	var from, to *time.Time
	if v := strings.TrimSpace(r.URL.Query().Get("from")); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "from must be RFC3339")
			return
		}
		from = &t
	}
	if v := strings.TrimSpace(r.URL.Query().Get("to")); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "to must be RFC3339")
			return
		}
		to = &t
	}
	plans, err := a.store.ListPlans(r.Context(), userIDFrom(r.Context()), from, to)
	if err != nil {
		a.log.Error("list plans", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot list plans")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"plans": plans})
}

func (a *API) createPlan(w http.ResponseWriter, r *http.Request) {
	var in planInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" {
		writeErr(w, http.StatusBadRequest, "title is required")
		return
	}
	due, err := time.Parse(time.RFC3339, strings.TrimSpace(in.DueAt))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "due_at must be RFC3339")
		return
	}
	plan, err := a.store.CreatePlan(r.Context(), userIDFrom(r.Context()), in.Title, due)
	if err != nil {
		a.log.Error("create plan", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot create plan")
		return
	}
	if in.Done != nil && *in.Done {
		if updated, err := a.store.UpdatePlan(r.Context(), userIDFrom(r.Context()), plan.ID, nil, nil, in.Done); err == nil {
			plan = updated
		}
	}
	writeJSON(w, http.StatusCreated, plan)
}

func (a *API) getPlan(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	plan, err := a.store.GetPlan(r.Context(), userIDFrom(r.Context()), id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "plan not found")
		return
	}
	if err != nil {
		a.log.Error("get plan", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot get plan")
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (a *API) updatePlan(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	var in struct {
		Title *string `json:"title"`
		DueAt *string `json:"due_at"`
		Done  *bool   `json:"done"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if in.Title != nil {
		trimmed := strings.TrimSpace(*in.Title)
		if trimmed == "" {
			writeErr(w, http.StatusBadRequest, "title cannot be empty")
			return
		}
		in.Title = &trimmed
	}
	var due *time.Time
	if in.DueAt != nil {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(*in.DueAt))
		if err != nil {
			writeErr(w, http.StatusBadRequest, "due_at must be RFC3339")
			return
		}
		due = &t
	}
	plan, err := a.store.UpdatePlan(r.Context(), userIDFrom(r.Context()), id, in.Title, due, in.Done)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "plan not found")
		return
	}
	if err != nil {
		a.log.Error("update plan", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot update plan")
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (a *API) deletePlan(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	err = a.store.DeletePlan(r.Context(), userIDFrom(r.Context()), id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "plan not found")
		return
	}
	if err != nil {
		a.log.Error("delete plan", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot delete plan")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
