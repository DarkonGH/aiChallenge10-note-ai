// Package search ranks notes against a free-text question.
package search

import (
	"sort"
	"strings"
	"time"
	"unicode"

	"noteai/internal/store"
)

// Result is a ranked note.
type Result struct {
	Note  store.Note
	Score float64
}

// Rank returns up to limit notes ordered by relevance to the query.
// Scoring is intentionally simple: term frequency in title, tags and body,
// with a small recency bonus. Good enough for a personal notebook.
func Rank(notes []store.Note, query string, limit int) []Result {
	terms := Tokens(query)
	if len(terms) == 0 {
		return recent(notes, limit)
	}

	ranked := make([]Result, 0, len(notes))
	now := time.Now().UTC()
	for _, n := range notes {
		title := strings.ToLower(n.Title)
		tags := strings.ToLower(n.Tags)
		body := strings.ToLower(n.Body)

		var score float64
		for _, t := range terms {
			score += 3 * float64(strings.Count(title, t))
			score += 2 * float64(strings.Count(tags, t))
			score += float64(strings.Count(body, t))
		}
		if score == 0 {
			continue
		}
		// Notes updated recently are slightly more relevant.
		age := now.Sub(n.UpdatedAt)
		switch {
		case age < 24*time.Hour:
			score += 0.5
		case age < 7*24*time.Hour:
			score += 0.25
		}
		ranked = append(ranked, Result{Note: n, Score: score})
	}

	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].Score != ranked[j].Score {
			return ranked[i].Score > ranked[j].Score
		}
		return ranked[i].Note.UpdatedAt.After(ranked[j].Note.UpdatedAt)
	})
	if limit > 0 && len(ranked) > limit {
		ranked = ranked[:limit]
	}
	return ranked
}

func recent(notes []store.Note, limit int) []Result {
	sorted := make([]store.Note, len(notes))
	copy(sorted, notes)
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].UpdatedAt.After(sorted[j].UpdatedAt)
	})
	if limit > 0 && len(sorted) > limit {
		sorted = sorted[:limit]
	}
	out := make([]Result, len(sorted))
	for i, n := range sorted {
		out[i] = Result{Note: n}
	}
	return out
}

// Tokens splits text into lowercase words of at least two letters/digits.
func Tokens(s string) []string {
	fields := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if len([]rune(f)) >= 2 {
			out = append(out, f)
		}
	}
	return out
}
