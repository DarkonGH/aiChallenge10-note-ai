package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Plan is a scheduled item belonging to a user.
type Plan struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	DueAt     time.Time `json:"due_at"`
	Done      bool      `json:"done"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

const planColumns = `id, title, due_at, done, created_at, updated_at`

// CreatePlan inserts a new plan for the user.
func (s *Store) CreatePlan(ctx context.Context, userID int64, title string, dueAt time.Time) (Plan, error) {
	now := time.Now().UTC()
	due := dueAt.UTC()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO plans (user_id, title, due_at, done, created_at, updated_at) VALUES (?, ?, ?, 0, ?, ?)`,
		userID, title, due.UnixMilli(), now.UnixMilli(), now.UnixMilli(),
	)
	if err != nil {
		return Plan{}, fmt.Errorf("insert plan: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Plan{}, fmt.Errorf("last insert id: %w", err)
	}
	return Plan{ID: id, Title: title, DueAt: due, CreatedAt: now, UpdatedAt: now}, nil
}

// GetPlan returns one plan owned by the user.
func (s *Store) GetPlan(ctx context.Context, userID, id int64) (Plan, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+planColumns+` FROM plans WHERE id = ? AND user_id = ?`, id, userID)
	p, err := scanPlan(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Plan{}, ErrNotFound
	}
	if err != nil {
		return Plan{}, fmt.Errorf("get plan: %w", err)
	}
	return p, nil
}

// ListPlans returns the user's plans ordered by due time. Optional from/to
// bounds filter on due_at (from inclusive, to exclusive).
func (s *Store) ListPlans(ctx context.Context, userID int64, from, to *time.Time) ([]Plan, error) {
	query := `SELECT ` + planColumns + ` FROM plans WHERE user_id = ?`
	args := []any{userID}
	if from != nil {
		query += ` AND due_at >= ?`
		args = append(args, from.UTC().UnixMilli())
	}
	if to != nil {
		query += ` AND due_at < ?`
		args = append(args, to.UTC().UnixMilli())
	}
	query += ` ORDER BY due_at ASC, id ASC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list plans: %w", err)
	}
	defer rows.Close()

	plans := make([]Plan, 0, 8)
	for rows.Next() {
		p, err := scanPlan(rows)
		if err != nil {
			return nil, fmt.Errorf("scan plan: %w", err)
		}
		plans = append(plans, p)
	}
	return plans, rows.Err()
}

// UpdatePlan changes the provided fields of the user's plan and returns it.
func (s *Store) UpdatePlan(ctx context.Context, userID, id int64, title *string, dueAt *time.Time, done *bool) (Plan, error) {
	cur, err := s.GetPlan(ctx, userID, id)
	if err != nil {
		return Plan{}, err
	}
	if title != nil {
		cur.Title = strings.TrimSpace(*title)
	}
	if dueAt != nil {
		cur.DueAt = dueAt.UTC()
	}
	if done != nil {
		cur.Done = *done
	}
	cur.UpdatedAt = time.Now().UTC()
	if _, err := s.db.ExecContext(ctx,
		`UPDATE plans SET title = ?, due_at = ?, done = ?, updated_at = ? WHERE id = ? AND user_id = ?`,
		cur.Title, cur.DueAt.UnixMilli(), boolToInt(cur.Done), cur.UpdatedAt.UnixMilli(), id, userID,
	); err != nil {
		return Plan{}, fmt.Errorf("update plan: %w", err)
	}
	return cur, nil
}

// DeletePlan removes the user's plan by id.
func (s *Store) DeletePlan(ctx context.Context, userID, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM plans WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return fmt.Errorf("delete plan: %w", err)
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

func scanPlan(row scanner) (Plan, error) {
	var (
		p               Plan
		due             int64
		done            int
		created, update int64
	)
	if err := row.Scan(&p.ID, &p.Title, &due, &done, &created, &update); err != nil {
		return Plan{}, err
	}
	p.DueAt = time.UnixMilli(due).UTC()
	p.Done = done != 0
	p.CreatedAt = time.UnixMilli(created).UTC()
	p.UpdatedAt = time.UnixMilli(update).UTC()
	return p, nil
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
