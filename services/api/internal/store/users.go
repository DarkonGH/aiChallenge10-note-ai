package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// User is an account. The password hash and token hash never leave the store
// through JSON.
type User struct {
	ID        int64     `json:"id"`
	Handle    string    `json:"handle"`
	CreatedAt time.Time `json:"created_at"`
}

// UserAuth is the credential record used during login.
type UserAuth struct {
	User
	PasswordHash string
}

// CreateUser inserts a new account and returns it.
func (s *Store) CreateUser(ctx context.Context, handle, passwordHash string) (User, error) {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO users (handle, password_hash, created_at) VALUES (?, ?, ?)`,
		handle, passwordHash, now.UnixMilli(),
	)
	if err != nil {
		if isUniqueErr(err) {
			return User{}, ErrUserExists
		}
		return User{}, fmt.Errorf("insert user: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return User{}, fmt.Errorf("last insert id: %w", err)
	}
	return User{ID: id, Handle: handle, CreatedAt: now}, nil
}

// GetUserByHandle returns the user with its password hash.
func (s *Store) GetUserByHandle(ctx context.Context, handle string) (UserAuth, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, handle, password_hash, created_at FROM users WHERE handle = ?`, handle)
	var (
		u       UserAuth
		created int64
	)
	err := row.Scan(&u.ID, &u.Handle, &u.PasswordHash, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return UserAuth{}, ErrNotFound
	}
	if err != nil {
		return UserAuth{}, fmt.Errorf("get user: %w", err)
	}
	u.CreatedAt = time.UnixMilli(created).UTC()
	return u, nil
}

// GetUserByID returns the user with the given id.
func (s *Store) GetUserByID(ctx context.Context, id int64) (User, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id, handle, created_at FROM users WHERE id = ?`, id)
	var (
		u       User
		created int64
	)
	err := row.Scan(&u.ID, &u.Handle, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("get user: %w", err)
	}
	u.CreatedAt = time.UnixMilli(created).UTC()
	return u, nil
}

// SetUserToken stores the hash of the user's current session token.
func (s *Store) SetUserToken(ctx context.Context, userID int64, tokenHash string) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE users SET token_hash = ? WHERE id = ?`, tokenHash, userID); err != nil {
		return fmt.Errorf("set user token: %w", err)
	}
	return nil
}

// UserByTokenHash returns the user owning the session with the given token hash.
func (s *Store) UserByTokenHash(ctx context.Context, tokenHash string) (User, error) {
	if tokenHash == "" {
		return User{}, ErrNotFound
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT id, handle, created_at FROM users WHERE token_hash = ?`, tokenHash)
	var (
		u       User
		created int64
	)
	err := row.Scan(&u.ID, &u.Handle, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("get user by token: %w", err)
	}
	u.CreatedAt = time.UnixMilli(created).UTC()
	return u, nil
}

// CountUsers returns the number of registered accounts.
func (s *Store) CountUsers(ctx context.Context) (int, error) {
	row := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`)
	var n int
	if err := row.Scan(&n); err != nil {
		return 0, fmt.Errorf("count users: %w", err)
	}
	return n, nil
}
