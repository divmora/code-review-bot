package api

import (
	"encoding/json"
	"net/http"

	"example.com/billing/internal/store"
)

// Invoices serves a customer's invoices.
type Invoices struct {
	Store *store.Store
}

// Get returns one invoice: GET /invoices/{id}.
func (h *Invoices) Get(w http.ResponseWriter, r *http.Request) {
	inv, err := h.Store.Invoice(r.Context(), r.PathValue("id"))
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(inv)
}
