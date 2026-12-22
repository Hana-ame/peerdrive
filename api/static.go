package api

import "net/http"

// registerConsole keeps legacy /console/ links working: the UI now lives at /.
// The legacy path still goes through authMiddleware (because buildHandler
// routes /console/* there), then redirects to the root management web.
func (s *Server) registerConsole(m *http.ServeMux) {
	if s.deps.ConsoleDir == "" {
		return
	}
	redirect := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := "/"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusMovedPermanently)
	})
	m.Handle("GET /console", redirect)
	m.Handle("GET /console/", redirect)
}
