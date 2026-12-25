// Package identity 是 L1 端口适配层：节点身份（Ed25519）、准入策略（PSK / share token）、
// invite URI 编解码。只 import 标准库与 L0 的 core；不放账号、用户目录、按人吊销。
package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Hana-ame/peerdrive/core"
)

// Key 是节点 Ed25519 身份私钥。seed 是 32 字节私钥种子，与落盘文件里的 32 字节一致；
// 私钥由 seed 经 ed25519.NewKeyFromSeed 派生。
type Key struct {
	seed []byte
	priv ed25519.PrivateKey
}

// keyFromSeed 由 32 字节 seed 构造 Key。
func keyFromSeed(seed []byte) *Key {
	return &Key{seed: seed, priv: ed25519.NewKeyFromSeed(seed)}
}

// LoadOrCreateKey 从 path 读取已存在的密钥文件；文件不存在则生成随机 seed 并落盘。
//
// 文件格式：32 字节 seed 的 hex（64 个小写 hex 字符）+ 末尾换行；文件权限 0600，
// 父目录 0700。已存在但内容损坏时返回错误，不覆盖；新建用 O_EXCL 防止竞态。
func LoadOrCreateKey(path string) (*Key, error) {
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		hexStr := strings.TrimSpace(string(b))
		if len(hexStr) != 64 {
			return nil, core.E(core.ErrBadRequest, "key file: want 64 hex chars")
		}
		seed, err := hex.DecodeString(hexStr)
		if err != nil {
			return nil, core.E(core.ErrBadRequest, "key file: bad hex")
		}
		return keyFromSeed(seed), nil
	case os.IsNotExist(err):
		seed := make([]byte, ed25519.SeedSize)
		if _, err := rand.Read(seed); err != nil {
			return nil, core.E(core.ErrInternal, "rand: %v", err)
		}
		if dir := filepath.Dir(path); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, core.E(core.ErrInternal, "mkdir: %v", err)
			}
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, core.E(core.ErrInternal, "create key: %v", err)
		}
		defer f.Close()
		if _, err := f.WriteString(hex.EncodeToString(seed) + "\n"); err != nil {
			return nil, core.E(core.ErrInternal, "write key: %v", err)
		}
		return keyFromSeed(seed), nil
	default:
		return nil, core.E(core.ErrInternal, "read key: %v", err)
	}
}

// NodeID 返回公钥指纹：hex(sha256(pub)) 的前 32 个 hex 字符。
func (k *Key) NodeID() string {
	sum := sha256.Sum256(k.Public())
	return hex.EncodeToString(sum[:])[:32]
}

// Public 返回 Ed25519 公钥。
func (k *Key) Public() ed25519.PublicKey {
	return k.priv.Public().(ed25519.PublicKey)
}

// Sign 用私钥对 msg 做 Ed25519 签名。
func (k *Key) Sign(msg []byte) []byte {
	return ed25519.Sign(k.priv, msg)
}

// TLSCertificate 用节点 Ed25519 密钥自签一张 TLS 证书（CN=p2pd，有效期 10 年，NotBefore 提前 1 小时容忍时钟偏差）。
// 对端在传输层由证书公钥重算 nodeID 并比对拨号目标（net.verifyPeerCert），
// 从而把 quic / hy2 的 TLS 通道绑定到节点身份；私钥不出本进程。
func (k *Key) TLSCertificate() (tls.Certificate, error) {
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "p2pd"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(10 * 365 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, k.Public(), k.priv)
	if err != nil {
		return tls.Certificate{}, core.E(core.ErrInternal, "tls cert: %v", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k.priv}, nil
}

// NewEphemeralKey 生成不落盘的临时 Ed25519 身份（客户端拨号用）。
func NewEphemeralKey() (*Key, error) {
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return nil, core.E(core.ErrInternal, "rand: %v", err)
	}
	return keyFromSeed(seed), nil
}
