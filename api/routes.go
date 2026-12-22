package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Hana-ame/peerdrive/core"
)

const maxJSONBody = 1 << 20 // 1 MiB, same ceiling as a wire frame

// routes registers all /api/* endpoints, the optional /console/ static mount
// and a JSON 404 catch-all on s.mux.
func (s *Server) routes() {
	m := s.mux
	m.HandleFunc("GET /api/node", s.handleNode)
	m.HandleFunc("POST /api/ingest", s.handleIngest)
	m.HandleFunc("GET /api/collections", s.handleListCollections)
	m.HandleFunc("PUT /api/collections/{name}", s.handlePutCollection)
	m.HandleFunc("GET /api/collections/{name}", s.handleGetCollection)
	m.HandleFunc("DELETE /api/collections/{name}", s.handleDeleteCollection)
	m.HandleFunc("GET /api/share", s.handleGetShare)
	m.HandleFunc("PUT /api/share", s.handlePutShare)
	m.HandleFunc("POST /api/share/token", s.handleShareToken)
	m.HandleFunc("GET /api/transfers", s.handleListTransfers)
	m.HandleFunc("POST /api/transfers", s.handleCreateTransfer)
	m.HandleFunc("DELETE /api/transfers/{id}", s.handleCancelTransfer)
	m.HandleFunc("GET /api/events", s.handleEvents)
	s.registerConsole(m)
	m.HandleFunc("/", s.handleNotFound)
}

func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	writeErrorCode(w, http.StatusNotFound, core.ErrNotFound, fmt.Sprintf("no such route: %s %s", r.Method, r.URL.Path))
}

// ---- error / JSON helpers ----

type errorBody struct {
	Code core.ErrCode `json:"code"`
	Msg  string       `json:"msg"`
}

type errorEnvelope struct {
	Error errorBody `json:"error"`
}

func httpStatus(code core.ErrCode) int {
	switch code {
	case core.ErrBadRequest:
		return http.StatusBadRequest
	case core.ErrUnauthorized:
		return http.StatusUnauthorized
	case core.ErrNotFound:
		return http.StatusNotFound
	case core.ErrRange:
		return http.StatusRequestedRangeNotSatisfiable
	case core.ErrUnsupported:
		return http.StatusUnprocessableEntity
	default:
		return http.StatusInternalServerError
	}
}

func writeError(w http.ResponseWriter, err error) {
	code := core.CodeOf(err)
	if code == "" {
		code = core.ErrInternal
	}
	msg := err.Error()
	var ce *core.Error
	if errors.As(err, &ce) && ce != nil {
		msg = ce.Msg
	}
	writeErrorCode(w, httpStatus(code), code, msg)
}

func writeErrorCode(w http.ResponseWriter, status int, code core.ErrCode, msg string) {
	writeJSON(w, status, errorEnvelope{Error: errorBody{Code: code, Msg: msg}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody))
	if err := dec.Decode(v); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return core.E(core.ErrBadRequest, "json body too large")
		}
		return core.E(core.ErrBadRequest, "invalid json body: %v", err)
	}
	return nil
}

// ---- GET /api/node ----

type shareResponse struct {
	Roots []string `json:"roots"`
}

type nodeResponse struct {
	NodeID     string        `json:"nodeId"`
	Proto      string        `json:"proto"`
	Caps       []string      `json:"caps"`
	Signal     string        `json:"signal"`
	DirectAddr string        `json:"directAddr"`
	SecretSet  bool          `json:"secretSet"`
	Share      shareResponse `json:"share"`
	Invite     string        `json:"invite"`
}

func (s *Server) nodeID() string {
	if s.deps.Key == nil {
		return ""
	}
	return s.deps.Key.NodeID()
}

func (s *Server) status() NodeStatus {
	if s.deps.NodeInfo != nil {
		st := s.deps.NodeInfo()
		if st.Caps == nil {
			st.Caps = []string{}
		}
		return st
	}
	return NodeStatus{Caps: []string{"sha256", "range"}}
}

// buildInvite builds p2pdrive://<nodeID>?s=&t=&d= (empty fields omitted).
func buildInvite(nodeID string, st NodeStatus, token string) string {
	q := url.Values{}
	if st.Signal != "" {
		q.Set("s", st.Signal)
	}
	if token != "" {
		q.Set("t", token)
	}
	if st.DirectAddr != "" {
		q.Set("d", st.DirectAddr)
	}
	u := url.URL{Scheme: "p2pdrive", Host: nodeID, RawQuery: q.Encode()}
	return u.String()
}

func (s *Server) handleNode(w http.ResponseWriter, r *http.Request) {
	st := s.status()
	roots := []string{}
	if s.deps.Lib != nil {
		if sc := s.deps.Lib.Scope(); sc.Roots != nil {
			roots = sc.Roots
		}
	}
	id := s.nodeID()
	writeJSON(w, http.StatusOK, nodeResponse{
		NodeID:     id,
		Proto:      st.Proto,
		Caps:       st.Caps,
		Signal:     st.Signal,
		DirectAddr: st.DirectAddr,
		SecretSet:  st.SecretSet,
		Share:      shareResponse{Roots: roots},
		Invite:     buildInvite(id, st, ""),
	})
}

// ---- POST /api/ingest ----

type ingestResponse struct {
	Sha  core.Hash `json:"sha"`
	Size int64     `json:"size"`
}

type ingestRequest struct {
	LocalPath  string `json:"localPath"`
	Collection string `json:"collection"`
	Path       string `json:"path"`
}

// isJSONRequest reports whether the body is the JSON {localPath,...} control
// form (as opposed to a raw file body streamed into blob.Put).
func isJSONRequest(r *http.Request) bool {
	ct := r.Header.Get("Content-Type")
	if ct == "" {
		return false
	}
	mt, _, err := mime.ParseMediaType(ct)
	return err == nil && mt == "application/json"
}

func (s *Server) handleIngest(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeError(w, core.E(core.ErrInternal, "blob store not configured"))
		return
	}
	if isJSONRequest(r) {
		s.ingestLocal(w, r)
		return
	}
	q := r.URL.Query()
	collection := q.Get("collection")
	path := q.Get("path")
	if collection != "" && path == "" {
		writeError(w, core.E(core.ErrBadRequest, "path is required when collection is set"))
		return
	}
	sha, size, err := s.deps.Store.Put(r.Body)
	if err != nil {
		writeError(w, err)
		return
	}
	if collection != "" {
		if err := s.addEntry(collection, core.Entry{Path: path, Sha: sha, Size: size}); err != nil {
			writeError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, ingestResponse{Sha: sha, Size: size})
}

func (s *Server) ingestLocal(w http.ResponseWriter, r *http.Request) {
	var req ingestRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.LocalPath == "" {
		writeError(w, core.E(core.ErrBadRequest, "localPath is required"))
		return
	}
	f, err := os.Open(req.LocalPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, core.E(core.ErrNotFound, "localPath: %v", err))
			return
		}
		writeError(w, core.E(core.ErrBadRequest, "localPath: %v", err))
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		writeError(w, core.E(core.ErrBadRequest, "localPath: %v", err))
		return
	}
	if st.IsDir() {
		writeError(w, core.E(core.ErrBadRequest, "localPath is a directory"))
		return
	}
	path := req.Path
	if path == "" {
		path = filepath.Base(req.LocalPath)
	}
	sha, size, err := s.deps.Store.Put(f)
	if err != nil {
		writeError(w, err)
		return
	}
	if req.Collection != "" {
		if err := s.addEntry(req.Collection, core.Entry{Path: path, Sha: sha, Size: size}); err != nil {
			writeError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, ingestResponse{Sha: sha, Size: size})
}

func (s *Server) addEntry(collection string, e core.Entry) error {
	if s.deps.Lib == nil {
		return core.E(core.ErrInternal, "library not configured")
	}
	_, err := s.deps.Lib.AddEntry(collection, e)
	return err
}

// ---- /api/collections ----

type collectionView struct {
	Name      string       `json:"name"`
	Entries   []core.Entry `json:"entries"`
	UpdatedAt *time.Time   `json:"updatedAt,omitempty"`
}

type collectionsResponse struct {
	Collections []collectionView `json:"collections"`
}

type collectionResponse struct {
	Collection core.Collection `json:"collection"`
}

// updatedAtProvider is optionally implemented by a Library to expose mtimes.
type updatedAtProvider interface {
	CollectionUpdatedAt(name string) time.Time
}

func normalizeEntries(entries []core.Entry) []core.Entry {
	if entries == nil {
		return []core.Entry{}
	}
	return entries
}

func (s *Server) handleListCollections(w http.ResponseWriter, r *http.Request) {
	if s.deps.Lib == nil {
		writeError(w, core.E(core.ErrInternal, "library not configured"))
		return
	}
	cols, err := s.deps.Lib.ListCollections()
	if err != nil {
		writeError(w, err)
		return
	}
	out := make([]collectionView, 0, len(cols))
	for _, c := range cols {
		cv := collectionView{Name: c.Name, Entries: normalizeEntries(c.Entries)}
		if p, ok := s.deps.Lib.(updatedAtProvider); ok {
			if ts := p.CollectionUpdatedAt(c.Name); !ts.IsZero() {
				cv.UpdatedAt = &ts
			}
		}
		out = append(out, cv)
	}
	writeJSON(w, http.StatusOK, collectionsResponse{Collections: out})
}

func (s *Server) handleGetCollection(w http.ResponseWriter, r *http.Request) {
	if s.deps.Lib == nil {
		writeError(w, core.E(core.ErrInternal, "library not configured"))
		return
	}
	c, err := s.deps.Lib.GetCollection(r.PathValue("name"))
	if err != nil {
		writeError(w, err)
		return
	}
	c.Entries = normalizeEntries(c.Entries)
	writeJSON(w, http.StatusOK, collectionResponse{Collection: c})
}

func (s *Server) handlePutCollection(w http.ResponseWriter, r *http.Request) {
	if s.deps.Lib == nil {
		writeError(w, core.E(core.ErrInternal, "library not configured"))
		return
	}
	var body struct {
		Entries []core.Entry `json:"entries"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		writeError(w, err)
		return
	}
	c := core.Collection{Name: r.PathValue("name"), Entries: normalizeEntries(body.Entries)}
	if err := s.deps.Lib.PutCollection(c); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, collectionResponse{Collection: c})
}

func (s *Server) handleDeleteCollection(w http.ResponseWriter, r *http.Request) {
	if s.deps.Lib == nil {
		writeError(w, core.E(core.ErrInternal, "library not configured"))
		return
	}
	if err := s.deps.Lib.DeleteCollection(r.PathValue("name")); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- /api/share ----

func (s *Server) handleGetShare(w http.ResponseWriter, r *http.Request) {
	if s.deps.Lib == nil {
		writeError(w, core.E(core.ErrInternal, "library not configured"))
		return
	}
	roots := []string{}
	if sc := s.deps.Lib.Scope(); sc.Roots != nil {
		roots = sc.Roots
	}
	writeJSON(w, http.StatusOK, shareResponse{Roots: roots})
}

func (s *Server) handlePutShare(w http.ResponseWriter, r *http.Request) {
	if s.deps.Lib == nil {
		writeError(w, core.E(core.ErrInternal, "library not configured"))
		return
	}
	var body shareResponse
	if err := decodeJSON(w, r, &body); err != nil {
		writeError(w, err)
		return
	}
	roots := body.Roots
	if roots == nil {
		roots = []string{}
	}
	if err := s.deps.Lib.SetScope(Scope{Roots: roots}); err != nil {
		writeError(w, err)
		return
	}
	snap := s.deps.Lib.Snapshot()
	if snap.Collections == nil {
		snap.Collections = []core.Collection{}
	}
	writeJSON(w, http.StatusOK, struct {
		Snapshot core.ShareSnapshot `json:"snapshot"`
	}{Snapshot: snap})
}

// ---- POST /api/share/token ----

type tokenRequest struct {
	Scope  string `json:"scope"`
	TTLSec int64  `json:"ttlSec"`
}

type tokenResponse struct {
	Token string `json:"token"`
	URI   string `json:"uri"`
}

const maxTokenTTLSec = 10 * 365 * 24 * 3600 // 10 years

func (s *Server) handleShareToken(w http.ResponseWriter, r *http.Request) {
	if s.deps.Gate == nil {
		writeError(w, core.E(core.ErrInternal, "token issuer not configured"))
		return
	}
	var req tokenRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.TTLSec < 0 || req.TTLSec > maxTokenTTLSec {
		writeError(w, core.E(core.ErrBadRequest, "ttlSec must be between 0 and %d", int64(maxTokenTTLSec)))
		return
	}
	scope := req.Scope
	if scope == "" {
		scope = "all"
	}
	tok, err := s.deps.Gate.IssueToken(scope, time.Duration(req.TTLSec)*time.Second)
	if err != nil {
		writeError(w, err)
		return
	}
	uri := buildInvite(s.nodeID(), s.status(), tok)
	writeJSON(w, http.StatusOK, tokenResponse{Token: tok, URI: uri})
}

// ---- /api/transfers ----

type transferRequest struct {
	URI  string `json:"uri"`
	Path string `json:"path"`
	Out  string `json:"out"`
}

type transferResponse struct {
	ID string `json:"id"`
}

type transfersResponse struct {
	Jobs []Job `json:"jobs"`
}

func (s *Server) handleListTransfers(w http.ResponseWriter, r *http.Request) {
	jobs := []Job{}
	if s.deps.Transfer != nil {
		if list := s.deps.Transfer.List(); list != nil {
			jobs = list
		}
	}
	writeJSON(w, http.StatusOK, transfersResponse{Jobs: jobs})
}

// handleCreateTransfer is the D3 chain orchestration:
// Remote.Resolve (ParseInvite → Dial → rpc hello → ShareGet → FindEntry) →
// Lib.SafeDest → Transfer.Save → Release once the job is terminal.
func (s *Server) handleCreateTransfer(w http.ResponseWriter, r *http.Request) {
	var req transferRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	if req.URI == "" || req.Path == "" || req.Out == "" {
		writeError(w, core.E(core.ErrBadRequest, "uri, path and out are required"))
		return
	}
	if !strings.HasPrefix(req.URI, "p2pdrive://") {
		writeError(w, core.E(core.ErrBadRequest, "uri must start with p2pdrive://"))
		return
	}
	if s.deps.Remote == nil || s.deps.Transfer == nil || s.deps.Lib == nil {
		writeError(w, core.E(core.ErrInternal, "transfer not configured"))
		return
	}
	pe, err := s.deps.Remote.Resolve(r.Context(), req.URI, req.Path)
	if err != nil {
		writeError(w, err)
		return
	}
	release := pe.Release
	if release == nil {
		release = func() {}
	}
	started := false
	defer func() {
		if !started {
			release()
		}
	}()
	dst, err := s.deps.Lib.SafeDest(req.Out, pe.Entry.Path)
	if err != nil {
		writeError(w, err)
		return
	}
	// Detach from the request context: a transfer job outlives the HTTP request.
	jobCtx := context.WithoutCancel(r.Context())
	id, err := s.deps.Transfer.Save(jobCtx, req.Path, pe.Entry, dst)
	if err != nil {
		writeError(w, err)
		return
	}
	started = true
	go func() {
		defer release()
		_, _ = s.deps.Transfer.Wait(context.Background(), id)
	}()
	writeJSON(w, http.StatusOK, transferResponse{ID: id})
}

func (s *Server) handleCancelTransfer(w http.ResponseWriter, r *http.Request) {
	if s.deps.Transfer == nil {
		writeError(w, core.E(core.ErrInternal, "transfer not configured"))
		return
	}
	if err := s.deps.Transfer.Cancel(r.PathValue("id")); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- GET /api/events (SSE) ----

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeError(w, core.E(core.ErrInternal, "streaming unsupported"))
		return
	}
	// Subscribe before sending headers so no event is lost once the client sees 200.
	ch, cancel := s.hub.Subscribe()
	defer cancel()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
		return
	}
	fl.Flush()
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.done:
			return
		case b, ok := <-ch:
			if !ok {
				return
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
				return
			}
			fl.Flush()
		case <-ticker.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			fl.Flush()
		}
	}
}
