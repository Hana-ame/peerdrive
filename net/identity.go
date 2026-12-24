// identity.go：传输层身份绑定。
//
//   - 节点身份 = Ed25519 密钥；nodeID = hex(sha256(pub))[:32]（与 identity.Key.NodeID 同算法）。
//   - quic / hy2：TLS 1.3 自签证书用节点 Ed25519 密钥签发；客户端在校验回调里由证书公钥
//     重算 nodeID，必须等于拨号目标的 peerID（identity 层通过 Config.Cert 注入证书）。
//   - classic（WebRTC DTLS）：DTLS 指纹本身由 SDP 的 a=fingerprint 绑定（pion 默认校验）；
//     身份绑定走 ctl 握手的 init 消息：{id, pk, fp, sig}，sig = Ed25519.Sign(sk, "p2pdrive/dtls/v1|<nodeID>|<fp>")，
//     对端校验签名、公钥派生 nodeID、以及 fp 必须等于本端观测到的对端 DTLS 证书 sha256 指纹。
//     浏览器没有节点密钥，可省略这组字段（此时仍由 DTLS + SDP 指纹保护，但没有 nodeID 绑定）。
package net

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/pion/webrtc/v4"
)

const (
	dtlsBindMsg     = "p2pdrive/dtls/v1"
	dtlsFingerprint = "sha-256"
	nodeCertLife    = 10 * 365 * 24 * time.Hour
)

// nodeIDFromPublic 返回 Ed25519 公钥的 nodeID：hex(sha256(pub)) 前 32 个 hex 字符。
func nodeIDFromPublic(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:])[:32]
}

// selfSignedCert 用给定 Ed25519 私钥签一张自签 TLS 证书（quic / hy2 数据面用）。
func selfSignedCert(priv ed25519.PrivateKey) (tls.Certificate, error) {
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return tls.Certificate{}, errors.New("net: not an Ed25519 private key")
	}
	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "p2pd"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(nodeCertLife),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, pub, priv)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}, nil
}

// generateNodeCert 生成一张临时 Ed25519 自签证书（随机私钥）并返回其 nodeID。
// 仅当调用方没有注入 Config.Cert 时使用（临时身份，正常节点由 identity.Key 签发）。
func generateNodeCert() (tls.Certificate, string, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	cert, err := selfSignedCert(priv)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	return cert, nodeIDFromPublic(pub), nil
}

// certNodeID 解析 DER 证书并返回其 Ed25519 公钥派生出的 nodeID；
// 非 Ed25519、非自签（签名与公钥不符）、过期或不可解析都返回错误。
func certNodeID(der []byte) (string, error) {
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return "", fmt.Errorf("net: parse peer certificate: %w", err)
	}
	pub, ok := cert.PublicKey.(ed25519.PublicKey)
	if !ok {
		return "", errors.New("net: peer certificate is not Ed25519")
	}
	if err := cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature); err != nil {
		return "", fmt.Errorf("net: peer certificate is not self-signed: %w", err)
	}
	if now := time.Now(); now.Before(cert.NotBefore) || now.After(cert.NotAfter) {
		return "", errors.New("net: peer certificate expired")
	}
	return nodeIDFromPublic(pub), nil
}

// verifyPeerCert 返回 tls.Config.VerifyPeerCertificate 回调：证书必须是自签 Ed25519 证书，
// 且由公钥派生的 nodeID 等于 expect。expect 为空表示调用方不预期对端身份（无 nodeID 的直连拨号），
// 只校验证书结构。
func verifyPeerCert(expect string) func([][]byte, [][]*x509.Certificate) error {
	return func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
		if len(rawCerts) == 0 {
			return errors.New("net: peer sent no certificate")
		}
		id, err := certNodeID(rawCerts[0])
		if err != nil {
			return err
		}
		if expect != "" && subtle.ConstantTimeCompare([]byte(id), []byte(expect)) != 1 {
			return fmt.Errorf("net: peer identity mismatch: cert nodeID %s, want %s", id, expect)
		}
		return nil
	}
}

// nodeIdentity 是从本端 TLS 证书里取出的 Ed25519 签名身份（classic 指纹绑定用）。
type nodeIdentity struct {
	nodeID string
	priv   ed25519.PrivateKey
}

// identityFromCert 从 tls.Certificate 取 Ed25519 私钥并算出 nodeID。
func identityFromCert(cert tls.Certificate) (*nodeIdentity, error) {
	priv, ok := cert.PrivateKey.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("net: node certificate key is not Ed25519")
	}
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("net: node certificate key is not Ed25519")
	}
	return &nodeIdentity{nodeID: nodeIDFromPublic(pub), priv: priv}, nil
}

// dtlsBindText 是 classic 指纹绑定的待签消息："p2pdrive/dtls/v1|<nodeID>|<fp>"。
func dtlsBindText(nodeID, fp string) []byte {
	return []byte(dtlsBindMsg + "|" + nodeID + "|" + fp)
}

// normalizeFingerprint 把指纹归一化为小写、无分隔符的 hex。
func normalizeFingerprint(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	v = strings.ReplaceAll(v, ":", "")
	v = strings.ReplaceAll(v, " ", "")
	return v
}

// localDTLSFingerprint 返回本端 WebRTC DTLS 证书的 sha256 指纹（归一化 hex）。
func localDTLSFingerprint(pc *webrtc.PeerConnection) string {
	if pc == nil || pc.SCTP() == nil || pc.SCTP().Transport() == nil {
		return ""
	}
	params, err := pc.SCTP().Transport().GetLocalParameters()
	if err != nil {
		return ""
	}
	for _, f := range params.Fingerprints {
		if strings.EqualFold(f.Algorithm, dtlsFingerprint) {
			return normalizeFingerprint(f.Value)
		}
	}
	return ""
}

// remoteDTLSFingerprint 返回对端 WebRTC DTLS 证书的 sha256 指纹（归一化 hex）。
func remoteDTLSFingerprint(pc *webrtc.PeerConnection) string {
	if pc == nil || pc.SCTP() == nil || pc.SCTP().Transport() == nil {
		return ""
	}
	der := pc.SCTP().Transport().GetRemoteCertificate()
	if len(der) == 0 {
		return ""
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

// dtlsIdentity 生成 classic 握手 init 里的身份绑定字段。本端没有可用证书/指纹时返回零值（字段省略）。
func (l *Link) dtlsIdentity(pc *webrtc.PeerConnection) (id, pk, fp, sig string) {
	fp = localDTLSFingerprint(pc)
	if fp == "" {
		return "", "", "", ""
	}
	cert, err := l.certificate()
	if err != nil {
		return "", "", "", ""
	}
	idn, err := identityFromCert(cert)
	if err != nil {
		return "", "", "", ""
	}
	sig = base64.RawURLEncoding.EncodeToString(ed25519.Sign(idn.priv, dtlsBindText(idn.nodeID, fp)))
	pk = base64.RawURLEncoding.EncodeToString(idn.priv.Public().(ed25519.PublicKey))
	return idn.nodeID, pk, fp, sig
}

// verifyDTLSIdentity 校验对端 ctl init 里的指纹绑定。
// wantID 为空表示不预期对端身份；对端完全没带绑定字段（浏览器等无密钥客户端）时返回 nil。
func verifyDTLSIdentity(pc *webrtc.PeerConnection, m ctlMsg, wantID string) error {
	if m.ID == "" && m.PK == "" && m.Fp == "" && m.Sig == "" {
		return nil
	}
	if m.ID == "" || m.PK == "" || m.Fp == "" || m.Sig == "" {
		return errors.New("net: incomplete dtls identity in ctl init")
	}
	pk, err := base64.RawURLEncoding.DecodeString(m.PK)
	if err != nil || len(pk) != ed25519.PublicKeySize {
		return errors.New("net: bad dtls identity public key")
	}
	if got := nodeIDFromPublic(ed25519.PublicKey(pk)); got != m.ID {
		return errors.New("net: dtls identity nodeID does not match its public key")
	}
	if wantID != "" && wantID != m.ID {
		return fmt.Errorf("net: dtls identity %s, want %s", m.ID, wantID)
	}
	sig, err := base64.RawURLEncoding.DecodeString(m.Sig)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("net: bad dtls identity signature")
	}
	if !ed25519.Verify(ed25519.PublicKey(pk), dtlsBindText(m.ID, normalizeFingerprint(m.Fp)), sig) {
		return errors.New("net: bad dtls identity signature")
	}
	if got := remoteDTLSFingerprint(pc); got == "" || got != normalizeFingerprint(m.Fp) {
		return errors.New("net: dtls fingerprint does not match the peer certificate")
	}
	return nil
}
