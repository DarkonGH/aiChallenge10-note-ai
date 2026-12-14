package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"noteai/internal/llm"
	"noteai/internal/search"
	"noteai/internal/store"
)

const systemPrompt = `Ты — ассистент по личным заметкам пользователя.
Отвечай по-русски, кратко и по делу.
Опирайся только на заметки, которые приведены ниже.
Если в заметках нет ответа — честно скажи, что записей по теме нет.
Не выдумывай факты и не ссылайся на заметки, которых нет.`

type askRequest struct {
	Question string  `json:"question"`
	NoteIDs  []int64 `json:"note_ids"`
}

func (a *API) ask(w http.ResponseWriter, r *http.Request) {
	var req askRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.Question = strings.TrimSpace(req.Question)
	if req.Question == "" {
		writeErr(w, http.StatusBadRequest, "question is required")
		return
	}

	notes, err := a.store.All(r.Context())
	if err != nil {
		a.log.Error("load notes for ask", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot load notes")
		return
	}
	if len(req.NoteIDs) > 0 {
		notes = filterNotes(notes, req.NoteIDs)
	}

	ranked := search.Rank(notes, req.Question, a.cfg.ContextNotes)
	contextNotes := make([]store.Note, 0, len(ranked))
	for _, res := range ranked {
		contextNotes = append(contextNotes, res.Note)
	}
	prompt, used := buildPrompt(req.Question, contextNotes, a.cfg.ContextChars)

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming is not supported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	sse := &sseWriter{w: w, f: flusher}
	ids := make([]int64, len(used))
	for i, n := range used {
		ids[i] = n.ID
	}
	if err := sse.send("context", map[string]any{
		"note_ids": ids,
		"notes":    len(used),
		"model":    a.cfg.LLMModel,
	}); err != nil {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), a.cfg.RequestTimeout)
	defer cancel()

	start := time.Now()
	var chars int
	err = a.llm.Stream(ctx, []llm.Message{
		{Role: "system", Content: systemPrompt},
		{Role: "user", Content: prompt},
	}, func(text string) error {
		chars += len([]rune(text))
		return sse.send("delta", map[string]string{"text": text})
	})
	if err != nil {
		_ = sse.send("error", map[string]string{"message": err.Error()})
		return
	}
	_ = sse.send("done", map[string]any{
		"elapsed_ms": time.Since(start).Milliseconds(),
		"chars":      chars,
		"notes":      len(used),
	})
}

// buildPrompt renders the selected notes and the question, capping the
// total size so a long notebook still fits into the model window.
func buildPrompt(question string, notes []store.Note, maxChars int) (string, []store.Note) {
	var b strings.Builder
	b.WriteString("Заметки пользователя:\n\n")
	used := make([]store.Note, 0, len(notes))
	for _, n := range notes {
		var block strings.Builder
		block.WriteString(fmt.Sprintf("[#%d] %s", n.ID, n.UpdatedAt.Format("2006-01-02")))
		if n.Title != "" {
			block.WriteString(" · " + n.Title)
		}
		block.WriteString("\n")
		if n.Tags != "" {
			block.WriteString("Теги: " + n.Tags + "\n")
		}
		block.WriteString(n.Body + "\n\n")

		if maxChars > 0 && b.Len()+block.Len() > maxChars {
			break
		}
		b.WriteString(block.String())
		used = append(used, n)
	}
	if len(used) == 0 {
		b.WriteString("(заметок по теме нет)\n\n")
	}
	b.WriteString("Вопрос пользователя: " + question)
	return b.String(), used
}

func filterNotes(notes []store.Note, ids []int64) []store.Note {
	wanted := make(map[int64]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	out := make([]store.Note, 0, len(ids))
	for _, n := range notes {
		if wanted[n.ID] {
			out = append(out, n)
		}
	}
	return out
}

type sseWriter struct {
	w http.ResponseWriter
	f http.Flusher
}

func (s *sseWriter) send(event string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", event, data); err != nil {
		return err
	}
	s.f.Flush()
	return nil
}
