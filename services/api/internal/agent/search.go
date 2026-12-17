package agent

import "context"

// NoteMatch is a RAG fragment returned by the semantic search tool.
type NoteMatch struct {
	NoteID     int64   `json:"note_id"`
	Title      string  `json:"title"`
	Tags       string  `json:"tags,omitempty"`
	Snippet    string  `json:"snippet"`
	Score      float64 `json:"score"`
	ChunkIndex int     `json:"chunk_index"`
}

// Searcher retrieves the most relevant note fragments for a query.
type Searcher interface {
	SearchNotes(ctx context.Context, userID int64, query, tag string, limit int) ([]NoteMatch, error)
}
