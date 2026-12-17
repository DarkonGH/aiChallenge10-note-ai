package store

import (
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"math"
	"time"
)

// NoteChunk is one embedded fragment of a note.
type NoteChunk struct {
	ID         int64
	UserID     int64
	NoteID     int64
	ChunkIndex int
	Text       string
	Embedding  []float32
	Model      string
	Dim        int
	CreatedAt  time.Time
}

// ChunkInput is a new fragment to store for a note.
type ChunkInput struct {
	Text      string
	Embedding []float32
	Model     string
}

// ReplaceNoteChunks atomically replaces all chunks of a note for every model
// with the given fragments (including their model name).
func (s *Store) ReplaceNoteChunks(ctx context.Context, userID, noteID int64, chunks []ChunkInput) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin chunks tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM note_chunks WHERE user_id = ? AND note_id = ?`, userID, noteID); err != nil {
		return fmt.Errorf("delete note chunks: %w", err)
	}
	now := time.Now().UTC().UnixMilli()
	for i, c := range chunks {
		dim := len(c.Embedding)
		if dim == 0 {
			return fmt.Errorf("empty embedding for chunk %d", i)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO note_chunks (user_id, note_id, chunk_index, text, embedding, model, dim, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			userID, noteID, i, c.Text, encodeVector(c.Embedding), c.Model, dim, now,
		); err != nil {
			return fmt.Errorf("insert note chunk: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit chunks: %w", err)
	}
	return nil
}

// DeleteNoteChunks removes all embedded fragments of a note owned by the user.
func (s *Store) DeleteNoteChunks(ctx context.Context, userID, noteID int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM note_chunks WHERE user_id = ? AND note_id = ?`, userID, noteID); err != nil {
		return fmt.Errorf("delete note chunks: %w", err)
	}
	return nil
}

// ListNoteChunks returns the user's chunks for the given embedding model.
func (s *Store) ListNoteChunks(ctx context.Context, userID int64, model string) ([]NoteChunk, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, user_id, note_id, chunk_index, text, embedding, model, dim, created_at
		 FROM note_chunks WHERE user_id = ? AND model = ? ORDER BY note_id, chunk_index`, userID, model)
	if err != nil {
		return nil, fmt.Errorf("list note chunks: %w", err)
	}
	defer rows.Close()
	var out []NoteChunk
	for rows.Next() {
		var (
			c         NoteChunk
			blob      []byte
			createdAt int64
		)
		if err := rows.Scan(&c.ID, &c.UserID, &c.NoteID, &c.ChunkIndex, &c.Text, &blob, &c.Model, &c.Dim, &createdAt); err != nil {
			return nil, fmt.Errorf("scan note chunk: %w", err)
		}
		vec, err := decodeVector(blob)
		if err != nil {
			return nil, fmt.Errorf("decode note chunk %d: %w", c.ID, err)
		}
		c.Embedding = vec
		c.CreatedAt = time.UnixMilli(createdAt).UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}

// CountNoteChunks returns how many chunks a note has for a given model.
func (s *Store) CountNoteChunks(ctx context.Context, userID, noteID int64, model string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM note_chunks WHERE user_id = ? AND note_id = ? AND model = ?`, userID, noteID, model).Scan(&n)
	if err != nil && err != sql.ErrNoRows {
		return 0, fmt.Errorf("count note chunks: %w", err)
	}
	return n, nil
}

func encodeVector(vec []float32) []byte {
	buf := make([]byte, len(vec)*4)
	for i, v := range vec {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(v))
	}
	return buf
}

func decodeVector(buf []byte) ([]float32, error) {
	if len(buf)%4 != 0 {
		return nil, fmt.Errorf("invalid vector length %d", len(buf))
	}
	out := make([]float32, len(buf)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(buf[i*4:]))
	}
	return out, nil
}
