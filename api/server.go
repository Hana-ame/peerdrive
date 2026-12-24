// Package api is the node's only local management surface: HTTP JSON + SSE,
// plus optional static hosting of the operator console (web/console).
//
// The package imports only core + the standard library. Every dependency on
// another module (identity / blob / library / transfer / net+rpc) is a
// consumer-side port declared in Deps and wired in cmd/p2pdrive.
package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Hana-ame/peerdrive/core"
)

// DefaultAddr is the default loopback listen address used by Serve.
const DefaultAddr = "127.0.0.1:7460"

// tokenCookie carries the admin token after a successful ?token= request so
// that browser sub-resources (console ESM modules) and same-origin fetches stay
// authenticated without repeating the token in every URL.
const tokenCookie = "pd_admin"

// Key is the node identity port (identity.Key satisfies it: NodeID() string).
type Key interface {
	NodeID() string
}

// TokenIssuer issues share tokens (identity.Gate satisfies it).
type TokenIssuer interface {
	IssueToken(scope string, ttl time.Duration) (string, error)
}

// TokenRevoker revokes one issued share token immediately (identity.Gate satisfies it).
type TokenRevoker interface {
	RevokeToken(tok string) error
}

// ScopeValidator validates a scope before a token is issued for it (*library.Library satisfies it).
type ScopeValidator interface {
	ValidScope(scope string) error
}

// Store is the CAS port (*blob.Store satisfies it).
type Store interface {
	Put(r io.Reader) (core.Hash, int64, error)
	PutRef(filePath, name string) (core.Hash, int64, error)
	Open(sha core.Hash, off, n int64) (io.ReadCloser, error)
}

// Library is the collections port (*library.Library plus a small cmd-side
// adapter for SafeDest / optional CollectionUpdatedAt).
type Library interface {
	PutCollection(c core.Collection) error
	AddEntry(collection string, e core.Entry) (core.Collection, error)
	GetCollection(name string) (core.Collection, error)
	ListCollections() ([]core.Collection, error)
	DeleteCollection(name string) error
	SafeDest(outDir, entryPath string) (string, error)
}

// Job mirrors transfer.Job (identical JSON shape) so api does not import transfer.
type Job struct {
	ID        string    `json:"id"`
	Path      string    `json:"path"`
	Sha       core.Hash `json:"sha"`
	Size      int64     `json:"size"`
	Done      int64     `json:"done"`
	State     string    `json:"state"` // queued | running | done | failed | canceled
	Err       string    `json:"err,omitempty"`
	Dst       string    `json:"dst"`
	StartedAt time.Time `json:"startedAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// TransferManager is the transfer port (*transfer.Manager plus a small cmd-side
// adapter that converts transfer.Job to api.Job).
type TransferManager interface {
	Save(ctx context.Context, jobPath string, entry core.Entry, dst string) (id string, err error)
	List() []Job
	Cancel(id string) error
	Wait(ctx context.Context, id string) (Job, error)
}

// PeerEntry is the result of resolving one entry on a remote node.
type PeerEntry struct {
	Entry core.Entry
	// Release closes the rpc client / session / link. It is called exactly once
	// after the transfer job reaches a terminal state (or on early failure).
	Release func()
}

// PeerResolver runs the D3 remote chain for POST /api/transfers:
// identity.ParseInvite → net.New+Dial → rpc.Dial → ShareGet → transfer.FindEntry.
// The real implementation is wired in cmd/p2pdrive.
type PeerResolver interface {
	Resolve(ctx context.Context, uri, path string) (PeerEntry, error)
}

// NodeStatus is the runtime snapshot returned by Deps.NodeInfo.
type NodeStatus struct {
	Proto       string
	Caps        []string
	Signal      string
	DirectAddr  string
	DirectAddrs []string
	SecretSet   bool
}

// Deps is the constructor input for New.
type Deps struct {
	Key         Key               // node id (identity.Key)
	Gate        TokenIssuer       // share token issuer (identity.Gate)
	TokenRevoke TokenRevoker      // optional; share token revocation (identity.Gate)
	Store       Store             // CAS (blob.Store)
	Lib         Library           // collections / share (library.Library)
	Transfer    TransferManager   // transfer jobs (transfer.Manager)
	Remote      PeerResolver      // D3 remote chain (net + rpc + transfer)
	NodeInfo    func() NodeStatus // optional; nil → default caps
	Token       string            // admin token; "" = loopback only
	Addr        string            // Serve listen address; "" = DefaultAddr
	Hub         *Hub              // optional; nil → New creates one (see Server.Hub)
	ConsoleFS   fs.FS             // embedded web/console assets served at /; takes precedence over ConsoleDir
	ConsoleDir  string            // optional on-disk web/console fallback (tests / local dev); "" = disabled
	Logger      *slog.Logger      // optional; nil → slog.Default()
}

// Server serves the local API and, when a console FS/dir is set, the operator console.
type Server struct {
	Addr  string
	Token string

	deps    Deps
	hub     *Hub
	log     *slog.Logger
	mux     *http.ServeMux
	handler http.Handler
	done    chan struct{}

	closeOnce sync.Once
}

// New builds a Server and registers all routes.
func New(d Deps) *Server {
	s := &Server{
		Addr:  d.Addr,
		Token: d.Token,
		done:  make(chan struct{}),
	}
	if s.Addr == "" {
		s.Addr = DefaultAddr
	}
	if d.Hub != nil {
		s.hub = d.Hub
	} else {
		s.hub = NewHub()
	}
	if d.Logger != nil {
		s.log = d.Logger
	} else {
		s.log = slog.Default()
	}
	s.deps = d
	s.mux = http.NewServeMux()
	s.routes()
	s.handler = s.buildHandler()
	return s
}

// Hub returns the SSE broadcast hub (wire transfer.Options.OnEvent to it).
func (s *Server) Hub() *Hub { return s.hub }

// Handler returns the authenticated HTTP handler (API + optional console).
func (s *Server) Handler() http.Handler { return s.handler }

// Serve listens on s.Addr and serves until ctx is cancelled, then shuts down
// gracefully. Listening on a non-loopback address requires a non-empty Token.
func (s *Server) Serve(ctx context.Context) error {
	addr := s.Addr
	if addr == "" {
		addr = DefaultAddr
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return core.E(core.ErrBadRequest, "api: bad listen address %q: %v", addr, err)
	}
	if s.Token == "" && !isLoopbackHost(host) {
		return core.E(core.ErrUnauthorized, "api: non-loopback listen %q requires admin token", addr)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return core.E(core.ErrInternal, "api: listen %s: %v", addr, err)
	}
	hs := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- hs.Serve(ln) }()
	select {
	case <-ctx.Done():
		s.shutdown()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
		<-errCh
		return nil
	case err := <-errCh:
		s.shutdown()
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func (s *Server) shutdown() {
	s.closeOnce.Do(func() {
		close(s.done)
		s.hub.close()
	})
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Token != "" {
			got, fromQuery := requestToken(r)
			if got != "" && tokenEqual(got, s.Token) {
				if fromQuery {
					http.SetCookie(w, &http.Cookie{
						Name:     tokenCookie,
						Value:    s.Token,
						Path:     "/",
						HttpOnly: true,
						SameSite: http.SameSiteStrictMode,
					})
				}
				next.ServeHTTP(w, r)
				return
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="p2pdrive"`)
			writeErrorCode(w, http.StatusUnauthorized, core.ErrUnauthorized, "missing or invalid admin token")
			return
		}
		if !isLoopbackRemote(r.RemoteAddr) {
			writeErrorCode(w, http.StatusForbidden, core.ErrUnauthorized, "non-loopback access requires admin token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requestToken extracts the admin token from Authorization: Bearer, ?token=, or the cookie.
func requestToken(r *http.Request) (tok string, fromQuery bool) {
	if h := r.Header.Get("Authorization"); h != "" {
		if len(h) > 7 && strings.EqualFold(h[:7], "Bearer ") {
			return strings.TrimSpace(h[7:]), false
		}
	}
	if q := r.URL.Query().Get("token"); q != "" {
		return q, true
	}
	if c, err := r.Cookie(tokenCookie); err == nil && c.Value != "" {
		return c.Value, false
	}
	return "", false
}

func tokenEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func isLoopbackRemote(remoteAddr string) bool {
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	return isLoopbackHost(host)
}

func isLoopbackHost(host string) bool {
	host = strings.Trim(host, "[]")
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
