package api

import "net/http"

// registerConsole mounts web/console at /console/ when ConsoleDir is set.
// Static files go through the same auth middleware as /api/*.
func (s *Server) registerConsole(m *http.ServeMux) {
	if s.deps.ConsoleDir == "" {
		return
	}
	files := http.StripPrefix("/console/", http.FileServer(http.Dir(s.deps.ConsoleDir)))
	m.Handle("GET /console/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		files.ServeHTTP(w, r)
	}))
}
