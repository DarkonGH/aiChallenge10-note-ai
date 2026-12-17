package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"noteai/internal/store"
)

type noteInput struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Tags  string `json:"tags"`
}

func (a *API) listNotes(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	notes, err := a.store.List(r.Context(), userIDFrom(r.Context()), q, limit)
	if err != nil {
		a.log.Error("list notes", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot list notes")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"notes": notes})
}

func (a *API) createNote(w http.ResponseWriter, r *http.Request) {
	var in noteInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	in.Title = strings.TrimSpace(in.Title)
	in.Body = strings.TrimSpace(in.Body)
	in.Tags = strings.TrimSpace(in.Tags)
	if in.Title == "" && in.Body == "" {
		writeErr(w, http.StatusBadRequest, "title or body is required")
		return
	}
	note, err := a.store.Create(r.Context(), userIDFrom(r.Context()), in.Title, in.Body, in.Tags)
	if err != nil {
		a.log.Error("create note", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot create note")
		return
	}
	a.indexNote(r.Context(), userIDFrom(r.Context()), note)
	writeJSON(w, http.StatusCreated, note)
}

func (a *API) getNote(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	note, err := a.store.Get(r.Context(), userIDFrom(r.Context()), id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "note not found")
		return
	}
	if err != nil {
		a.log.Error("get note", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot get note")
		return
	}
	writeJSON(w, http.StatusOK, note)
}

func (a *API) updateNote(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	var in struct {
		Title *string `json:"title"`
		Body  *string `json:"body"`
		Tags  *string `json:"tags"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	note, err := a.store.Update(r.Context(), userIDFrom(r.Context()), id, in.Title, in.Body, in.Tags)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "note not found")
		return
	}
	if err != nil {
		a.log.Error("update note", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot update note")
		return
	}
	a.indexNote(r.Context(), userIDFrom(r.Context()), note)
	writeJSON(w, http.StatusOK, note)
}

func (a *API) deleteNote(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	err = a.store.Delete(r.Context(), userIDFrom(r.Context()), id)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "note not found")
		return
	}
	if err != nil {
		a.log.Error("delete note", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot delete note")
		return
	}
	if a.rag != nil {
		if err := a.rag.DeleteNote(r.Context(), userIDFrom(r.Context()), id); err != nil {
			a.log.Warn("delete note chunks", "note", id, "err", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) indexNote(ctx context.Context, userID int64, note store.Note) {
	if a.rag == nil {
		return
	}
	if err := a.rag.IndexNote(ctx, userID, note); err != nil {
		a.log.Warn("index note for rag", "note", note.ID, "err", err)
		// Do not keep stale chunks: the next search will retry indexing.
		_ = a.rag.DeleteNote(ctx, userID, note.ID)
	}
}
