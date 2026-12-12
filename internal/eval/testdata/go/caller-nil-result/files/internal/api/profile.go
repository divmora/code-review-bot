package api

import (
	"encoding/json"
	"net/http"

	"example.com/app/internal/store"
)

// Profile serves GET /users/{id}.
type Profile struct {
	Users *store.Store
}

func (p *Profile) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u, err := p.Users.FindUser(r.Context(), r.PathValue("id"))
	if err != nil {
		http.Error(w, "user not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"name": u.Name, "email": u.Email})
}
