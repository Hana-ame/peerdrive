package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/Hana-ame/peerdrive/core"
	"github.com/Hana-ame/peerdrive/identity"
	"github.com/Hana-ame/peerdrive/rpc"
)

// TestRunExitCodes 覆盖 cmd/p2pdrive 的子命令分发 / flag 解析 / 退出码（在 CI 的 go test 里跑）。
func TestRunExitCodes(t *testing.T) {
	tmp := t.TempDir()
	cases := []struct {
		name string
		args []string
		want int
	}{
		{"no args", nil, exitUsage},
		{"unknown command", []string{"nope"}, exitUsage},
		{"help", []string{"--help"}, exitOK},
		{"id ok", []string{"id", "--storage", filepath.Join(tmp, "id")}, exitOK},
		{"id extra arg", []string{"id", "extra"}, exitUsage},
		{"unknown flag", []string{"id", "--nope"}, exitUsage},
		{"ingest missing collection", []string{"ingest", "file.bin"}, exitUsage},
		{"ingest flag after positional", []string{"ingest", filepath.Join(tmp, "missing.bin"), "--collection", "colA", "--storage", filepath.Join(tmp, "ing")}, exitError},
		{"ingest ref missing file", []string{"ingest", filepath.Join(tmp, "missing-ref.bin"), "--collection", "colA", "--ref", "--storage", filepath.Join(tmp, "ing")}, exitError},
		{"ingest bad collection", []string{"ingest", filepath.Join(tmp, "missing.bin"), "--collection", "bad/name", "--storage", filepath.Join(tmp, "ing")}, exitUsage},
		{"share removed", []string{"share", "show", "--storage", filepath.Join(tmp, "share")}, exitUsage},
		{"token missing scope", []string{"token"}, exitUsage},
		{"token ok", []string{"token", "--scope", "colA", "--ttl", "1h", "--storage", filepath.Join(tmp, "token")}, exitOK},
		{"serve hy2 no bandwidth", []string{"serve", "--proto", "hy2"}, exitUsage},
		{"serve invalid proto", []string{"serve", "--proto", "nope", "--storage", filepath.Join(tmp, "serve"), "--api", "127.0.0.1:0"}, exitError},
		{"ls missing uri", []string{"ls"}, exitUsage},
		{"ls bad uri", []string{"ls", "p2pdrive://x", "--json"}, exitError},
		{"ls bad uri with secret flag", []string{"ls", "p2pdrive://x", "--secret", "s3cret"}, exitError},
		{"pull missing path", []string{"pull", "p2pdrive://x"}, exitUsage},
		{"pull bad uri", []string{"pull", "p2pdrive://x", "colA/a.bin", "--out", filepath.Join(tmp, "out")}, exitError},
		{"pull bad uri with secret flag", []string{"pull", "p2pdrive://x", "colA/a.bin", "--out", filepath.Join(tmp, "out"), "--secret", "s3cret"}, exitError},
		{"manifest missing sha", []string{"manifest"}, exitUsage},
		{"manifest bad sha", []string{"manifest", "abc", "--storage", filepath.Join(tmp, "manifest")}, exitError},
		{"segments missing sha", []string{"segments"}, exitUsage},
		{"segments bad sha", []string{"segments", "abc", "--storage", filepath.Join(tmp, "segments")}, exitError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := run(tc.args); got != tc.want {
				t.Fatalf("run(%v) = %d, want %d", tc.args, got, tc.want)
			}
		})
	}
}

func TestCoreCommands(t *testing.T) {
	tmp := t.TempDir()
	storage := filepath.Join(tmp, "store")
	if got := run([]string{"id", "--storage", storage}); got != exitOK {
		t.Fatalf("id exit=%d, want %d", got, exitOK)
	}
	src := filepath.Join(tmp, "a.txt")
	if err := os.WriteFile(src, []byte("hello peerdrive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := run([]string{"ingest", src, "--storage", storage, "--collection", "colA", "--path", "dir/a.txt"}); got != exitOK {
		t.Fatalf("ingest exit=%d, want %d", got, exitOK)
	}
	refSrc := filepath.Join(tmp, "ref.bin")
	if err := os.WriteFile(refSrc, []byte("referenced bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := run([]string{"ingest", refSrc, "--collection", "colA", "--path", "ref/ref.bin", "--ref", "--storage", storage}); got != exitOK {
		t.Fatalf("ingest --ref exit=%d, want %d", got, exitOK)
	}
	sum := sha256.Sum256([]byte("hello peerdrive"))
	fileSha := hex.EncodeToString(sum[:])
	if got := run([]string{"manifest", fileSha, "--storage", storage}); got != exitOK {
		t.Fatalf("manifest exit=%d, want %d", got, exitOK)
	}
	if got := run([]string{"manifest", fileSha, "--json", "--storage", storage}); got != exitOK {
		t.Fatalf("manifest --json exit=%d, want %d", got, exitOK)
	}
	if got := run([]string{"segments", fileSha, "--storage", storage}); got != exitOK {
		t.Fatalf("segments exit=%d, want %d", got, exitOK)
	}
	if got := run([]string{"token", "--storage", storage, "--scope", "colA", "--ttl", "1h", "--signal", "wss://signal.example/peerjs"}); got != exitOK {
		t.Fatalf("token exit=%d, want %d", got, exitOK)
	}
}

func countBlobFiles(t *testing.T, root string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			n++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return n
}

func TestIngestDefaultsToInPlaceRef(t *testing.T) {
	tmp := t.TempDir()
	storage := filepath.Join(tmp, "store")
	src := filepath.Join(tmp, "movie.bin")
	if err := os.WriteFile(src, []byte("keep me in place"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := run([]string{"ingest", src, "--storage", storage, "--collection", "media", "--path", "movies/movie.bin"}); got != exitOK {
		t.Fatalf("default ingest exit=%d, want %d", got, exitOK)
	}
	if n := countBlobFiles(t, filepath.Join(storage, "blobs")); n != 0 {
		t.Fatalf("default ingest created %d blob file(s), want 0 (in-place ref)", n)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("source file missing after default ingest: %v", err)
	}

	copySrc := filepath.Join(tmp, "copy.bin")
	if err := os.WriteFile(copySrc, []byte("copy me into cas"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := run([]string{"ingest", copySrc, "--storage", storage, "--collection", "media", "--path", "movies/copy.bin", "--copy"}); got != exitOK {
		t.Fatalf("--copy ingest exit=%d, want %d", got, exitOK)
	}
	if n := countBlobFiles(t, filepath.Join(storage, "blobs")); n != 1 {
		t.Fatalf("--copy ingest created %d blob file(s), want 1", n)
	}
}

func TestDefaultStorage(t *testing.T) {
	t.Setenv("P2PDRIVE_STORAGE", "/tmp/pd-test")
	if got := defaultStorage(); got != "/tmp/pd-test" {
		t.Fatalf("defaultStorage() = %q, want /tmp/pd-test", got)
	}
}

func TestDefaultSignal(t *testing.T) {
	t.Setenv("P2PDRIVE_SIGNAL", "")
	if got := defaultSignal(); got != defaultSignalURL {
		t.Fatalf("defaultSignal() = %q, want %q", got, defaultSignalURL)
	}
	t.Setenv("P2PDRIVE_SIGNAL", "wss://signal.example/peerjs")
	if got := defaultSignal(); got != "wss://signal.example/peerjs" {
		t.Fatalf("defaultSignal() env = %q", got)
	}
}

func TestEnvDefault(t *testing.T) {
	t.Setenv("P2PDRIVE_SIGNAL", "")
	if got := envDefault("P2PDRIVE_SIGNAL", "fallback"); got != "fallback" {
		t.Fatalf("envDefault fallback = %q", got)
	}
	t.Setenv("P2PDRIVE_SIGNAL", "wss://signal.example")
	if got := envDefault("P2PDRIVE_SIGNAL", "fallback"); got != "wss://signal.example" {
		t.Fatalf("envDefault env = %q", got)
	}
}

func TestCmdTokenMultiDirect(t *testing.T) {
	storage := filepath.Join(t.TempDir(), "node")
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	code := run([]string{
		"token",
		"--storage", storage,
		"--scope", "media",
		"--signal", "",
		"--direct", "192.168.1.10:9000",
		"--direct", "10.0.0.5:9000",
	})
	_ = w.Close()
	os.Stdout = oldStdout
	var out strings.Builder
	buf := make([]byte, 4096)
	for {
		n, rerr := r.Read(buf)
		if n > 0 {
			out.Write(buf[:n])
		}
		if rerr != nil {
			break
		}
	}
	_ = r.Close()
	if code != exitOK {
		t.Fatalf("token --direct exit=%d, want %d (out=%q)", code, exitOK, out.String())
	}
	var inviteURI string
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(line, "invite: ") {
			inviteURI = strings.TrimPrefix(line, "invite: ")
		}
	}
	if inviteURI == "" {
		t.Fatalf("missing invite line in output: %q", out.String())
	}
	inv, err := identity.ParseInvite(inviteURI)
	if err != nil {
		t.Fatalf("ParseInvite(%q): %v", inviteURI, err)
	}
	want := []string{"192.168.1.10:9000", "10.0.0.5:9000"}
	if !reflect.DeepEqual(inv.Directs, want) || inv.Direct != want[0] {
		t.Fatalf("inv.Directs = %v (Direct=%q), want %v", inv.Directs, inv.Direct, want)
	}
}

func TestPeerRegistryLiveClients(t *testing.T) {
	reg := newPeerRegistry()
	sha := core.Hash(strings.Repeat("a", 64))
	c1 := &rpc.Client{}
	c2 := &rpc.Client{}
	rc1 := reg.add(sha, c1)
	rc2 := reg.add(sha, c2)

	// 最新注册的活跃连接排在前面
	got := reg.liveClients(sha)
	if len(got) != 2 || got[0] != c2 || got[1] != c1 {
		t.Fatalf("liveClients = %v, want [c2 c1]", got)
	}
	// remove 会先标 closed 并摘除，不影响同 sha 下的其它活跃连接
	reg.remove(sha, rc2)
	got = reg.liveClients(sha)
	if len(got) != 1 || got[0] != c1 {
		t.Fatalf("after remove(rc2): liveClients = %v, want [c1]", got)
	}
	reg.remove(sha, rc1)
	if got := reg.liveClients(sha); len(got) != 0 {
		t.Fatalf("after remove(rc1): liveClients = %v, want empty", got)
	}
}

func TestPeerRegistryConcurrentAndEmpty(t *testing.T) {
	reg := newPeerRegistry()
	sha := core.Hash(strings.Repeat("b", 64))
	ctx := context.Background()

	if _, err := reg.Open(ctx, sha, 0); core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("Open empty err = %v, want NOT_FOUND", err)
	}
	if _, err := reg.FetchManifest(ctx, sha); core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("FetchManifest empty err = %v, want NOT_FOUND", err)
	}
	if _, err := reg.OpenChunk(ctx, sha, 0); core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("OpenChunk empty err = %v, want NOT_FOUND", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				rc := reg.add(sha, &rpc.Client{})
				_ = reg.liveClients(sha)
				reg.remove(sha, rc)
			}
		}()
	}
	wg.Wait()
	if got := reg.liveClients(sha); len(got) != 0 {
		t.Fatalf("after concurrent add/remove: liveClients = %d, want 0", len(got))
	}
}
