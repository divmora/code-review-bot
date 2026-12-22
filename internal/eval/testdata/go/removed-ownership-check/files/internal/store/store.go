package store

import (
	"context"
	"database/sql"
)

// Invoice is one bill of one customer.
type Invoice struct {
	ID, CustomerID string
	TotalCents     int64
}

// Store reads invoices of all customers.
type Store struct{ DB *sql.DB }

// Invoice returns the invoice with this id, whichever customer it belongs to.
func (s *Store) Invoice(ctx context.Context, id string) (*Invoice, error) {
	inv := &Invoice{}
	err := s.DB.QueryRowContext(ctx, `SELECT id, customer_id, total_cents FROM invoices WHERE id = $1`, id).
		Scan(&inv.ID, &inv.CustomerID, &inv.TotalCents)
	if err != nil {
		return nil, err
	}
	return inv, nil
}
