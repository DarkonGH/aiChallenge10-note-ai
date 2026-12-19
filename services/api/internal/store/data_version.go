package store

import (
	"context"
	"fmt"
)

// UserDataVersion returns a compact fingerprint of a user's notes and plans.
// It changes on any create/update/delete and is used to invalidate answer
// caches when the underlying data changes.
func (s *Store) UserDataVersion(ctx context.Context, userID int64) (string, error) {
	var notesCount, notesUpdated, plansCount, plansUpdated int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(updated_at), 0) FROM notes WHERE user_id = ?`, userID,
	).Scan(&notesCount, &notesUpdated); err != nil {
		return "", fmt.Errorf("notes data version: %w", err)
	}
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(updated_at), 0) FROM plans WHERE user_id = ?`, userID,
	).Scan(&plansCount, &plansUpdated); err != nil {
		return "", fmt.Errorf("plans data version: %w", err)
	}
	return fmt.Sprintf("n%d.%d.p%d.%d", notesCount, notesUpdated, plansCount, plansUpdated), nil
}
