package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// ErrActionExpired is returned when a pending action was already used or its
// confirmation window has passed.
var ErrActionExpired = errors.New("action expired")

// PendingAction is a mutating tool call waiting for the user's confirmation.
type PendingAction struct {
	ID             string
	UserID         int64
	ConversationID int64
	Tool           string
	Arguments      string
	Summary        string
	CallID         string
	Messages       string
	CreatedAt      time.Time
	ExpiresAt      time.Time
	Used           bool
}

// CreatePendingAction stores a mutating tool call together with the
// conversation state needed to resume the agent after confirmation.
func (s *Store) CreatePendingAction(ctx context.Context, userID, conversationID int64, tool, arguments, summary, callID, messages string, ttl time.Duration) (PendingAction, error) {
	id, err := randomID()
	if err != nil {
		return PendingAction{}, err
	}
	now := time.Now().UTC()
	expires := now.Add(ttl)
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO pending_actions (id, user_id, conversation_id, tool, arguments, summary, call_id, messages, created_at, expires_at, used)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`,
		id, userID, conversationID, tool, arguments, summary, callID, messages, now.UnixMilli(), expires.UnixMilli(),
	); err != nil {
		return PendingAction{}, fmt.Errorf("insert pending action: %w", err)
	}
	return PendingAction{
		ID:             id,
		UserID:         userID,
		ConversationID: conversationID,
		Tool:           tool,
		Arguments:      arguments,
		Summary:        summary,
		CallID:         callID,
		Messages:       messages,
		CreatedAt:      now,
		ExpiresAt:      expires,
	}, nil
}

// TakePendingAction atomically consumes an action owned by the user. It
// returns ErrNotFound for missing or foreign actions and ErrActionExpired for
// actions that were already used or have expired.
func (s *Store) TakePendingAction(ctx context.Context, userID int64, id string, now time.Time) (PendingAction, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PendingAction{}, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var (
		action           PendingAction
		created, expires int64
		used             int
	)
	err = tx.QueryRowContext(ctx,
		`SELECT id, user_id, conversation_id, tool, arguments, summary, call_id, messages, created_at, expires_at, used
		 FROM pending_actions WHERE id = ? AND user_id = ?`, id, userID,
	).Scan(&action.ID, &action.UserID, &action.ConversationID, &action.Tool, &action.Arguments, &action.Summary, &action.CallID, &action.Messages, &created, &expires, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return PendingAction{}, ErrNotFound
	}
	if err != nil {
		return PendingAction{}, fmt.Errorf("get pending action: %w", err)
	}
	action.CreatedAt = time.UnixMilli(created).UTC()
	action.ExpiresAt = time.UnixMilli(expires).UTC()
	action.Used = used != 0
	if action.Used || !now.Before(action.ExpiresAt) {
		return PendingAction{}, ErrActionExpired
	}
	res, err := tx.ExecContext(ctx, `UPDATE pending_actions SET used = 1 WHERE id = ? AND user_id = ? AND used = 0`, id, userID)
	if err != nil {
		return PendingAction{}, fmt.Errorf("consume pending action: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return PendingAction{}, ErrActionExpired
	}
	if err := tx.Commit(); err != nil {
		return PendingAction{}, fmt.Errorf("commit: %w", err)
	}
	return action, nil
}

func randomID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("random id: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// CountActivePendingActions returns the number of unused, non-expired actions
// waiting for confirmation.
func (s *Store) CountActivePendingActions(ctx context.Context, now time.Time) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pending_actions WHERE used = 0 AND expires_at > ?`,
		now.UTC().UnixMilli(),
	).Scan(&n); err != nil {
		return 0, fmt.Errorf("count pending actions: %w", err)
	}
	return n, nil
}
