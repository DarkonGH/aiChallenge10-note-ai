package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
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

	n1, err := st.Create(ctx, "Кофе", "Купить зерна Ethiopia", "быт")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if n1.ID == 0 {
		t.Fatal("expected non-zero id")
	}
	if _, err := st.Create(ctx, "Машина", "Заменить аккумулятор", "авто"); err != nil {
		t.Fatalf("create: %v", err)
	}

	got, err := st.Get(ctx, n1.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Title != "Кофе" || got.Body != "Купить зерна Ethiopia" {
		t.Fatalf("unexpected note: %+v", got)
	}

	all, err := st.List(ctx, "", 10)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("want 2 notes, got %d", len(all))
	}

	found, err := st.List(ctx, "аккумулятор", 10)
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

	n, err := st.Create(ctx, "Черновик", "текст", "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	title := "Готово"
	body := "новый текст"
	updated, err := st.Update(ctx, n.ID, &title, &body, nil)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.Title != title || updated.Body != body {
		t.Fatalf("unexpected update: %+v", updated)
	}
	if !updated.UpdatedAt.After(n.UpdatedAt) && !updated.UpdatedAt.Equal(n.UpdatedAt) {
		t.Fatal("updated_at must not move backwards")
	}

	if err := st.Delete(ctx, n.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := st.Get(ctx, n.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if err := st.Delete(ctx, n.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: want ErrNotFound, got %v", err)
	}
	if _, err := st.Update(ctx, 999, &title, nil, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing: want ErrNotFound, got %v", err)
	}
}
