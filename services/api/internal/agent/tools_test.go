package agent

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"noteai/internal/store"
)

func newStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "notes.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestReadOnlyTools(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	loc := time.UTC

	if _, err := st.Create(ctx, 1, "Аккумулятор", "Плотность 1.27", "авто"); err != nil {
		t.Fatalf("create note: %v", err)
	}
	if _, err := st.Create(ctx, 1, "Йога", "Коврик 3500 рублей", "здоровье"); err != nil {
		t.Fatalf("create note: %v", err)
	}
	if _, err := st.Create(ctx, 2, "Чужая", "не видна", "авто"); err != nil {
		t.Fatalf("create foreign note: %v", err)
	}
	if _, err := st.CreatePlan(ctx, 1, "Стоматолог", now.Add(24*time.Hour)); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	if _, err := st.CreatePlan(ctx, 1, "Старое", now.Add(-48*time.Hour)); err != nil {
		t.Fatalf("create plan: %v", err)
	}

	out, err := Execute(ctx, st, 1, loc, now, SearchNotes, `{"query":"аккум","tag":"авто"}`)
	if err != nil {
		t.Fatalf("search_notes: %v", err)
	}
	res := out.(map[string]any)
	if res["count"] != 1 {
		t.Fatalf("want 1 found note, got %+v", res)
	}

	out, err = Execute(ctx, st, 1, loc, now, Count, `{"entity":"notes","tag":"здоровье"}`)
	if err != nil || out.(map[string]any)["count"] != 1 {
		t.Fatalf("count notes: %v %+v", err, out)
	}
	out, err = Execute(ctx, st, 1, loc, now, Count, `{"entity":"plans","status":"upcoming"}`)
	if err != nil || out.(map[string]any)["count"] != 1 {
		t.Fatalf("count plans: %v %+v", err, out)
	}
	out, err = Execute(ctx, st, 1, loc, now, ListPlans, `{"from":"2026-12-17T00:00:00Z","to":"2026-12-18T00:00:00Z"}`)
	if err != nil || out.(map[string]any)["count"] != 1 {
		t.Fatalf("list plans: %v %+v", err, out)
	}
	// Foreign notes are not reachable.
	if _, err := Execute(ctx, st, 1, loc, now, GetNote, `{"id":3}`); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("foreign get_note must fail: %v", err)
	}
}

func TestMutatingTools(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	loc := time.UTC

	out, err := Execute(ctx, st, 1, loc, now, CreateNote, `{"title":"Новая","body":"Текст","tags":"тест"}`)
	if err != nil {
		t.Fatalf("create_note: %v", err)
	}
	note := out.(store.Note)
	if note.ID == 0 || note.Title != "Новая" {
		t.Fatalf("unexpected note: %+v", note)
	}
	if _, err := Execute(ctx, st, 1, loc, now, UpdateNote, `{"id":`+itoa(note.ID)+`,"title":"Обновлённая"}`); err != nil {
		t.Fatalf("update_note: %v", err)
	}
	updated, err := st.Get(ctx, 1, note.ID)
	if err != nil || updated.Title != "Обновлённая" {
		t.Fatalf("update not saved: %v %+v", err, updated)
	}
	if IsMutating(CreateNote) != true || IsMutating(SearchNotes) != false {
		t.Fatalf("mutating flags are wrong")
	}
	if s := Summarize(DeleteNote, `{"id":5}`); !strings.Contains(s, "#5") {
		t.Fatalf("unexpected summary %q", s)
	}

	out, err = Execute(ctx, st, 1, loc, now, CreatePlan, `{"title":"Звонок","due_at":"2026-12-17T09:30:00Z"}`)
	if err != nil {
		t.Fatalf("create_plan: %v", err)
	}
	plan := out.(store.Plan)
	if plan.Title != "Звонок" || plan.DueAt.Hour() != 9 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if _, err := Execute(ctx, st, 1, loc, now, DeletePlan, `{"id":`+itoa(plan.ID)+`}`); err != nil {
		t.Fatalf("delete_plan: %v", err)
	}
	if _, err := Execute(ctx, st, 1, loc, now, DeleteNote, `{"id":`+itoa(note.ID)+`}`); err != nil {
		t.Fatalf("delete_note: %v", err)
	}
	if _, err := Execute(ctx, st, 1, loc, now, ListPlans, `{}`); err != nil {
		t.Fatalf("list after delete: %v", err)
	}
}

func itoa(v int64) string {
	return strconv.FormatInt(v, 10)
}
