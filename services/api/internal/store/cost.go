package store

import (
	"context"
	"fmt"
	"time"
)

// ModelCostSince returns the total estimated model spend from since (inclusive).
func (s *Store) ModelCostSince(ctx context.Context, since time.Time) (float64, error) {
	var cost float64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(cost_usd), 0) FROM model_calls WHERE created_at >= ?`,
		since.UTC().UnixMilli(),
	).Scan(&cost); err != nil {
		return 0, fmt.Errorf("sum model cost: %w", err)
	}
	return cost, nil
}
