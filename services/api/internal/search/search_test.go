package search

import (
	"testing"
	"time"

	"noteai/internal/store"
)

func note(id int64, title, body string, age time.Duration) store.Note {
	ts := time.Now().UTC().Add(-age)
	return store.Note{ID: id, Title: title, Body: body, UpdatedAt: ts}
}

func TestRankPrefersTitle(t *testing.T) {
	notes := []store.Note{
		note(1, "Отпуск", "Планы на июль, билеты и отель", 30*24*time.Hour),
		note(2, "Работа", "Про отпуск коллеги и график", 30*24*time.Hour),
	}
	got := Rank(notes, "отпуск", 5)
	if len(got) != 2 {
		t.Fatalf("want 2 results, got %d", len(got))
	}
	if got[0].Note.ID != 1 {
		t.Fatalf("title match must rank first, got note %d", got[0].Note.ID)
	}
}

func TestRankSkipsUnrelated(t *testing.T) {
	notes := []store.Note{
		note(1, "Кофе", "Зерна Ethiopia", time.Hour),
		note(2, "Авто", "Аккумулятор 14.8 В", time.Hour),
	}
	got := Rank(notes, "аккумулятор", 5)
	if len(got) != 1 || got[0].Note.ID != 2 {
		t.Fatalf("unexpected ranking: %+v", got)
	}
}

func TestRankEmptyQueryReturnsRecent(t *testing.T) {
	notes := []store.Note{
		note(1, "Старое", "", 48*time.Hour),
		note(2, "Новое", "", time.Hour),
	}
	got := Rank(notes, "   ", 1)
	if len(got) != 1 || got[0].Note.ID != 2 {
		t.Fatalf("want newest note, got %+v", got)
	}
}

func TestTokens(t *testing.T) {
	got := Tokens("Где я записал про аккумулятор 14.8В?")
	want := []string{"где", "записал", "про", "аккумулятор", "14", "8в"}
	if len(got) != len(want) {
		t.Fatalf("want %v, got %v", want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("want %v, got %v", want, got)
		}
	}
}
