package identity

import (
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Hana-ame/peerdrive/core"
)

// Policy 是节点准入策略。
type Policy struct {
	Secret string // 节点级 PSK；"" = 只认 token
	Open   bool   // true = 允许无 token 的只读会话；v1 恒 false（要公开共享就发一个不收口令的 token）
}

// Caller 是一次通过准入的会话身份。
type Caller struct {
	Scope  string // "all" 或 token 里的 scope 字符串
	ViaPSK bool
}

// Gate 是节点准入闸门：挂在 net.Config.Authorize（CheckOffer）与会话 hello（AdmitHello）上。
type Gate struct {
	key    *Key
	policy Policy

	mu      sync.Mutex
	revoked map[string]struct{} // 已吊销的 TokenID 集合
	revFile string              // 非空时吊销集持久化到该文件（每行一个 TokenID）
}

// NewGate 构造准入闸门。
func NewGate(key *Key, p Policy) *Gate {
	return &Gate{key: key, policy: p, revoked: make(map[string]struct{})}
}

// IssueToken 签发一个自包含 share token（格式见 token.go；ttl 必须 > 0）。
func (g *Gate) IssueToken(scope string, ttl time.Duration) (string, error) {
	return issueToken(g.key, scope, ttl)
}

// VerifyToken 校验 share token（含吊销检查）；失败统一 ErrUnauthorized，不区分原因。
func (g *Gate) VerifyToken(tok string) (Caller, error) {
	c, err := verifyToken(g.key, tok)
	if err != nil {
		return Caller{}, err
	}
	if g.isRevoked(TokenID(tok)) {
		return Caller{}, core.E(core.ErrUnauthorized, "invalid token")
	}
	return c, nil
}

// SetRevokedFile 从 path 载入吊销集（文件不存在视为空）并启用持久化：每行一个 TokenID（见 TokenID）。
func (g *Gate) SetRevokedFile(path string) error {
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return core.E(core.ErrInternal, "revoked tokens: read: %v", err)
	}
	ids := make(map[string]struct{})
	for _, line := range strings.Split(string(b), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			ids[line] = struct{}{}
		}
	}
	g.mu.Lock()
	g.revoked = ids
	g.revFile = path
	g.mu.Unlock()
	return nil
}

// RevokeToken 立即吊销一个 share token：记其 TokenID（hash，不存原文），之后的 hello 一律 401。
// 空 token → ErrBadRequest；重复吊销幂等。设置过吊销文件时以 tmp+rename 原子落盘（0600）。
func (g *Gate) RevokeToken(tok string) error {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return core.E(core.ErrBadRequest, "empty token")
	}
	id := TokenID(tok)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.revoked == nil {
		g.revoked = make(map[string]struct{})
	}
	g.revoked[id] = struct{}{}
	if g.revFile == "" {
		return nil
	}
	ids := make([]string, 0, len(g.revoked))
	for k := range g.revoked {
		ids = append(ids, k)
	}
	sort.Strings(ids)
	tmp := g.revFile + ".tmp"
	if err := os.WriteFile(tmp, []byte(strings.Join(ids, "\n")+"\n"), 0o600); err != nil {
		return core.E(core.ErrInternal, "revoked tokens: write: %v", err)
	}
	if err := os.Rename(tmp, g.revFile); err != nil {
		_ = os.Remove(tmp)
		return core.E(core.ErrInternal, "revoked tokens: rename: %v", err)
	}
	return nil
}

// isRevoked 报告 TokenID 是否在吊销集里。
func (g *Gate) isRevoked(id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, ok := g.revoked[id]
	return ok
}

// CheckOffer 校验 OFFER metadata（net.Config.Authorize 用）。
// 语法：p2pd/1;proto=<p>;auth=<hex>
// 有 auth → 必须等于 hex(HMAC-SHA256(secret, offerMsg)[:16])；没有 auth → 放行到 hello 再判。
// 语法坏 / 校验不通过一律 ErrUnauthorized，不泄漏细节。
func (g *Gate) CheckOffer(meta string) error {
	_, auth, ok := parseOfferMeta(meta)
	if !ok {
		return core.E(core.ErrUnauthorized, "bad offer meta")
	}
	if auth == "" {
		return nil
	}
	if g.policy.Secret == "" {
		return core.E(core.ErrUnauthorized, "bad offer meta")
	}
	mac := hmacSHA256([]byte(g.policy.Secret), []byte(offerMsg))
	want := hex.EncodeToString(mac[:16])
	if subtle.ConstantTimeCompare([]byte(auth), []byte(want)) == 1 {
		return nil
	}
	return core.E(core.ErrUnauthorized, "bad offer meta")
}

// parseOfferMeta 解析 OFFER metadata；返回 proto 与 auth，ok=false 表示语法坏。
func parseOfferMeta(meta string) (proto, auth string, ok bool) {
	parts := strings.Split(meta, ";")
	if len(parts) == 0 || parts[0] != "p2pd/1" {
		return "", "", false
	}
	for _, seg := range parts[1:] {
		if seg == "" {
			continue
		}
		k, v, cut := strings.Cut(seg, "=")
		if !cut || k == "" {
			return "", "", false
		}
		switch k {
		case "proto":
			if v != "quic" && v != "hy2" && v != "classic" {
				return "", "", false
			}
			proto = v
		case "auth":
			auth = v
		}
	}
	if proto == "" {
		return "", "", false
	}
	return proto, auth, true
}

// AdmitHello 在会话 hello 时调用：token 非空 → 验 token（忽略 offerMeta）；
// token 空 → 必须 OFFER 带了合法 auth（PSK 会话）；无 auth 时仅 Open 策略放行。
func (g *Gate) AdmitHello(offerMeta, token string) (Caller, error) {
	if token != "" {
		return g.VerifyToken(token)
	}
	if err := g.CheckOffer(offerMeta); err != nil {
		return Caller{}, err
	}
	_, auth, ok := parseOfferMeta(offerMeta)
	if !ok {
		return Caller{}, core.E(core.ErrUnauthorized, "bad offer meta")
	}
	if auth != "" {
		return Caller{Scope: "all", ViaPSK: true}, nil
	}
	if g.policy.Open {
		return Caller{Scope: "all", ViaPSK: false}, nil
	}
	return Caller{}, core.E(core.ErrUnauthorized, "unauthorized")
}
