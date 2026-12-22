package api

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestWebSessionAndLoginFlow(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<h1>web ui</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	const loop = "127.0.0.1:40030"
	s := New(Deps{ConsoleDir: dir, Token: "s3cret"})
	h := s.Handler()

	// Unauthenticated UI loads; session reports protected + unauthenticated.
	rec := doJSON(t, h, http.MethodGet, "/", "", loop, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "web ui") {
		t.Fatalf("GET / = %d %q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/__web/session", "", loop, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("session status = %d", rec.Code)
	}
	var sess struct {
		Protected     bool `json:"protected"`
		Authenticated bool `json:"authenticated"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sess); err != nil {
		t.Fatal(err)
	}
	if !sess.Protected || sess.Authenticated {
		t.Fatalf("session = %+v, want protected=true authenticated=false", sess)
	}

	// Wrong token rejected.
	rec = doJSON(t, h, http.MethodPost, "/__web/login", `{"token":"wrong"}`, loop, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong login status = %d, want 401", rec.Code)
	}

	// Right token plants the pd_admin HttpOnly cookie.
	rec = doJSON(t, h, http.MethodPost, "/__web/login", `{"token":"s3cret"}`, loop, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == tokenCookie && c.Value == "s3cret" {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("login did not set pd_admin cookie")
	}
	if !cookie.HttpOnly {
		t.Fatal("pd_admin cookie is not HttpOnly")
	}

	// Cookie authenticates API and session.
	req := httptest.NewRequest(http.MethodGet, "/api/node", nil)
	req.RemoteAddr = loop
	req.AddCookie(cookie)
	apiRec := httptest.NewRecorder()
	h.ServeHTTP(apiRec, req)
	if apiRec.Code != http.StatusOK {
		t.Fatalf("cookie api status = %d, want 200", apiRec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/__web/session", nil)
	req.RemoteAddr = loop
	req.AddCookie(cookie)
	apiRec = httptest.NewRecorder()
	h.ServeHTTP(apiRec, req)
	if err := json.Unmarshal(apiRec.Body.Bytes(), &sess); err != nil {
		t.Fatal(err)
	}
	if !sess.Protected || !sess.Authenticated {
		t.Fatalf("session with cookie = %+v, want authenticated=true", sess)
	}

	// Logout clears the cookie.
	rec = doJSON(t, h, http.MethodPost, "/__web/logout", "", loop, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("logout status = %d", rec.Code)
	}
	cleared := false
	for _, c := range rec.Result().Cookies() {
		if c.Name == tokenCookie && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("logout did not clear pd_admin cookie")
	}
}

func TestWebConsoleFSAndGzip(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":  {Data: []byte("<h1>embedded console</h1>")},
		"console.css": {Data: []byte("body { color: red; }\n")},
	}
	h := New(Deps{ConsoleFS: fsys}).Handler()
	const loop = "127.0.0.1:40032"

	// Without Accept-Encoding the embedded asset is served raw.
	rec := doJSON(t, h, http.MethodGet, "/", "", loop, nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "<h1>embedded console</h1>" {
		t.Fatalf("GET / raw = %d %q", rec.Code, rec.Body.String())
	}
	if ce := rec.Header().Get("Content-Encoding"); ce != "" {
		t.Fatalf("raw response Content-Encoding = %q", ce)
	}
	if vary := rec.Header().Get("Vary"); !strings.Contains(vary, "Accept-Encoding") {
		t.Fatalf("Vary = %q, want Accept-Encoding", vary)
	}

	// With gzip support the same asset is compressed on the fly.
	rec = doJSON(t, h, http.MethodGet, "/", "", loop, map[string]string{"Accept-Encoding": "gzip"})
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("GET / gzip = %d Content-Encoding=%q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	body, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("read gzip body: %v", err)
	}
	if err := zr.Close(); err != nil {
		t.Fatalf("close gzip reader: %v", err)
	}
	if string(body) != "<h1>embedded console</h1>" {
		t.Fatalf("decompressed body = %q", body)
	}

	// q=0 opts out; Range requests stay uncompressed so offsets are exact.
	rec = doJSON(t, h, http.MethodGet, "/", "", loop, map[string]string{"Accept-Encoding": "gzip;q=0"})
	if rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("gzip;q=0 response got Content-Encoding = %q", rec.Header().Get("Content-Encoding"))
	}
	rec = doJSON(t, h, http.MethodGet, "/", "", loop, map[string]string{
		"Accept-Encoding": "gzip",
		"Range":           "bytes=0-3",
	})
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "<h1>" {
		t.Fatalf("Range response = %d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("Range response got Content-Encoding = %q", rec.Header().Get("Content-Encoding"))
	}

	// Non-HTML asset is compressed as well.
	rec = doJSON(t, h, http.MethodGet, "/console.css", "", loop, map[string]string{"Accept-Encoding": "gzip"})
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("GET /console.css gzip = %d Content-Encoding=%q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
}

func TestWebMissingConsoleDir(t *testing.T) {
	s := New(Deps{})
	rec := doJSON(t, s.Handler(), http.MethodGet, "/", "", "127.0.0.1:40031", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET / without console dir = %d, want 404", rec.Code)
	}
	// API stays available.
	rec = doJSON(t, s.Handler(), http.MethodGet, "/api/node", "", "127.0.0.1:40031", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/node = %d, want 200", rec.Code)
	}
}

func TestWebTokenlessNonLoopbackForbidden(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("ui"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(Deps{ConsoleDir: dir})
	rec := doJSON(t, s.Handler(), http.MethodGet, "/", "", "192.0.2.10:5555", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback root status = %d, want 403", rec.Code)
	}
	rec = doJSON(t, s.Handler(), http.MethodGet, "/__web/session", "", "192.0.2.10:5555", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback session status = %d, want 403", rec.Code)
	}
}
