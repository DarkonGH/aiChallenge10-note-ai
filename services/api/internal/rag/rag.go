// Package rag turns notes into embedded chunks and retrieves relevant
// fragments for the agent (retrieval-augmented generation).
package rag

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"time"

	"noteai/internal/agent"
	"noteai/internal/embeddings"
	"noteai/internal/metrics"
	"noteai/internal/search"
	"noteai/internal/store"
	"noteai/internal/telemetry"
)

const (
	maxChunkRunes = 900
	overlapRunes  = 100
	maxSnippet    = 500
)

// Service indexes notes with embeddings and searches their fragments.
type Service struct {
	store   *store.Store
	embed   *embeddings.Client
	model   string
	logger  *slog.Logger
	Metrics *metrics.Metrics
}

// New builds a RAG service for the given embedding model.
func New(st *store.Store, embed *embeddings.Client, model string, logger *slog.Logger) *Service {
	return &Service{store: st, embed: embed, model: model, logger: logger}
}

// Model returns the embedding model used for new chunks.
func (s *Service) Model() string { return s.model }

// IndexNote (re)builds all chunks and embeddings of a note.
func (s *Service) IndexNote(ctx context.Context, userID int64, note store.Note) (err error) {
	defer func() {
		s.Metrics.ObserveRAGIndex(err)
	}()
	return s.indexNote(ctx, userID, note)
}

func (s *Service) indexNote(ctx context.Context, userID int64, note store.Note) error {
	ctx = telemetry.WithKind(ctx, "embedding_index")
	texts := ChunkNote(note)
	if len(texts) == 0 {
		return s.store.ReplaceNoteChunks(ctx, userID, note.ID, nil)
	}
	vectors, err := s.embed.Embed(ctx, texts)
	if err != nil {
		return fmt.Errorf("embed note #%d: %w", note.ID, err)
	}
	chunks := make([]store.ChunkInput, len(texts))
	for i, text := range texts {
		chunks[i] = store.ChunkInput{Text: text, Embedding: vectors[i], Model: s.model}
	}
	return s.store.ReplaceNoteChunks(ctx, userID, note.ID, chunks)
}

// DeleteNote removes all chunks of a note.
func (s *Service) DeleteNote(ctx context.Context, userID, noteID int64) error {
	return s.store.DeleteNoteChunks(ctx, userID, noteID)
}

// SearchNotes embeds the query, lazily indexes missing notes and returns the
// best matching fragments (hybrid of cosine similarity and lexical overlap).
func (s *Service) SearchNotes(ctx context.Context, userID int64, query, tag string, limit int) (matches []agent.NoteMatch, err error) {
	start := time.Now()
	defer func() {
		s.Metrics.ObserveRAGSearch(err, time.Since(start))
	}()
	return s.searchNotes(ctx, userID, query, tag, limit)
}

func (s *Service) searchNotes(ctx context.Context, userID int64, query, tag string, limit int) ([]agent.NoteMatch, error) {
	if limit <= 0 {
		limit = 5
	}
	if limit > 20 {
		limit = 20
	}
	all, err := s.store.All(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("load notes: %w", err)
	}
	notes := make([]store.Note, 0, len(all))
	byID := make(map[int64]store.Note, len(all))
	for _, n := range all {
		if tag != "" && !hasTag(n.Tags, tag) {
			continue
		}
		notes = append(notes, n)
		byID[n.ID] = n
	}
	if len(notes) == 0 {
		return []agent.NoteMatch{}, nil
	}

	query = strings.TrimSpace(query)
	if query == "" {
		return nil, fmt.Errorf("query is required for semantic search")
	}

	chunks, err := s.store.ListNoteChunks(ctx, userID, s.model)
	if err != nil {
		return nil, fmt.Errorf("load chunks: %w", err)
	}
	have := make(map[int64]bool)
	for _, c := range chunks {
		if _, ok := byID[c.NoteID]; ok {
			have[c.NoteID] = true
		}
	}
	indexedAny := false
	for _, n := range notes {
		if have[n.ID] {
			continue
		}
		if err := s.IndexNote(ctx, userID, n); err != nil {
			return nil, err
		}
		indexedAny = true
	}
	if indexedAny {
		chunks, err = s.store.ListNoteChunks(ctx, userID, s.model)
		if err != nil {
			return nil, fmt.Errorf("reload chunks: %w", err)
		}
	}

	vecs, err := s.embed.Embed(telemetry.WithKind(ctx, "embedding_query"), []string{query})
	if err != nil {
		return nil, fmt.Errorf("embed query: %w", err)
	}
	qvec := vecs[0]
	qTokens := uniqueTokens(query)

	type best struct {
		match   agent.NoteMatch
		updated time.Time
	}
	found := map[int64]best{}
	for _, c := range chunks {
		note, ok := byID[c.NoteID]
		if !ok || len(c.Embedding) != len(qvec) {
			continue
		}
		sem := cosine(qvec, c.Embedding)
		lex := lexicalOverlap(qTokens, strings.ToLower(c.Text))
		score := 0.8*sem + 0.2*lex
		if cur, ok := found[note.ID]; !ok || score > cur.match.Score {
			found[note.ID] = best{
				match: agent.NoteMatch{
					NoteID:     note.ID,
					Title:      note.Title,
					Tags:       note.Tags,
					Snippet:    truncateRunes(strings.TrimSpace(c.Text), maxSnippet),
					Score:      math.Round(score*10000) / 10000,
					ChunkIndex: c.ChunkIndex,
				},
				updated: note.UpdatedAt,
			}
		}
	}
	matches := make([]agent.NoteMatch, 0, len(found))
	for _, b := range found {
		matches = append(matches, b.match)
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].Score != matches[j].Score {
			return matches[i].Score > matches[j].Score
		}
		return matches[i].NoteID < matches[j].NoteID
	})
	if len(matches) > limit {
		matches = matches[:limit]
	}
	return matches, nil
}

// ChunkNote splits a note into overlapping fragments of at most maxChunkRunes
// runes. Every fragment is prefixed with the title and tags so its embedding
// keeps the note context.
func ChunkNote(note store.Note) []string {
	var header strings.Builder
	if t := strings.TrimSpace(note.Title); t != "" {
		header.WriteString("Заголовок: " + t + "\n")
	}
	if tags := strings.TrimSpace(note.Tags); tags != "" {
		header.WriteString("Теги: " + tags + "\n")
	}
	body := strings.TrimSpace(note.Body)
	if body == "" {
		h := strings.TrimSpace(header.String())
		if h == "" {
			return nil
		}
		return []string{h}
	}
	var parts []string
	var cur string
	flush := func() {
		if strings.TrimSpace(cur) != "" {
			parts = append(parts, strings.TrimSpace(cur))
		}
		cur = ""
	}
	for _, para := range strings.Split(body, "\n\n") {
		para = strings.TrimSpace(para)
		if para == "" {
			continue
		}
		if len([]rune(para)) > maxChunkRunes {
			flush()
			parts = append(parts, splitRunes(para, maxChunkRunes, overlapRunes)...)
			continue
		}
		if cur == "" {
			cur = para
			continue
		}
		if len([]rune(cur))+2+len([]rune(para)) <= maxChunkRunes {
			cur += "\n\n" + para
		} else {
			flush()
			cur = para
		}
	}
	flush()
	if len(parts) == 0 {
		parts = []string{body}
	}
	h := header.String()
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = h + p
	}
	return out
}

func splitRunes(text string, maxLen, overlap int) []string {
	runes := []rune(text)
	if len(runes) <= maxLen {
		return []string{text}
	}
	step := maxLen - overlap
	if step <= 0 {
		step = maxLen
	}
	var out []string
	for start := 0; start < len(runes); start += step {
		end := start + maxLen
		if end > len(runes) {
			end = len(runes)
		}
		out = append(out, string(runes[start:end]))
		if end == len(runes) {
			break
		}
	}
	return out
}

func cosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		na += x * x
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

func uniqueTokens(query string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, t := range search.Tokens(query) {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

func lexicalOverlap(tokens []string, haystack string) float64 {
	if len(tokens) == 0 {
		return 0
	}
	matched := 0
	for _, t := range tokens {
		if strings.Contains(haystack, t) {
			matched++
		}
	}
	return float64(matched) / float64(len(tokens))
}

func hasTag(raw, want string) bool {
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' }) {
		if strings.EqualFold(strings.TrimSpace(part), want) {
			return true
		}
	}
	return false
}

func truncateRunes(text string, max int) string {
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[:max]) + "…"
}
