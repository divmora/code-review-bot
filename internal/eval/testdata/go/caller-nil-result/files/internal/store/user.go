package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// User is an account.
type User struct {
	ID    string
	Name  string
	Email string
}

// Store reads users.
type Store struct {
	DB *sql.DB
}

// FindUser loads a user by ID. A missing user is not an error: it returns
// nil, nil so callers can treat "not found" as a normal case.
func (s *Store) FindUser(ctx context.Context, id string) (*User, error) {
	u := &User{ID: id}
	err := s.DB.QueryRowContext(ctx, `SELECT name, email FROM users WHERE id = $1`, id).Scan(&u.Name, &u.Email)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find user %s: %w", id, err)
	}
	return u, nil
}
