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
	"strconv"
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
	m.HandleFunc("GET /api/collections/{name}/download", s.handleDownloadEntry)
	m.HandleFunc("DELETE /api/collections/{name}", s.handleDeleteCollection)
	m.HandleFunc("POST /api/share/token", s.handleShareToken)
	m.HandleFunc("POST /api/share/token/revoke", s.handleRevokeToken)
	m.HandleFunc("GET /api/transfers", s.handleListTransfers)
	m.HandleFunc("POST /api/transfers", s.handleCreateTransfer)
	m.HandleFunc("GET /api/transfers/{id}/download", s.handleDownloadTransfer)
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

type nodeResponse struct {
	NodeID      string   `json:"nodeId"`
	Proto       string   `json:"proto"`
	Caps        []string `json:"caps"`
	Signal      string   `json:"signal"`
	DirectAddr  string   `json:"directAddr"`
	DirectAddrs []string `json:"directAddrs,omitempty"`
	SecretSet   bool     `json:"secretSet"`
	Invite      string   `json:"invite"`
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

func allDirectAddrs(st NodeStatus) []string {
	var out []string
	seen := make(map[string]struct{}, len(st.DirectAddrs)+1)
	add := func(a string) {
		a = strings.TrimSpace(a)
		if a == "" {
			return
		}
		if _, ok := seen[a]; ok {
			return
		}
		seen[a] = struct{}{}
		out = append(out, a)
	}
	for _, a := range st.DirectAddrs {
		add(a)
	}
	add(st.DirectAddr)
	return out
}

// buildInvite builds p2pdrive://<nodeID>?s=&t=&p=&d=&d= (empty fields omitted).
// p= is the node's transport protocol (quic | hy2 | classic) so the receiver picks a matching dialer.
func buildInvite(nodeID string, st NodeStatus, token string) string {
	q := url.Values{}
	if st.Signal != "" {
		q.Set("s", st.Signal)
	}
	if token != "" {
		q.Set("t", token)
	}
	if st.Proto != "" {
		q.Set("p", st.Proto)
	}
	for _, a := range allDirectAddrs(st) {
		q.Add("d", a)
	}
	u := url.URL{Scheme: "p2pdrive", Host: nodeID, RawQuery: q.Encode()}
	return u.String()
}

func (s *Server) handleNode(w http.ResponseWriter, r *http.Request) {
	st := s.status()
	id := s.nodeID()
	addrs := allDirectAddrs(st)
	direct := st.DirectAddr
	if direct == "" && len(addrs) > 0 {
		direct = addrs[0]
	}
	writeJSON(w, http.StatusOK, nodeResponse{
		NodeID:      id,
		Proto:       st.Proto,
		Caps:        st.Caps,
		Signal:      st.Signal,
		DirectAddr:  direct,
		DirectAddrs: addrs,
		SecretSet:   st.SecretSet,
		Invite:      buildInvite(id, st, ""),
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
	path := req.Path
	if path == "" {
		path = filepath.Base(req.LocalPath)
	}
	sha, size, err := s.deps.Store.PutRef(req.LocalPath, filepath.Base(req.LocalPath))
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

// handleDownloadEntry streams one collection entry to the browser as an
// attachment. It reads through Store.Open, so CAS blobs, zero-copy refs and
// chunked manifests (assembled transparently) all work; the source is never
// modified or deleted by a download. Single-range requests are supported so
// browser download managers can resume interrupted transfers.
func (s *Server) handleDownloadEntry(w http.ResponseWriter, r *http.Request) {
	if s.deps.Lib == nil || s.deps.Store == nil {
		writeError(w, core.E(core.ErrInternal, "library or store not configured"))
		return
	}
	entryPath := r.URL.Query().Get("path")
	if entryPath == "" {
		writeError(w, core.E(core.ErrBadRequest, "path is required"))
		return
	}
	c, err := s.deps.Lib.GetCollection(r.PathValue("name"))
	if err != nil {
		writeError(w, err)
		return
	}
	var entry *core.Entry
	for i := range c.Entries {
		if c.Entries[i].Path == entryPath {
			entry = &c.Entries[i]
			break
		}
	}
	if entry == nil {
		writeError(w, core.E(core.ErrNotFound, "entry %q not found in collection %q", entryPath, c.Name))
		return
	}
	if entry.Size < 0 {
		writeError(w, core.E(core.ErrInternal, "entry has invalid size"))
		return
	}
	start, length := int64(0), entry.Size
	status := http.StatusOK
	rangeHeader := strings.TrimSpace(r.Header.Get("Range"))
	if rangeHeader != "" {
		var perr error
		start, length, perr = parseDownloadRange(rangeHeader, entry.Size)
		if perr != nil {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", entry.Size))
			writeErrorCode(w, http.StatusRequestedRangeNotSatisfiable, core.ErrRange, perr.Error())
			return
		}
		status = http.StatusPartialContent
	}
	rc, err := s.deps.Store.Open(entry.Sha, start, length)
	if err != nil {
		writeError(w, err)
		return
	}
	defer rc.Close()
	name := filepath.Base(entry.Path)
	if name == "" || name == "." || name == string(filepath.Separator) {
		name = "download"
	}
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": name})
	if disposition == "" {
		disposition = "attachment"
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", disposition)
	h.Set("Content-Length", strconv.FormatInt(length, 10))
	h.Set("Accept-Ranges", "bytes")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if status == http.StatusPartialContent {
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, start+length-1, entry.Size))
	}
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, rc)
}

// parseDownloadRange parses one "bytes=..." range against size. Multi-range
// requests are rejected; an empty file has no satisfiable range.
func parseDownloadRange(header string, size int64) (start, length int64, err error) {
	if !strings.HasPrefix(header, "bytes=") {
		return 0, 0, fmt.Errorf("unsupported Range header")
	}
	spec := strings.TrimSpace(strings.TrimPrefix(header, "bytes="))
	if spec == "" || strings.Contains(spec, ",") {
		return 0, 0, fmt.Errorf("only a single byte range is supported")
	}
	parts := strings.SplitN(spec, "-", 2)
	if len(parts) != 2 || (parts[0] == "" && parts[1] == "") {
		return 0, 0, fmt.Errorf("invalid Range header")
	}
	if size <= 0 {
		return 0, 0, fmt.Errorf("range not satisfiable")
	}
	if parts[0] == "" {
		suffix, perr := strconv.ParseInt(parts[1], 10, 64)
		if perr != nil || suffix <= 0 {
			return 0, 0, fmt.Errorf("invalid Range header")
		}
		if suffix > size {
			suffix = size
		}
		return size - suffix, suffix, nil
	}
	first, perr := strconv.ParseInt(parts[0], 10, 64)
	if perr != nil || first < 0 || first >= size {
		return 0, 0, fmt.Errorf("range not satisfiable")
	}
	last := size - 1
	if parts[1] != "" {
		last, perr = strconv.ParseInt(parts[1], 10, 64)
		if perr != nil || last < first {
			return 0, 0, fmt.Errorf("invalid Range header")
		}
		if last >= size {
			last = size - 1
		}
	}
	return first, last - first + 1, nil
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

// handleShareToken 签发 share token。scope 必填（不再默认 all），ttlSec 必须有限（1..maxTokenTTLSec，
// 不再签发永不过期 token）；deps.Lib 支持 ValidScope 时先校验 scope（合集必须存在）。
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
	if req.TTLSec <= 0 || req.TTLSec > maxTokenTTLSec {
		writeError(w, core.E(core.ErrBadRequest, "ttlSec must be between 1 and %d", int64(maxTokenTTLSec)))
		return
	}
	scope := strings.TrimSpace(req.Scope)
	if scope == "" {
		writeError(w, core.E(core.ErrBadRequest, "scope is required"))
		return
	}
	if v, ok := s.deps.Lib.(ScopeValidator); ok {
		if err := v.ValidScope(scope); err != nil {
			writeError(w, err)
			return
		}
	}
	tok, err := s.deps.Gate.IssueToken(scope, time.Duration(req.TTLSec)*time.Second)
	if err != nil {
		writeError(w, err)
		return
	}
	uri := buildInvite(s.nodeID(), s.status(), tok)
	writeJSON(w, http.StatusOK, tokenResponse{Token: tok, URI: uri})
}

// ---- POST /api/share/token/revoke ----

type revokeTokenRequest struct {
	Token string `json:"token"`
}

// handleRevokeToken 立即吊销一个 share token：之后该 token 的 hello 一律 401（重启后仍生效，落盘持久化）。
func (s *Server) handleRevokeToken(w http.ResponseWriter, r *http.Request) {
	if s.deps.TokenRevoke == nil {
		writeError(w, core.E(core.ErrInternal, "token revoker not configured"))
		return
	}
	var req revokeTokenRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, err)
		return
	}
	tok := strings.TrimSpace(req.Token)
	if tok == "" {
		writeError(w, core.E(core.ErrBadRequest, "token is required"))
		return
	}
	if err := s.deps.TokenRevoke.RevokeToken(tok); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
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
	// 落盘保留完整的 <collection>/<entry.Path>，与 CLI pull 一致，避免不同合集同名文件互相覆盖。
	dst, err := s.deps.Lib.SafeDest(req.Out, req.Path)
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

// handleDownloadTransfer streams the finished destination file of a native
// transfer job to the browser as an attachment. The file on disk is read-only
// for this request; nothing is removed after the browser downloads it.
func (s *Server) handleDownloadTransfer(w http.ResponseWriter, r *http.Request) {
	if s.deps.Transfer == nil {
		writeError(w, core.E(core.ErrInternal, "transfer not configured"))
		return
	}
	id := r.PathValue("id")
	var job *Job
	for _, j := range s.deps.Transfer.List() {
		if j.ID == id {
			found := j
			job = &found
			break
		}
	}
	if job == nil {
		writeError(w, core.E(core.ErrNotFound, "transfer %q not found", id))
		return
	}
	if job.State != "done" {
		writeError(w, core.E(core.ErrBadRequest, "transfer %q is not done (state=%s)", id, job.State))
		return
	}
	f, err := os.Open(job.Dst)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, core.E(core.ErrNotFound, "transfer destination not found"))
			return
		}
		writeError(w, core.E(core.ErrInternal, "open transfer destination: %v", err))
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		writeError(w, core.E(core.ErrInternal, "stat transfer destination: %v", err))
		return
	}
	if !st.Mode().IsRegular() {
		writeError(w, core.E(core.ErrNotFound, "transfer destination is not a regular file"))
		return
	}
	size := st.Size()
	start, length := int64(0), size
	status := http.StatusOK
	rangeHeader := strings.TrimSpace(r.Header.Get("Range"))
	if rangeHeader != "" {
		var perr error
		start, length, perr = parseDownloadRange(rangeHeader, size)
		if perr != nil {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
			writeErrorCode(w, http.StatusRequestedRangeNotSatisfiable, core.ErrRange, perr.Error())
			return
		}
		status = http.StatusPartialContent
	}
	if start > 0 {
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			writeError(w, core.E(core.ErrInternal, "seek transfer destination: %v", err))
			return
		}
	}
	name := filepath.Base(job.Path)
	if name == "" || name == "." || name == string(filepath.Separator) {
		name = filepath.Base(job.Dst)
	}
	if name == "" || name == "." || name == string(filepath.Separator) {
		name = "download"
	}
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": name})
	if disposition == "" {
		disposition = "attachment"
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", disposition)
	h.Set("Content-Length", strconv.FormatInt(length, 10))
	h.Set("Accept-Ranges", "bytes")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if status == http.StatusPartialContent {
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, start+length-1, size))
	}
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, io.LimitReader(f, length))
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
