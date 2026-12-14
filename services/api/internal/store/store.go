// Package store keeps personal notes in SQLite.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a note does not exist.
var ErrNotFound = errors.New("note not found")

// Note is a single personal note.
type Note struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Tags      string    `json:"tags"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Store is a SQLite-backed note repository.
type Store struct {
	db *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS notes (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	title      TEXT NOT NULL DEFAULT '',
	body       TEXT NOT NULL DEFAULT '',
	tags       TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_notes_updated ON notes(updated_at DESC);
`

// Open opens (and initialises) the database at path.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(context.Background(), "PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("pragmas: %w", err)
	}
	if _, err := db.ExecContext(context.Background(), schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	return &Store{db: db}, nil
}

// Close releases the database handle.
func (s *Store) Close() error { return s.db.Close() }

// Create inserts a new note and returns it with the assigned id and timestamps.
func (s *Store) Create(ctx context.Context, title, body, tags string) (Note, error) {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO notes (title, body, tags, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
		title, body, tags, now.UnixMilli(), now.UnixMilli(),
	)
	if err != nil {
		return Note{}, fmt.Errorf("insert note: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Note{}, fmt.Errorf("last insert id: %w", err)
	}
	return Note{ID: id, Title: title, Body: body, Tags: tags, CreatedAt: now, UpdatedAt: now}, nil
}

// Get returns one note by id.
func (s *Store) Get(ctx context.Context, id int64) (Note, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, title, body, tags, created_at, updated_at FROM notes WHERE id = ?`, id)
	n, err := scanNote(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Note{}, ErrNotFound
	}
	if err != nil {
		return Note{}, fmt.Errorf("get note: %w", err)
	}
	return n, nil
}

// List returns notes ordered by last update, optionally filtered by a substring.
func (s *Store) List(ctx context.Context, query string, limit int) ([]Note, error) {
	if limit <= 0 {
		limit = 100
	}
	var (
		rows *sql.Rows
		err  error
	)
	if query == "" {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, title, body, tags, created_at, updated_at FROM notes ORDER BY updated_at DESC LIMIT ?`, limit)
	} else {
		like := "%" + query + "%"
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, title, body, tags, created_at, updated_at FROM notes
			 WHERE title LIKE ? OR body LIKE ? OR tags LIKE ?
			 ORDER BY updated_at DESC LIMIT ?`, like, like, like, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("list notes: %w", err)
	}
	defer rows.Close()

	notes := make([]Note, 0, 8)
	for rows.Next() {
		n, err := scanNote(rows)
		if err != nil {
			return nil, fmt.Errorf("scan note: %w", err)
		}
		notes = append(notes, n)
	}
	return notes, rows.Err()
}

// All returns every note, newest first. It is used by the search index.
func (s *Store) All(ctx context.Context) ([]Note, error) {
	return s.List(ctx, "", 100000)
}

// Update changes the provided fields of a note and returns the updated note.
func (s *Store) Update(ctx context.Context, id int64, title, body, tags *string) (Note, error) {
	cur, err := s.Get(ctx, id)
	if err != nil {
		return Note{}, err
	}
	if title != nil {
		cur.Title = *title
	}
	if body != nil {
		cur.Body = *body
	}
	if tags != nil {
		cur.Tags = *tags
	}
	cur.UpdatedAt = time.Now().UTC()
	if _, err := s.db.ExecContext(ctx,
		`UPDATE notes SET title = ?, body = ?, tags = ?, updated_at = ? WHERE id = ?`,
		cur.Title, cur.Body, cur.Tags, cur.UpdatedAt.UnixMilli(), id,
	); err != nil {
		return Note{}, fmt.Errorf("update note: %w", err)
	}
	return cur, nil
}

// Delete removes a note by id.
func (s *Store) Delete(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM notes WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete note: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanNote(row scanner) (Note, error) {
	var (
		n       Note
		created int64
		updated int64
	)
	if err := row.Scan(&n.ID, &n.Title, &n.Body, &n.Tags, &created, &updated); err != nil {
		return Note{}, err
	}
	n.CreatedAt = time.UnixMilli(created).UTC()
	n.UpdatedAt = time.UnixMilli(updated).UTC()
	return n, nil
}
