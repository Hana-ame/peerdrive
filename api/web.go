package api

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"strings"

	"github.com/Hana-ame/peerdrive/core"
)

const webLoginMaxAge = 7 * 24 * 60 * 60 // 7 days

// buildHandler keeps the existing /api/* surface behind authMiddleware while
// serving the management web at / without requiring auth. The web UI needs to
// load before the browser has a token so it can show a login form; every API
// call and every legacy /console/* request still goes through authMiddleware.
func (s *Server) buildHandler() http.Handler {
	protected := s.authMiddleware(s.mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == "/api" || strings.HasPrefix(p, "/api/") || p == "/console" || strings.HasPrefix(p, "/console/") {
			protected.ServeHTTP(w, r)
			return
		}
		s.serveWeb(w, r)
	})
}

func (s *Server) isRequestAuthed(r *http.Request) bool {
	if s.Token == "" {
		return isLoopbackRemote(r.RemoteAddr)
	}
	got, _ := requestToken(r)
	return got != "" && tokenEqual(got, s.Token)
}

// consoleFS returns the embedded console assets when provided, falling back to
// the optional ConsoleDir used by tests and local development.
func (s *Server) consoleFS() fs.FS {
	if s.deps.ConsoleFS != nil {
		return s.deps.ConsoleFS
	}
	if s.deps.ConsoleDir != "" {
		return os.DirFS(s.deps.ConsoleDir)
	}
	return nil
}

func (s *Server) serveWeb(w http.ResponseWriter, r *http.Request) {
	// Keep the tokenless mode loopback-only even for the login page.
	if s.Token == "" && !isLoopbackRemote(r.RemoteAddr) {
		writeErrorCode(w, http.StatusForbidden, core.ErrUnauthorized, "non-loopback access requires admin token")
		return
	}

	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/__web/session":
		writeJSON(w, http.StatusOK, map[string]bool{
			"protected":     s.Token != "",
			"authenticated": s.isRequestAuthed(r),
		})
		return
	case r.Method == http.MethodPost && r.URL.Path == "/__web/login":
		s.handleWebLogin(w, r)
		return
	case r.Method == http.MethodPost && r.URL.Path == "/__web/logout":
		clearAdminCookie(w)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeErrorCode(w, http.StatusMethodNotAllowed, core.ErrBadRequest, "method not allowed")
		return
	}
	console := s.consoleFS()
	if console == nil {
		writeErrorCode(w, http.StatusNotFound, core.ErrNotFound, "management web not available: console assets not embedded")
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	withConsoleGzip(http.FileServer(http.FS(console))).ServeHTTP(w, r)
}

func (s *Server) handleWebLogin(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	var body struct {
		Token string `json:"token"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody))
	if err := dec.Decode(&body); err != nil {
		writeErrorCode(w, http.StatusBadRequest, core.ErrBadRequest, "invalid json body")
		return
	}
	if s.Token == "" {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	if !tokenEqual(body.Token, s.Token) {
		writeErrorCode(w, http.StatusUnauthorized, core.ErrUnauthorized, "invalid admin token")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     tokenCookie,
		Value:    s.Token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   webLoginMaxAge,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func clearAdminCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     tokenCookie,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
}
