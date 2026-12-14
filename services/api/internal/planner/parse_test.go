package planner

import (
	"strings"
	"testing"
	"time"
)

func msk(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Moscow")
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}
	return loc
}

func TestHeuristic(t *testing.T) {
	loc := msk(t)
	// Monday 14 Dec 2026, 19:05 MSK.
	now := time.Date(2026, 12, 14, 19, 5, 0, 0, loc)

	cases := []struct {
		text     string
		wantDue  string
		wantPart string
		wantNil  bool
	}{
		{"записался к стоматологу в среду в 14:00", "2026-12-16T14:00:00+03:00", "стоматолог", false},
		{"позвонить маме завтра", "2026-12-15T10:00:00+03:00", "маме", false},
		{"купить корм сегодня в 20:00", "2026-12-14T20:00:00+03:00", "корм", false},
		{"встреча через 3 дня в 9:30", "2026-12-17T09:30:00+03:00", "встреча", false},
		{"сдать отчёт через неделю", "2026-12-21T10:00:00+03:00", "отчёт", false},
		{"тренировка в 8:00", "2026-12-15T08:00:00+03:00", "тренировка", false},
		{"понедельник в 9:00 созвон", "2026-12-21T09:00:00+03:00", "созвон", false},
		{"просто заметка без даты", "", "просто заметка без даты", true},
	}
	for _, tc := range cases {
		title, due := Heuristic(tc.text, loc, now)
		if tc.wantNil {
			if due != nil {
				t.Errorf("%q: expected no due, got %v", tc.text, due)
			}
			if title != tc.wantPart {
				t.Errorf("%q: title = %q, want %q", tc.text, title, tc.wantPart)
			}
			continue
		}
		if due == nil {
			t.Errorf("%q: expected due %s, got nil", tc.text, tc.wantDue)
			continue
		}
		if got := due.Format(time.RFC3339); got != tc.wantDue {
			t.Errorf("%q: due = %s, want %s", tc.text, got, tc.wantDue)
		}
		if !strings.Contains(strings.ToLower(title), strings.ToLower(tc.wantPart)) {
			t.Errorf("%q: title = %q, want substring %q", tc.text, title, tc.wantPart)
		}
	}
}

func TestExtractLLM(t *testing.T) {
	loc := msk(t)
	now := time.Date(2026, 12, 14, 19, 5, 0, 0, loc)

	title, due, ok := ExtractLLM("```json\n{\"title\": \"Стоматолог\", \"due_at\": \"2026-12-16T14:00:00+03:00\"}\n```", loc, now)
	if !ok || title != "Стоматолог" || due == nil || due.Format(time.RFC3339) != "2026-12-16T14:00:00+03:00" {
		t.Fatalf("unexpected: %q %v %v", title, due, ok)
	}
	title, due, ok = ExtractLLM(`Вот результат: {"title":"Без даты","due_at":""} — готово`, loc, now)
	if !ok || title != "Без даты" || due != nil {
		t.Fatalf("unexpected: %q %v %v", title, due, ok)
	}
	if _, _, ok := ExtractLLM("не json", loc, now); ok {
		t.Fatal("garbage must not parse")
	}
	if _, _, ok := ExtractLLM(`{"title":"x","due_at":"потом"}`, loc, now); ok {
		t.Fatal("invalid due_at must fail")
	}
}
