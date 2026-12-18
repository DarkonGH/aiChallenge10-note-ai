// Package store keeps users, personal notes and plans in SQLite.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a record does not exist.
var ErrNotFound = errors.New("not found")

// ErrUserExists is returned when a handle is already taken.
var ErrUserExists = errors.New("user already exists")

// Note is a single personal note.
type Note struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Tags      string    `json:"tags"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Store is a SQLite-backed repository.
type Store struct {
	db *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS users (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	handle        TEXT NOT NULL UNIQUE,
	password_hash TEXT NOT NULL,
	token_hash    TEXT NOT NULL DEFAULT '',
	created_at    INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_users_token ON users(token_hash) WHERE token_hash != '';
CREATE TABLE IF NOT EXISTS notes (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id    INTEGER NOT NULL DEFAULT 0,
	title      TEXT NOT NULL DEFAULT '',
	body       TEXT NOT NULL DEFAULT '',
	tags       TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_notes_updated ON notes(updated_at DESC);
CREATE TABLE IF NOT EXISTS plans (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id    INTEGER NOT NULL,
	title      TEXT NOT NULL,
	due_at     INTEGER NOT NULL,
	done       INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_plans_user_due ON plans(user_id, due_at);
CREATE TABLE IF NOT EXISTS pending_actions (
	id         TEXT PRIMARY KEY,
	user_id    INTEGER NOT NULL,
	conversation_id INTEGER NOT NULL DEFAULT 0,
	tool       TEXT NOT NULL,
	arguments  TEXT NOT NULL,
	summary    TEXT NOT NULL,
	call_id    TEXT NOT NULL,
	messages   TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	used       INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_pending_actions_user ON pending_actions(user_id);
CREATE TABLE IF NOT EXISTS note_chunks (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id     INTEGER NOT NULL,
	note_id     INTEGER NOT NULL,
	chunk_index INTEGER NOT NULL,
	text        TEXT NOT NULL,
	embedding   BLOB NOT NULL,
	model       TEXT NOT NULL,
	dim         INTEGER NOT NULL,
	created_at  INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_note_chunks_user_model ON note_chunks(user_id, model);
CREATE INDEX IF NOT EXISTS idx_note_chunks_note ON note_chunks(note_id);
CREATE TABLE IF NOT EXISTS model_calls (
	id                INTEGER PRIMARY KEY AUTOINCREMENT,
	run_id            TEXT NOT NULL DEFAULT '',
	kind              TEXT NOT NULL,
	model             TEXT NOT NULL,
	prompt_tokens     INTEGER NOT NULL DEFAULT 0,
	completion_tokens INTEGER NOT NULL DEFAULT 0,
	total_tokens      INTEGER NOT NULL DEFAULT 0,
	estimated         INTEGER NOT NULL DEFAULT 0,
	cost_usd          REAL NOT NULL DEFAULT 0,
	duration_ms       INTEGER NOT NULL DEFAULT 0,
	outcome           TEXT NOT NULL,
	error_type        TEXT NOT NULL DEFAULT '',
	attempts          INTEGER NOT NULL DEFAULT 1,
	created_at        INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_model_calls_created ON model_calls(created_at DESC);
CREATE TABLE IF NOT EXISTS tool_calls (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	run_id     TEXT NOT NULL DEFAULT '',
	tool       TEXT NOT NULL,
	outcome    TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tool_calls_created ON tool_calls(created_at DESC);
CREATE TABLE IF NOT EXISTS conversations (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id    INTEGER NOT NULL,
	title      TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_conversations_user_updated ON conversations(user_id, updated_at DESC);
CREATE TABLE IF NOT EXISTS conversation_messages (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	conversation_id INTEGER NOT NULL,
	user_id         INTEGER NOT NULL,
	role            TEXT NOT NULL,
	content         TEXT NOT NULL DEFAULT '',
	tool_calls      TEXT NOT NULL DEFAULT '',
	tool_call_id    TEXT NOT NULL DEFAULT '',
	created_at      INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_conversation_messages_conv ON conversation_messages(conversation_id, id);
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
	if err := migrateNotes(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := migratePendingActions(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// migratePendingActions adds conversation_id to databases created before Ask
// AI dialogs were persisted.
func migratePendingActions(db *sql.DB) error {
	rows, err := db.QueryContext(context.Background(), `PRAGMA table_info(pending_actions)`)
	if err != nil {
		return fmt.Errorf("pending_actions columns: %w", err)
	}
	hasColumn := false
	for rows.Next() {
		var (
			cid       int
			name      string
			ctype     string
			notnull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dfltValue, &pk); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan pending_actions columns: %w", err)
		}
		if name == "conversation_id" {
			hasColumn = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if hasColumn {
		return nil
	}
	if _, err := db.ExecContext(context.Background(),
		`ALTER TABLE pending_actions ADD COLUMN conversation_id INTEGER NOT NULL DEFAULT 0`); err != nil {
		return fmt.Errorf("add pending_actions.conversation_id: %w", err)
	}
	return nil
}

// migrateNotes adds the user_id column to databases created before multi-user
// support. Old notes get user_id = 0 and are claimed by the first registered
// user (see ClaimOrphanNotes).
func migrateNotes(db *sql.DB) error {
	rows, err := db.QueryContext(context.Background(), `PRAGMA table_info(notes)`)
	if err != nil {
		return fmt.Errorf("notes columns: %w", err)
	}
	defer rows.Close()
	hasUser := false
	for rows.Next() {
		var (
			cid       int
			name      string
			ctype     string
			notnull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dfltValue, &pk); err != nil {
			return fmt.Errorf("scan notes columns: %w", err)
		}
		if name == "user_id" {
			hasUser = true
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if hasUser {
		return nil
	}
	if _, err := db.ExecContext(context.Background(),
		`ALTER TABLE notes ADD COLUMN user_id INTEGER NOT NULL DEFAULT 0`); err != nil {
		return fmt.Errorf("add notes.user_id: %w", err)
	}
	return nil
}

// Close releases the database handle.
func (s *Store) Close() error { return s.db.Close() }

// Create inserts a new note for the user and returns it with the assigned id
// and timestamps.
func (s *Store) Create(ctx context.Context, userID int64, title, body, tags string) (Note, error) {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO notes (user_id, title, body, tags, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		userID, title, body, tags, now.UnixMilli(), now.UnixMilli(),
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

// Get returns one note by id owned by the user.
func (s *Store) Get(ctx context.Context, userID, id int64) (Note, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, title, body, tags, created_at, updated_at FROM notes WHERE id = ? AND user_id = ?`, id, userID)
	n, err := scanNote(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Note{}, ErrNotFound
	}
	if err != nil {
		return Note{}, fmt.Errorf("get note: %w", err)
	}
	return n, nil
}

// List returns the user's notes ordered by last update, optionally filtered by
// a substring.
func (s *Store) List(ctx context.Context, userID int64, query string, limit int) ([]Note, error) {
	if limit <= 0 {
		limit = 100
	}
	var (
		rows *sql.Rows
		err  error
	)
	if query == "" {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, title, body, tags, created_at, updated_at FROM notes
			 WHERE user_id = ? ORDER BY updated_at DESC LIMIT ?`, userID, limit)
	} else {
		like := "%" + query + "%"
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, title, body, tags, created_at, updated_at FROM notes
			 WHERE user_id = ? AND (title LIKE ? OR body LIKE ? OR tags LIKE ?)
			 ORDER BY updated_at DESC LIMIT ?`, userID, like, like, like, limit)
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

// All returns every note of the user, newest first. It is used by the search
// index.
func (s *Store) All(ctx context.Context, userID int64) ([]Note, error) {
	return s.List(ctx, userID, "", 100000)
}

// Update changes the provided fields of the user's note and returns it.
func (s *Store) Update(ctx context.Context, userID, id int64, title, body, tags *string) (Note, error) {
	cur, err := s.Get(ctx, userID, id)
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
		`UPDATE notes SET title = ?, body = ?, tags = ?, updated_at = ? WHERE id = ? AND user_id = ?`,
		cur.Title, cur.Body, cur.Tags, cur.UpdatedAt.UnixMilli(), id, userID,
	); err != nil {
		return Note{}, fmt.Errorf("update note: %w", err)
	}
	return cur, nil
}

// Delete removes the user's note by id.
func (s *Store) Delete(ctx context.Context, userID, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM notes WHERE id = ? AND user_id = ?`, id, userID)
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

// ClaimOrphanNotes assigns notes created before multi-user support (user_id 0)
// to the first registered user. Returns the number of migrated notes.
func (s *Store) ClaimOrphanNotes(ctx context.Context, userID int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE notes SET user_id = ? WHERE user_id = 0`, userID)
	if err != nil {
		return 0, fmt.Errorf("claim orphan notes: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("rows affected: %w", err)
	}
	return n, nil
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

func isUniqueErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}
