package api

import "context"

type customerKey struct{}

// CustomerID is the signed-in customer, set by the session middleware.
func CustomerID(ctx context.Context) string {
	id, _ := ctx.Value(customerKey{}).(string)
	return id
}
