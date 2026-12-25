package identity

import (
	"bytes"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// newTestKey 在临时目录里加载或生成一把节点密钥。
func newTestKey(t *testing.T) *Key {
	t.Helper()
	k, err := LoadOrCreateKey(filepath.Join(t.TempDir(), "key"))
	if err != nil {
		t.Fatalf("LoadOrCreateKey: %v", err)
	}
	return k
}

// offerAuth 复算 OFFER auth 期望值：hex(HMAC-SHA256(secret, offerMsg)[:16])。
func offerAuth(t *testing.T, secret string) string {
	t.Helper()
	mac := hmacSHA256([]byte(secret), []byte(offerMsg))
	return hex.EncodeToString(mac[:16])
}

func TestTokenIssueVerify(t *testing.T) {
	key := newTestKey(t)
	g := NewGate(key, Policy{})
	tok, err := g.IssueToken("all", time.Hour)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	if !strings.HasPrefix(tok, tokenVersion+".") {
		t.Fatalf("token = %q, want %s. prefix", tok, tokenVersion)
	}
	caller, err := g.VerifyToken(tok)
	if err != nil {
		t.Fatalf("VerifyToken: %v", err)
	}
	if caller.Scope != "all" || caller.ViaPSK {
		t.Fatalf("caller = %+v", caller)
	}
}

func TestTokenRejectNonPositiveTTL(t *testing.T) {
	key := newTestKey(t)
	g := NewGate(key, Policy{})
	for _, d := range []time.Duration{0, -time.Second} {
		if _, err := g.IssueToken("read", d); err == nil {
			t.Fatalf("IssueToken(ttl=%v) accepted, want error", d)
		}
	}
	if _, err := g.IssueToken("", time.Hour); err == nil {
		t.Fatal("IssueToken(scope=\"\") accepted, want error")
	}
}

// TestTokenLegacyV1 旧 v1 token（seed 直接做 key、e=0 永不过期）仍能通过校验（只读兼容）。
func TestTokenLegacyV1(t *testing.T) {
	key := newTestKey(t)
	g := NewGate(key, Policy{})
	payload := []byte(`{"s":"read","e":0}`)
	mac := hmacSHA256(key.seed, []byte(tokenMsgV1+string(payload)))
	tok := tokenVersionV1 + "." +
		base64.RawURLEncoding.EncodeToString(payload) + "." +
		base64.RawURLEncoding.EncodeToString(mac[:16])
	caller, err := g.VerifyToken(tok)
	if err != nil {
		t.Fatalf("legacy v1 token rejected: %v", err)
	}
	if caller.Scope != "read" {
		t.Fatalf("caller = %+v", caller)
	}
}

func TestTokenExpired(t *testing.T) {
	key := newTestKey(t)
	g := NewGate(key, Policy{})
	// 手工拼一个 e=过去时间 的合法 v2 签名 token。
	payload := []byte(`{"s":"all","e":1000000000}`)
	mac := hmacSHA256(tokenKey(key), []byte(tokenMsgV2+string(payload)))
	tok := tokenVersion + "." +
		base64.RawURLEncoding.EncodeToString(payload) + "." +
		base64.RawURLEncoding.EncodeToString(mac[:16])
	if _, err := g.VerifyToken(tok); err == nil {
		t.Fatal("expired token accepted")
	}
	// v2 的 e=0 也不接受（只有旧 v1 兼容永不过期）。
	payload0 := []byte(`{"s":"all","e":0}`)
	mac0 := hmacSHA256(tokenKey(key), []byte(tokenMsgV2+string(payload0)))
	tok0 := tokenVersion + "." +
		base64.RawURLEncoding.EncodeToString(payload0) + "." +
		base64.RawURLEncoding.EncodeToString(mac0[:16])
	if _, err := g.VerifyToken(tok0); err == nil {
		t.Fatal("v2 token with e=0 accepted")
	}
}

func TestTokenTamperedPayload(t *testing.T) {
	key := newTestKey(t)
	g := NewGate(key, Policy{})
	tok, _ := g.IssueToken("all", time.Hour)
	parts := strings.Split(tok, ".")
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	p := []byte(payload)
	p[7] = 'x' // 改 payload 一位，HMAC 必然不匹配
	tampered := parts[0] + "." + base64.RawURLEncoding.EncodeToString(p) + "." + parts[2]
	if _, err := g.VerifyToken(tampered); err == nil {
		t.Fatal("tampered payload accepted")
	}
}

func TestTokenTamperedMAC(t *testing.T) {
	key := newTestKey(t)
	g := NewGate(key, Policy{})
	tok, _ := g.IssueToken("all", time.Hour)
	parts := strings.Split(tok, ".")
	mac := []byte(parts[2])
	if mac[0] == 'A' {
		mac[0] = 'B'
	} else {
		mac[0] = 'A'
	}
	tampered := parts[0] + "." + parts[1] + "." + string(mac)
	if _, err := g.VerifyToken(tampered); err == nil {
		t.Fatal("tampered mac accepted")
	}
}

func TestTokenMalformed(t *testing.T) {
	key := newTestKey(t)
	g := NewGate(key, Policy{})
	tok, _ := g.IssueToken("all", time.Hour)
	parts := strings.Split(tok, ".")
	bad := []string{
		"v2." + parts[1],                  // 缺段
		"v2." + parts[1] + ".b.c",         // 多段
		"v9." + parts[1] + "." + parts[2], // 前缀错
		"v2.!!!." + parts[2],              // payload 解码失败
	}
	for _, b := range bad {
		if _, err := g.VerifyToken(b); err == nil {
			t.Fatalf("malformed token accepted: %q", b)
		}
	}
}

func TestTokenWrongKey(t *testing.T) {
	key := newTestKey(t)
	g := NewGate(key, Policy{})
	other := newTestKey(t)
	gOther := NewGate(other, Policy{})
	tok, _ := g.IssueToken("all", time.Hour)
	if _, err := gOther.VerifyToken(tok); err == nil {
		t.Fatal("token signed by another key accepted")
	}
}

// TestTokenRevoke 吊销后 verify 立即失败；吊销集落盘，可由新 Gate 重新载入。
func TestTokenRevoke(t *testing.T) {
	key := newTestKey(t)
	revFile := filepath.Join(t.TempDir(), "revoked.txt")
	g := NewGate(key, Policy{})
	if err := g.SetRevokedFile(revFile); err != nil {
		t.Fatalf("SetRevokedFile: %v", err)
	}
	tok, err := g.IssueToken("colA", time.Hour)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	other, _ := g.IssueToken("colB", time.Hour)
	if _, err := g.VerifyToken(tok); err != nil {
		t.Fatalf("VerifyToken before revoke: %v", err)
	}
	if err := g.RevokeToken(tok); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if _, err := g.VerifyToken(tok); err == nil {
		t.Fatal("revoked token accepted")
	}
	if _, err := g.VerifyToken(other); err != nil {
		t.Fatalf("unrelated token rejected after revoke: %v", err)
	}
	if _, err := g.AdmitHello("", tok); err == nil {
		t.Fatal("revoked token admitted at hello")
	}
	// 重启：新 Gate 从同一文件载入吊销集。
	g2 := NewGate(key, Policy{})
	if err := g2.SetRevokedFile(revFile); err != nil {
		t.Fatalf("SetRevokedFile (reload): %v", err)
	}
	if _, err := g2.VerifyToken(tok); err == nil {
		t.Fatal("revoked token accepted after reload")
	}
	if _, err := g2.VerifyToken(other); err != nil {
		t.Fatalf("unrelated token rejected after reload: %v", err)
	}
	if err := g.RevokeToken(""); err == nil {
		t.Fatal("empty token revoked, want error")
	}
}

func TestInviteRoundtripFull(t *testing.T) {
	in := Invite{
		NodeID:  strings.Repeat("a", 32),
		Signal:  "wss://broker.example.com:443",
		Token:   "v2.eyJhIjox.abc",
		Proto:   "classic",
		Direct:  "203.0.113.5:9000",
		Directs: []string{"203.0.113.5:9000"},
	}
	got, err := ParseInvite(in.String())
	if err != nil {
		t.Fatalf("ParseInvite: %v", err)
	}
	if !reflect.DeepEqual(got, in) {
		t.Fatalf("roundtrip = %+v, want %+v", got, in)
	}
}

// TestInviteProtoParam：p= 合法值（quic|hy2|classic）往返，非法值解析失败。
func TestInviteProtoParam(t *testing.T) {
	for _, p := range []string{"quic", "hy2", "classic"} {
		uri := Invite{NodeID: strings.Repeat("c", 32), Proto: p}.String()
		if !strings.Contains(uri, "p="+p) {
			t.Fatalf("invite %q missing p=%s", uri, p)
		}
		got, err := ParseInvite(uri)
		if err != nil || got.Proto != p {
			t.Fatalf("ParseInvite(%q) = %+v, %v; want proto %s", uri, got, err, p)
		}
	}
	if _, err := ParseInvite("p2pdrive://" + strings.Repeat("c", 32) + "?p=sctp"); err == nil {
		t.Fatal("bad p= accepted")
	}
}

func TestInviteRoundtripMultiDirect(t *testing.T) {
	in := Invite{
		NodeID:  strings.Repeat("b", 32),
		Signal:  "wss://broker.example.com:443",
		Token:   "v1.eyJhIjox.abc",
		Directs: []string{"192.168.1.10:9000", "10.0.0.5:9000", "[fe80::1]:9000"},
	}
	uri := in.String()
	if strings.Count(uri, "d=") != 3 {
		t.Fatalf("expected 3 repeated d= params, got %q", uri)
	}
	got, err := ParseInvite(uri)
	if err != nil {
		t.Fatalf("ParseInvite: %v", err)
	}
	want := in
	want.Direct = in.Directs[0]
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("roundtrip = %+v, want %+v", got, want)
	}
	// 去重保序
	dupURI := "p2pdrive://" + in.NodeID + "?d=192.168.1.10:9000&d=&d=10.0.0.5:9000&d=192.168.1.10:9000"
	gotDup, err := ParseInvite(dupURI)
	if err != nil {
		t.Fatalf("ParseInvite dup: %v", err)
	}
	wantDirects := []string{"192.168.1.10:9000", "10.0.0.5:9000"}
	if !reflect.DeepEqual(gotDup.Directs, wantDirects) || gotDup.Direct != "192.168.1.10:9000" {
		t.Fatalf("dedup = %+v, want %v", gotDup, wantDirects)
	}
}

func TestInviteRoundtripMinimal(t *testing.T) {
	in := Invite{NodeID: strings.Repeat("f", 32)}
	got, err := ParseInvite(in.String())
	if err != nil {
		t.Fatalf("ParseInvite: %v", err)
	}
	if !reflect.DeepEqual(got, in) {
		t.Fatalf("roundtrip = %+v, want %+v", got, in)
	}
}

func TestInviteBad(t *testing.T) {
	bad := []string{
		"http://" + strings.Repeat("a", 32),               // 错 scheme
		"p2pdrive://" + strings.Repeat("a", 32) + ":1234", // 带端口
		"p2pdrive://" + strings.Repeat("a", 31),           // host 非 32 位
		"p2pdrive://" + strings.Repeat("A", 32),           // 大写 hex
		"p2pdrive://" + strings.Repeat("z", 32),           // 非 hex
		"p2pdrive://" + strings.Repeat("a", 32) + "/path", // 带 path
		"", // 空串
	}
	for _, b := range bad {
		if _, err := ParseInvite(b); err == nil {
			t.Fatalf("bad invite accepted: %q", b)
		}
	}
}

func TestCheckOfferAuth(t *testing.T) {
	g := NewGate(newTestKey(t), Policy{Secret: "s3cret"})
	meta := "p2pd/1;proto=quic;auth=" + offerAuth(t, "s3cret")
	if err := g.CheckOffer(meta); err != nil {
		t.Fatalf("valid auth rejected: %v", err)
	}
}

func TestCheckOfferWrongAuth(t *testing.T) {
	g := NewGate(newTestKey(t), Policy{Secret: "s3cret"})
	meta := "p2pd/1;proto=quic;auth=" + strings.Repeat("0", 32)
	if err := g.CheckOffer(meta); err == nil {
		t.Fatal("wrong auth accepted")
	}
}

func TestCheckOfferEmptySecret(t *testing.T) {
	g := NewGate(newTestKey(t), Policy{})
	meta := "p2pd/1;proto=quic;auth=" + strings.Repeat("a", 32)
	if err := g.CheckOffer(meta); err == nil {
		t.Fatal("auth without secret accepted")
	}
}

func TestCheckOfferNoAuth(t *testing.T) {
	g := NewGate(newTestKey(t), Policy{Secret: "s3cret"})
	if err := g.CheckOffer("p2pd/1;proto=hy2"); err != nil {
		t.Fatalf("no-auth offer rejected: %v", err)
	}
}

func TestCheckOfferBadSyntax(t *testing.T) {
	g := NewGate(newTestKey(t), Policy{Secret: "s3cret"})
	bad := []string{
		"p2pd/2;proto=quic",
		"p2pd/1",
		"p2pd/1;proto=sctp",
		"garbage",
		"p2pd/1;proto=quic;auth",
	}
	for _, b := range bad {
		if err := g.CheckOffer(b); err == nil {
			t.Fatalf("bad meta accepted: %q", b)
		}
	}
}

func TestAdmitHelloToken(t *testing.T) {
	g := NewGate(newTestKey(t), Policy{})
	tok, _ := g.IssueToken("read:docs", time.Hour)
	caller, err := g.AdmitHello("", tok)
	if err != nil {
		t.Fatalf("AdmitHello: %v", err)
	}
	if caller.Scope != "read:docs" || caller.ViaPSK {
		t.Fatalf("caller = %+v", caller)
	}
}

func TestAdmitHelloPSK(t *testing.T) {
	g := NewGate(newTestKey(t), Policy{Secret: "pw"})
	meta := "p2pd/1;proto=quic;auth=" + offerAuth(t, "pw")
	caller, err := g.AdmitHello(meta, "")
	if err != nil {
		t.Fatalf("AdmitHello: %v", err)
	}
	if !caller.ViaPSK || caller.Scope != "all" {
		t.Fatalf("caller = %+v", caller)
	}
}

func TestAdmitHelloNoAuthReject(t *testing.T) {
	g := NewGate(newTestKey(t), Policy{Secret: "pw"})
	if _, err := g.AdmitHello("p2pd/1;proto=quic", ""); err == nil {
		t.Fatal("no-token no-auth session accepted")
	}
}

func TestAdmitHelloOpen(t *testing.T) {
	g := NewGate(newTestKey(t), Policy{Open: true})
	caller, err := g.AdmitHello("p2pd/1;proto=quic", "")
	if err != nil {
		t.Fatalf("AdmitHello: %v", err)
	}
	if caller.ViaPSK || caller.Scope != "all" {
		t.Fatalf("caller = %+v", caller)
	}
}

func TestKeyLoadOrCreate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "key")
	k, err := LoadOrCreateKey(path)
	if err != nil {
		t.Fatalf("LoadOrCreateKey: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read key file: %v", err)
	}
	if !strings.HasSuffix(string(raw), "\n") {
		t.Fatal("key file must end with newline")
	}
	hexStr := strings.TrimSpace(string(raw))
	if len(hexStr) != 64 {
		t.Fatalf("hex len = %d, want 64", len(hexStr))
	}
	if _, err := hex.DecodeString(hexStr); err != nil {
		t.Fatalf("hex decode: %v", err)
	}

	k2, err := LoadOrCreateKey(path)
	if err != nil {
		t.Fatalf("reload LoadOrCreateKey: %v", err)
	}
	if k2.NodeID() != k.NodeID() {
		t.Fatal("reloaded NodeID mismatch")
	}

	msg := []byte("hello identity")
	if !ed25519.Verify(k.Public(), msg, k.Sign(msg)) {
		t.Fatal("ed25519 verify failed")
	}

	if runtime.GOOS != "windows" {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("perm = %o, want 0600", st.Mode().Perm())
		}
	}

	// 已存在但损坏 → 报错且不覆盖。
	if err := os.WriteFile(path, []byte("not-hex\n"), 0o600); err != nil {
		t.Fatalf("write corrupt: %v", err)
	}
	if _, err := LoadOrCreateKey(path); err == nil {
		t.Fatal("corrupt key file accepted")
	}
}

func TestAdmitHelloDirectMeta(t *testing.T) {
	g := NewGate(newTestKey(t), Policy{Secret: "pw"})

	// 直连 PSK：带合法 auth= 与 direct=1，免 token 应放行且 ViaPSK=true。
	metaPSK := "p2pd/1;proto=quic;auth=" + offerAuth(t, "pw") + ";direct=1"
	caller, err := g.AdmitHello(metaPSK, "")
	if err != nil {
		t.Fatalf("AdmitHello direct PSK failed: %v", err)
	}
	if !caller.ViaPSK || caller.Scope != "all" {
		t.Fatalf("direct PSK caller = %+v, want ViaPSK=true Scope=all", caller)
	}

	// 直连无 auth=：无 token 必须拒绝；带合法 token 必须放行且 ViaPSK=false。
	metaNoAuth := "p2pd/1;proto=quic;direct=1"
	if _, err := g.AdmitHello(metaNoAuth, ""); err == nil {
		t.Fatal("direct session without auth or token accepted")
	}
	tok, err := g.IssueToken("colA", time.Hour)
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	caller, err = g.AdmitHello(metaNoAuth, tok)
	if err != nil {
		t.Fatalf("AdmitHello direct token failed: %v", err)
	}
	if caller.ViaPSK || caller.Scope != "colA" {
		t.Fatalf("direct token caller = %+v, want ViaPSK=false Scope=colA", caller)
	}

	// 回归：旧版非法 ";direct"（缺 '='）即使带 Secret 也不能被当作 PSK 放行。
	if _, err := g.AdmitHello("p2pd/1;proto=quic;direct", ""); err == nil {
		t.Fatal("malformed ;direct without '=' accepted")
	}
}

// TestKeyTLSCertificate：节点证书公钥 == 节点公钥、自签可验，临时身份各不同。
func TestKeyTLSCertificate(t *testing.T) {
	key := newTestKey(t)
	cert, err := key.TLSCertificate()
	if err != nil {
		t.Fatalf("TLSCertificate: %v", err)
	}
	if len(cert.Certificate) != 1 {
		t.Fatalf("cert chain len = %d", len(cert.Certificate))
	}
	parsed, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	pub, ok := parsed.PublicKey.(ed25519.PublicKey)
	if !ok || !bytes.Equal(pub, key.Public()) {
		t.Fatal("certificate public key does not match node key")
	}
	if err := parsed.CheckSignature(parsed.SignatureAlgorithm, parsed.RawTBSCertificate, parsed.Signature); err != nil {
		t.Fatalf("certificate is not self-signed: %v", err)
	}
	e1, err := NewEphemeralKey()
	if err != nil {
		t.Fatalf("NewEphemeralKey: %v", err)
	}
	e2, _ := NewEphemeralKey()
	if e1.NodeID() == e2.NodeID() || e1.NodeID() == key.NodeID() {
		t.Fatal("ephemeral keys must be distinct")
	}
}
