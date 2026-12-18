package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Conversation is a persistent Ask AI dialog owned by a user.
type Conversation struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ConversationMessage is one stored message of an Ask AI dialog. ToolCalls is
// a JSON array of llm.ToolCall values and is non-empty only for assistant
// messages that call tools.
type ConversationMessage struct {
	ID             int64     `json:"-"`
	ConversationID int64     `json:"-"`
	Role           string    `json:"role"`
	Content        string    `json:"content"`
	ToolCalls      string    `json:"-"`
	ToolCallID     string    `json:"-"`
	CreatedAt      time.Time `json:"created_at"`
}

// CreateConversation starts a new dialog for the user.
func (s *Store) CreateConversation(ctx context.Context, userID int64, title string) (Conversation, error) {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO conversations (user_id, title, created_at, updated_at) VALUES (?, ?, ?, ?)`,
		userID, title, now.UnixMilli(), now.UnixMilli(),
	)
	if err != nil {
		return Conversation{}, fmt.Errorf("insert conversation: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Conversation{}, fmt.Errorf("last insert id: %w", err)
	}
	return Conversation{ID: id, Title: title, CreatedAt: now, UpdatedAt: now}, nil
}

// GetConversation returns a dialog owned by the user.
func (s *Store) GetConversation(ctx context.Context, userID, id int64) (Conversation, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, title, created_at, updated_at FROM conversations WHERE id = ? AND user_id = ?`,
		id, userID,
	)
	c, err := scanConversation(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Conversation{}, ErrNotFound
	}
	if err != nil {
		return Conversation{}, fmt.Errorf("get conversation: %w", err)
	}
	return c, nil
}

// ListConversations returns the user's dialogs, most recently updated first.
func (s *Store) ListConversations(ctx context.Context, userID int64, limit int) ([]Conversation, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, title, created_at, updated_at FROM conversations
		 WHERE user_id = ? ORDER BY updated_at DESC, id DESC LIMIT ?`,
		userID, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("list conversations: %w", err)
	}
	defer rows.Close()
	out := make([]Conversation, 0, 8)
	for rows.Next() {
		c, err := scanConversation(rows)
		if err != nil {
			return nil, fmt.Errorf("scan conversation: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeleteConversation removes a dialog and all its messages.
func (s *Store) DeleteConversation(ctx context.Context, userID, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM conversation_messages WHERE conversation_id = ? AND user_id = ?`,
		id, userID,
	); err != nil {
		return fmt.Errorf("delete conversation messages: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM conversations WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return fmt.Errorf("delete conversation: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// AppendConversationMessage stores one message and bumps the dialog's updated_at.
func (s *Store) AppendConversationMessage(ctx context.Context, userID, conversationID int64, role, content, toolCalls, toolCallID string) (ConversationMessage, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ConversationMessage{}, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var exists int
	if err := tx.QueryRowContext(ctx,
		`SELECT 1 FROM conversations WHERE id = ? AND user_id = ?`, conversationID, userID,
	).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
		return ConversationMessage{}, ErrNotFound
	} else if err != nil {
		return ConversationMessage{}, fmt.Errorf("check conversation: %w", err)
	}
	now := time.Now().UTC()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO conversation_messages
		 (conversation_id, user_id, role, content, tool_calls, tool_call_id, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		conversationID, userID, role, content, toolCalls, toolCallID, now.UnixMilli(),
	)
	if err != nil {
		return ConversationMessage{}, fmt.Errorf("insert conversation message: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE conversations SET updated_at = ? WHERE id = ? AND user_id = ?`,
		now.UnixMilli(), conversationID, userID,
	); err != nil {
		return ConversationMessage{}, fmt.Errorf("touch conversation: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return ConversationMessage{}, fmt.Errorf("last insert id: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ConversationMessage{}, fmt.Errorf("commit: %w", err)
	}
	return ConversationMessage{
		ID:             id,
		ConversationID: conversationID,
		Role:           role,
		Content:        content,
		ToolCalls:      toolCalls,
		ToolCallID:     toolCallID,
		CreatedAt:      now,
	}, nil
}

// LastConversationMessages returns up to limit newest messages of the dialog in
// chronological order.
func (s *Store) LastConversationMessages(ctx context.Context, userID, conversationID int64, limit int) ([]ConversationMessage, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, conversation_id, role, content, tool_calls, tool_call_id, created_at FROM (
		   SELECT id, conversation_id, role, content, tool_calls, tool_call_id, created_at
		   FROM conversation_messages
		   WHERE conversation_id = ? AND user_id = ?
		   ORDER BY id DESC LIMIT ?
		 ) ORDER BY id ASC`,
		conversationID, userID, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("list conversation messages: %w", err)
	}
	defer rows.Close()
	out := make([]ConversationMessage, 0, limit)
	for rows.Next() {
		var (
			m       ConversationMessage
			created int64
		)
		if err := rows.Scan(&m.ID, &m.ConversationID, &m.Role, &m.Content, &m.ToolCalls, &m.ToolCallID, &created); err != nil {
			return nil, fmt.Errorf("scan conversation message: %w", err)
		}
		m.CreatedAt = time.UnixMilli(created).UTC()
		out = append(out, m)
	}
	return out, rows.Err()
}

// CancelConversationPendingActions invalidates all unused confirmations of the
// dialog, so a new question cannot execute an obsolete action later.
func (s *Store) CancelConversationPendingActions(ctx context.Context, userID, conversationID int64) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE pending_actions SET used = 1 WHERE user_id = ? AND conversation_id = ? AND used = 0`,
		userID, conversationID,
	); err != nil {
		return fmt.Errorf("cancel conversation pending actions: %w", err)
	}
	return nil
}

func scanConversation(row scanner) (Conversation, error) {
	var (
		c       Conversation
		created int64
		updated int64
	)
	if err := row.Scan(&c.ID, &c.Title, &created, &updated); err != nil {
		return Conversation{}, err
	}
	c.CreatedAt = time.UnixMilli(created).UTC()
	c.UpdatedAt = time.UnixMilli(updated).UTC()
	return c, nil
}
