package identity

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	"github.com/Hana-ame/peerdrive/core"
)

// tokenPayload 是 share token 的自包含负载；JSON 字段序固定为 s 在前 e 在后。
type tokenPayload struct {
	S string `json:"s"`
	E int64  `json:"e"`
}

const (
	tokenVersion = "v1"
	tokenMsg     = "p2pdrive/token/v1\n"
	offerMsg     = "p2pdrive/offer/v1"
)

// hmacSHA256 计算 HMAC-SHA256(key, msg)。
func hmacSHA256(key, msg []byte) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(msg)
	return mac.Sum(nil)
}

// issueToken 用节点 seed 签发 share token。
//
// HMAC key = 节点密钥的 32 字节 seed（与 key 文件里那 32 字节一致），不是公钥。
// ttl <= 0 表示永不过期（e=0）；scope 为空返回 ErrBadRequest。
// 格式：v1.<base64url(payload)>.<base64url(mac[:16])>
// mac = HMAC-SHA256(seed, "p2pdrive/token/v1\n"+payloadJSON)，取前 16 字节；
// 两段 base64 均用 RawURLEncoding。
func issueToken(key *Key, scope string, ttl time.Duration) (string, error) {
	if scope == "" {
		return "", core.E(core.ErrBadRequest, "empty scope")
	}
	e := int64(0)
	if ttl > 0 {
		e = time.Now().Add(ttl).Unix()
	}
	payloadJSON, err := json.Marshal(tokenPayload{S: scope, E: e})
	if err != nil {
		return "", core.E(core.ErrInternal, "marshal: %v", err)
	}
	mac := hmacSHA256(key.seed, []byte(tokenMsg+string(payloadJSON)))
	return tokenVersion + "." +
		base64.RawURLEncoding.EncodeToString(payloadJSON) + "." +
		base64.RawURLEncoding.EncodeToString(mac[:16]), nil
}

// verifyToken 校验 share token；任何失败统一返回 ErrUnauthorized（不区分原因）。
func verifyToken(key *Key, tok string) (Caller, error) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 || parts[0] != tokenVersion {
		return Caller{}, core.E(core.ErrUnauthorized, "invalid token")
	}
	payloadJSON, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Caller{}, core.E(core.ErrUnauthorized, "invalid token")
	}
	mac, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return Caller{}, core.E(core.ErrUnauthorized, "invalid token")
	}
	calc := hmacSHA256(key.seed, []byte(tokenMsg+string(payloadJSON)))
	if len(mac) != 16 || !hmac.Equal(calc[:16], mac) {
		return Caller{}, core.E(core.ErrUnauthorized, "invalid token")
	}
	var p tokenPayload
	if err := json.Unmarshal(payloadJSON, &p); err != nil {
		return Caller{}, core.E(core.ErrUnauthorized, "invalid token")
	}
	if p.S == "" || (p.E != 0 && p.E < time.Now().Unix()) {
		return Caller{}, core.E(core.ErrUnauthorized, "invalid token")
	}
	return Caller{Scope: p.S, ViaPSK: false}, nil
}
