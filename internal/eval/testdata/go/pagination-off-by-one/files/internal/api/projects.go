package api

import (
	"encoding/json"
	"net/http"
	"strconv"
)

type Project struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type Store interface {
	Projects() []Project
}

const defaultPerPage = 20

// paginate returns page (1-based) of items, perPage items per page.
func paginate(items []Project, page, perPage int) []Project {
	start := page * perPage
	if start >= len(items) {
		return []Project{}
	}
	end := start + perPage
	return items[start:end]
}

func intParam(r *http.Request, name string, def int) int {
	v, err := strconv.Atoi(r.URL.Query().Get(name))
	if err != nil || v < 1 {
		return def
	}
	return v
}

func ListProjects(s Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		page := intParam(r, "page", 1)
		perPage := intParam(r, "per_page", defaultPerPage)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(paginate(s.Projects(), page, perPage))
	}
}
