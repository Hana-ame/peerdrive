package identity

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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
	tokenVersion   = "v2" // 签发只用 v2；校验只读兼容 v1
	tokenVersionV1 = "v1"
	tokenMsgV2     = "p2pdrive/token/v2\n"
	tokenMsgV1     = "p2pdrive/token/v1\n"
	tokenKeyLabel  = "p2pdrive/token-key/v2"
	offerMsg       = "p2pdrive/offer/v1"
)

// hmacSHA256 计算 HMAC-SHA256(key, msg)。
func hmacSHA256(key, msg []byte) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(msg)
	return mac.Sum(nil)
}

// tokenKey 从节点 seed 派生 share token 专用 HMAC 子密钥（v2）：
// HMAC-SHA256(seed, "p2pdrive/token-key/v2")。Ed25519 签名私钥与 token 的 HMAC 由此分开。
func tokenKey(key *Key) []byte {
	return hmacSHA256(key.seed, []byte(tokenKeyLabel))
}

// TokenID 返回 token 的稳定标识：hex(sha256(token))[:32]（吊销列表按它记，不存 token 原文）。
func TokenID(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])[:32]
}

// issueToken 用派生自节点 seed 的 HMAC 子密钥签发 share token（v2）。
//
// ttl 必须 > 0（不再签发永不过期 token）；scope 为空返回 ErrBadRequest。
// 格式：v2.<base64url(payload)>.<base64url(mac[:16])>
// mac = HMAC-SHA256(tokenKey, "p2pdrive/token/v2\n"+payloadJSON)，取前 16 字节；
// 两段 base64 均用 RawURLEncoding。
func issueToken(key *Key, scope string, ttl time.Duration) (string, error) {
	if scope == "" {
		return "", core.E(core.ErrBadRequest, "empty scope")
	}
	if ttl <= 0 {
		return "", core.E(core.ErrBadRequest, "token ttl must be positive")
	}
	payloadJSON, err := json.Marshal(tokenPayload{S: scope, E: time.Now().Add(ttl).Unix()})
	if err != nil {
		return "", core.E(core.ErrInternal, "marshal: %v", err)
	}
	mac := hmacSHA256(tokenKey(key), []byte(tokenMsgV2+string(payloadJSON)))
	return tokenVersion + "." +
		base64.RawURLEncoding.EncodeToString(payloadJSON) + "." +
		base64.RawURLEncoding.EncodeToString(mac[:16]), nil
}

// verifyToken 校验 share token；任何失败统一返回 ErrUnauthorized（不区分原因）。
// v2：派生密钥 + "p2pdrive/token/v2\n"；v1（旧 token，只读兼容）：seed 直接做 key + "p2pdrive/token/v1\n"，
// 且 v1 的 e=0（永不过期）继续接受。
func verifyToken(key *Key, tok string) (Caller, error) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return Caller{}, core.E(core.ErrUnauthorized, "invalid token")
	}
	var macKey []byte
	var msg string
	switch parts[0] {
	case tokenVersion:
		macKey, msg = tokenKey(key), tokenMsgV2
	case tokenVersionV1:
		macKey, msg = key.seed, tokenMsgV1
	default:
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
	calc := hmacSHA256(macKey, []byte(msg+string(payloadJSON)))
	if len(mac) != 16 || !hmac.Equal(calc[:16], mac) {
		return Caller{}, core.E(core.ErrUnauthorized, "invalid token")
	}
	var p tokenPayload
	if err := json.Unmarshal(payloadJSON, &p); err != nil {
		return Caller{}, core.E(core.ErrUnauthorized, "invalid token")
	}
	// 过期判定：e<0 非法；e==0 只允许旧 v1（永不过期）；e>0 必须晚于当前时间。
	now := time.Now().Unix()
	if p.S == "" || p.E < 0 || (p.E == 0 && parts[0] != tokenVersionV1) || (p.E > 0 && p.E < now) {
		return Caller{}, core.E(core.ErrUnauthorized, "invalid token")
	}
	return Caller{Scope: p.S, ViaPSK: false}, nil
}
