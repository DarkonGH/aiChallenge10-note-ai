package rag

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"noteai/internal/embeddings"
	"noteai/internal/store"
)

func vectorFor(text string) []float32 {
	low := strings.ToLower(text)
	switch {
	case strings.Contains(low, "казан") || strings.Contains(low, "поезд") || strings.Contains(low, "отел") || strings.Contains(low, "ночлег"):
		return []float32{1, 0, 0}
	case strings.Contains(low, "ремонт") || strings.Contains(low, "розетк") || strings.Contains(low, "плитк"):
		return []float32{0, 1, 0}
	default:
		return []float32{0, 0, 1}
	}
}

func fakeEmbeddingServer(t *testing.T, fail bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail {
			http.Error(w, `{"error":{"message":"upstream is down"}}`, http.StatusBadGateway)
			return
		}
		var req struct {
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		data := make([]map[string]any, len(req.Input))
		for i, in := range req.Input {
			data[i] = map[string]any{"index": i, "embedding": vectorFor(in)}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
}

func newRAG(t *testing.T, srv *httptest.Server) (*Service, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "notes.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	embed := embeddings.New(srv.URL, "", "bge-m3", 5*time.Second)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return New(st, embed, "bge-m3", logger), st
}

func TestChunkNote(t *testing.T) {
	note := store.Note{Title: "Поездка в Казань", Tags: "поездка", Body: "Первый абзац.\n\nВторой абзац."}
	chunks := ChunkNote(note)
	if len(chunks) != 1 {
		t.Fatalf("want 1 chunk, got %d", len(chunks))
	}
	if !strings.Contains(chunks[0], "Заголовок: Поездка в Казань") || !strings.Contains(chunks[0], "Второй абзац.") {
		t.Fatalf("unexpected chunk: %q", chunks[0])
	}

	var paras []string
	for i := 0; i < 4; i++ {
		paras = append(paras, strings.Repeat("длинный текст ", 60))
	}
	chunks = ChunkNote(store.Note{Title: "Ремонт", Body: strings.Join(paras, "\n\n")})
	if len(chunks) < 2 {
		t.Fatalf("long note must split into multiple chunks, got %d", len(chunks))
	}
	for _, c := range chunks {
		if !strings.HasPrefix(c, "Заголовок: Ремонт\n") {
			t.Fatalf("chunk lost header: %q", c[:40])
		}
		if len([]rune(c)) > maxChunkRunes+60 {
			t.Fatalf("chunk too long: %d", len([]rune(c)))
		}
	}
}

func TestIndexAndSemanticSearch(t *testing.T) {
	srv := fakeEmbeddingServer(t, false)
	defer srv.Close()
	svc, st := newRAG(t, srv)
	ctx := context.Background()

	caz, err := st.Create(ctx, 1, "Поездка в Казань: билеты", "Ласточка отправляется в 07:40 с Московского вокзала.", "поездка")
	if err != nil {
		t.Fatalf("create note: %v", err)
	}
	rem, err := st.Create(ctx, 1, "Ремонт: электрика", "Розетки на кухне делает мастер Сергей.", "ремонт")
	if err != nil {
		t.Fatalf("create note: %v", err)
	}
	if _, err := st.Create(ctx, 2, "Чужая Казань", "Казань отель поезд", "поездка"); err != nil {
		t.Fatalf("create foreign note: %v", err)
	}
	if err := svc.IndexNote(ctx, 1, caz); err != nil {
		t.Fatalf("index caz: %v", err)
	}
	if err := svc.IndexNote(ctx, 1, rem); err != nil {
		t.Fatalf("index rem: %v", err)
	}

	// Vector matching is semantic: the query has no word "поезд" in common with
	// the note text except the semantic embedding, and foreign notes are hidden.
	matches, err := svc.SearchNotes(ctx, 1, "во сколько у меня поезд?", "", 5)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(matches) == 0 || matches[0].NoteID != caz.ID {
		t.Fatalf("expected caz note first, got %+v", matches)
	}
	if !strings.Contains(matches[0].Snippet, "07:40") || matches[0].Score <= 0 {
		t.Fatalf("unexpected match: %+v", matches[0])
	}
	for _, m := range matches {
		if m.NoteID == 3 {
			t.Fatalf("foreign note leaked into search: %+v", m)
		}
	}

	// Tag filter and lazy indexing of a note that was never indexed.
	extra, err := st.Create(ctx, 1, "Плитка в ванной", "Выбрать светлую плитку.", "ремонт")
	if err != nil {
		t.Fatalf("create extra: %v", err)
	}
	matches, err = svc.SearchNotes(ctx, 1, "плитка", "ремонт", 5)
	if err != nil {
		t.Fatalf("search by tag: %v", err)
	}
	if len(matches) == 0 || matches[0].NoteID != extra.ID {
		t.Fatalf("expected lazily indexed note first, got %+v", matches)
	}
	for _, m := range matches {
		if m.Tags != "ремонт" {
			t.Fatalf("tag filter violated: %+v", m)
		}
	}
}

func TestReindexAndFailureScenarios(t *testing.T) {
	srv := fakeEmbeddingServer(t, false)
	defer srv.Close()
	svc, st := newRAG(t, srv)
	ctx := context.Background()
	note, _ := st.Create(ctx, 1, "Поездка в Казань", "Отель «Волга»", "поездка")
	if err := svc.IndexNote(ctx, 1, note); err != nil {
		t.Fatalf("index: %v", err)
	}
	n, _ := st.CountNoteChunks(ctx, 1, note.ID, "bge-m3")
	if n != 1 {
		t.Fatalf("want 1 chunk, got %d", n)
	}

	// Updating the text and reindexing replaces old chunks (semantic vector changes from train to repair).
	newBody := "Ремонт: розетки на кухне."
	updated, err := st.Update(ctx, 1, note.ID, nil, &newBody, nil)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if err := svc.IndexNote(ctx, 1, updated); err != nil {
		t.Fatalf("reindex: %v", err)
	}
	chunks, _ := st.ListNoteChunks(ctx, 1, "bge-m3")
	if len(chunks) != 1 || !strings.Contains(chunks[0].Text, "Ремонт") {
		t.Fatalf("stale chunks after reindex: %+v", chunks)
	}
	matches, err := svc.SearchNotes(ctx, 1, "что с розетками?", "", 5)
	if err != nil || len(matches) == 0 || matches[0].NoteID != note.ID {
		t.Fatalf("search after reindex: %v %+v", err, matches)
	}

	// Embedding outage surfaces as an error instead of silently returning nothing.
	failSrv := fakeEmbeddingServer(t, true)
	defer failSrv.Close()
	badEmbed := embeddings.New(failSrv.URL, "", "bge-m3", 5*time.Second)
	bad := New(st, badEmbed, "bge-m3", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := bad.SearchNotes(ctx, 1, "что с розетками?", "", 5); err == nil {
		t.Fatalf("expected embedding outage error")
	}
	// An empty query is rejected: RAG search must not mask an embedding outage.
	if _, err := bad.SearchNotes(ctx, 1, "", "", 5); err == nil {
		t.Fatalf("empty query must be rejected")
	}
}

func TestDeleteRemovesChunks(t *testing.T) {
	srv := fakeEmbeddingServer(t, false)
	defer srv.Close()
	svc, st := newRAG(t, srv)
	ctx := context.Background()
	note, _ := st.Create(ctx, 1, "Заметка", "Текст", "")
	if err := svc.IndexNote(ctx, 1, note); err != nil {
		t.Fatalf("index: %v", err)
	}
	if err := svc.DeleteNote(ctx, 1, note.ID); err != nil {
		t.Fatalf("delete chunks: %v", err)
	}
	chunks, _ := st.ListNoteChunks(ctx, 1, "bge-m3")
	if len(chunks) != 0 {
		t.Fatalf("chunks must be deleted, got %d", len(chunks))
	}
}
