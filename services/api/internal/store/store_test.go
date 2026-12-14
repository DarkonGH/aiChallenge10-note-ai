package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "notes.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestCreateListGet(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	n1, err := st.Create(ctx, 1, "Кофе", "Купить зерна Ethiopia", "быт")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if n1.ID == 0 {
		t.Fatal("expected non-zero id")
	}
	if _, err := st.Create(ctx, 1, "Машина", "Заменить аккумулятор", "авто"); err != nil {
		t.Fatalf("create: %v", err)
	}

	got, err := st.Get(ctx, 1, n1.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Title != "Кофе" || got.Body != "Купить зерна Ethiopia" {
		t.Fatalf("unexpected note: %+v", got)
	}

	all, err := st.List(ctx, 1, "", 10)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("want 2 notes, got %d", len(all))
	}

	found, err := st.List(ctx, 1, "аккумулятор", 10)
	if err != nil {
		t.Fatalf("list filtered: %v", err)
	}
	if len(found) != 1 || found[0].Title != "Машина" {
		t.Fatalf("unexpected filter result: %+v", found)
	}
}

func TestUpdateAndDelete(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	n, err := st.Create(ctx, 1, "Черновик", "текст", "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	title := "Готово"
	body := "новый текст"
	updated, err := st.Update(ctx, 1, n.ID, &title, &body, nil)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.Title != title || updated.Body != body {
		t.Fatalf("unexpected update: %+v", updated)
	}
	if !updated.UpdatedAt.After(n.UpdatedAt) && !updated.UpdatedAt.Equal(n.UpdatedAt) {
		t.Fatal("updated_at must not move backwards")
	}

	if err := st.Delete(ctx, 1, n.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := st.Get(ctx, 1, n.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if err := st.Delete(ctx, 1, n.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: want ErrNotFound, got %v", err)
	}
	if _, err := st.Update(ctx, 1, 999, &title, nil, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing: want ErrNotFound, got %v", err)
	}
}

func TestNotesAreIsolatedPerUser(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	n, err := st.Create(ctx, 1, "Личное", "секрет", "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := st.Get(ctx, 2, n.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other user must not see the note, got %v", err)
	}
	if err := st.Delete(ctx, 2, n.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other user must not delete the note, got %v", err)
	}
	other, err := st.List(ctx, 2, "", 10)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(other) != 0 {
		t.Fatalf("other user must have no notes, got %d", len(other))
	}
}

func TestUsersAndTokens(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	u, err := st.CreateUser(ctx, "denis", "hash1")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	if _, err := st.CreateUser(ctx, "denis", "hash2"); !errors.Is(err, ErrUserExists) {
		t.Fatalf("want ErrUserExists, got %v", err)
	}
	got, err := st.GetUserByHandle(ctx, "denis")
	if err != nil || got.PasswordHash != "hash1" || got.ID != u.ID {
		t.Fatalf("get user: %+v %v", got, err)
	}
	if err := st.SetUserToken(ctx, u.ID, "tokenhash1"); err != nil {
		t.Fatalf("set token: %v", err)
	}
	byToken, err := st.UserByTokenHash(ctx, "tokenhash1")
	if err != nil || byToken.Handle != "denis" {
		t.Fatalf("by token: %+v %v", byToken, err)
	}
	if _, err := st.UserByTokenHash(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	// Rotation replaces the old token.
	if err := st.SetUserToken(ctx, u.ID, "tokenhash2"); err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if _, err := st.UserByTokenHash(ctx, "tokenhash1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old token must stop working, got %v", err)
	}
	if n, _ := st.CountUsers(ctx); n != 1 {
		t.Fatalf("want 1 user, got %d", n)
	}
	byID, err := st.GetUserByID(ctx, u.ID)
	if err != nil || byID.Handle != "denis" {
		t.Fatalf("by id: %+v %v", byID, err)
	}
}

func TestClaimOrphanNotesAndMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")

	// Database created before multi-user support: notes without user_id.
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open old: %v", err)
	}
	if _, err := old.ExecContext(ctx, `CREATE TABLE notes (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		title TEXT NOT NULL DEFAULT '', body TEXT NOT NULL DEFAULT '',
		tags TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL)`); err != nil {
		t.Fatalf("old schema: %v", err)
	}
	now := time.Now().UTC().UnixMilli()
	if _, err := old.ExecContext(ctx, `INSERT INTO notes (title, body, created_at, updated_at) VALUES ('Старая', 'текст', ?, ?)`, now, now); err != nil {
		t.Fatalf("old insert: %v", err)
	}
	_ = old.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatalf("open migrated: %v", err)
	}
	defer st.Close()

	user, err := st.CreateUser(ctx, "denis", "hash")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	moved, err := st.ClaimOrphanNotes(ctx, user.ID)
	if err != nil || moved != 1 {
		t.Fatalf("claim: moved=%d err=%v", moved, err)
	}
	notes, err := st.List(ctx, user.ID, "", 10)
	if err != nil || len(notes) != 1 || notes[0].Title != "Старая" {
		t.Fatalf("migrated notes: %+v %v", notes, err)
	}
}

func TestPlansCRUDAndIsolation(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	due := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	p, err := st.CreatePlan(ctx, 1, "Стоматолог", due)
	if err != nil {
		t.Fatalf("create plan: %v", err)
	}
	if p.ID == 0 || p.Done || !p.DueAt.Equal(due) {
		t.Fatalf("unexpected plan: %+v", p)
	}
	second, err := st.CreatePlan(ctx, 1, "Позже", due.Add(24*time.Hour))
	if err != nil {
		t.Fatalf("create plan 2: %v", err)
	}

	all, err := st.ListPlans(ctx, 1, nil, nil)
	if err != nil || len(all) != 2 || all[0].ID != p.ID || all[1].ID != second.ID {
		t.Fatalf("list plans: %+v %v", all, err)
	}
	from := due.Add(-time.Hour)
	to := due.Add(time.Hour)
	windowed, err := st.ListPlans(ctx, 1, &from, &to)
	if err != nil || len(windowed) != 1 {
		t.Fatalf("windowed: %+v %v", windowed, err)
	}

	newTitle := "Стоматолог (перенести)"
	done := true
	newDue := due.Add(2 * time.Hour)
	updated, err := st.UpdatePlan(ctx, 1, p.ID, &newTitle, &newDue, &done)
	if err != nil || updated.Title != newTitle || !updated.Done || !updated.DueAt.Equal(newDue) {
		t.Fatalf("update plan: %+v %v", updated, err)
	}

	// Another user cannot touch the plan.
	if _, err := st.GetPlan(ctx, 2, p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other user get: %v", err)
	}
	if _, err := st.UpdatePlan(ctx, 2, p.ID, &newTitle, nil, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other user update: %v", err)
	}
	if err := st.DeletePlan(ctx, 2, p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other user delete: %v", err)
	}
	if other, err := st.ListPlans(ctx, 2, nil, nil); err != nil || len(other) != 0 {
		t.Fatalf("other user list: %+v %v", other, err)
	}

	if err := st.DeletePlan(ctx, 1, p.ID); err != nil {
		t.Fatalf("delete plan: %v", err)
	}
	if _, err := st.GetPlan(ctx, 1, p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted plan: %v", err)
	}
}
