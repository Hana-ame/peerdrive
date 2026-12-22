package library_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hana-ame/peerdrive/core"
	"github.com/Hana-ame/peerdrive/library"
)

func wantCode(t *testing.T, err error, want core.ErrCode) {
	t.Helper()
	if got := core.CodeOf(err); got != want {
		t.Fatalf("err = %v (code %q), want code %q", err, got, want)
	}
}

func TestValidName(t *testing.T) {
	valid := []string{
		"a", "A", "0", "colA", "a.b_c-D", "a1-b2.c3_d4",
		strings.Repeat("a", 64),
	}
	for _, n := range valid {
		if !library.ValidName(n) {
			t.Errorf("ValidName(%q) = false, want true", n)
		}
	}
	invalid := []string{
		"", ".a", "-a", "_a", "a/b", "a b", "中文", "a\\b", "a:b",
		"a\nb", strings.Repeat("a", 65), "a" + strings.Repeat("b", 64),
	}
	for _, n := range invalid {
		if library.ValidName(n) {
			t.Errorf("ValidName(%q) = true, want false", n)
		}
	}
}

func TestValidEntryPath(t *testing.T) {
	cases := []struct {
		name string
		path string
		ok   bool
	}{
		// ---- 合法路径 ----
		{"simple", "a", true},
		{"file", "a.txt", true},
		{"nested", "dir/file.bin", true},
		{"deep", "a/b/c/d.txt", true},
		{"unicode", "中文/报告.pdf", true},
		{"inner space", "a b.txt", true},
		{"dotfile", ".hidden", true},
		{"multi dots", "a.b.c", true},
		{"tilde non-short", "a~b", true},
		{"tilde alpha", "file~abc.txt", true},
		{"console prefix", "CONsole.txt", true},
		{"com10", "com10", true},
		{"lpt0", "lpt0", true},
		{"nul suffix", "nul_", true},
		{"len 1024", strings.Repeat("a", 1024), true},
		{"longish nested", strings.TrimSuffix(strings.Repeat("abc/", 200), "/"), true},

		// ---- 非法路径：空 / 穿越 / 绝对路径 ----
		{"empty", "", false},
		{"dot", ".", false},
		{"dotdot", "..", false},
		{"parent", "../x", false},
		{"nested parent", "a/../b", false},
		{"this dir", "a/./b", false},
		{"abs", "/abs", false},
		{"abs deep", "/etc/passwd", false},
		{"trailing slash", "trail/", false},
		{"double slash", "a//b", false},
		{"only slash", "/", false},
		{"drive abs", "C:/evil", false},
		{"evil dotdot", "a/../../evil", false},

		// ---- 非法路径：反斜杠 / 盘符 / 特殊字符 ----
		{"backslash", `a\b`, false},
		{"win traversal", `a\..\b`, false},
		{"drive relative", "C:evil", false},
		{"colon", "a:b", false},
		{"star", "a*b", false},
		{"question", "a?b", false},
		{"langle", "a<b", false},
		{"rangle", "a>b", false},
		{"quote", `a"b`, false},
		{"pipe", "a|b", false},
		{"nul byte", "a\x00b", false},
		{"ctrl 01", "a\x01b", false},
		{"newline", "a\nb", false},
		{"tab", "a\tb", false},
		{"del 7f", "a\x7fb", false},
		{"ctrl in dir", "dir\x02/x", false},

		// ---- 非法路径：尾随空格 / 点 ----
		{"trailing space", "x ", false},
		{"trailing dot", "a.", false},
		{"seg dot slash", "a./b", false},
		{"dir trailing space", "dir /x", false},
		{"dir trailing dot", "dir./x", false},
		{"space dot", "a. ", false},

		// ---- 非法路径：Windows 保留名（忽略大小写、带扩展名也算）----
		{"con", "con", false},
		{"CON", "CON", false},
		{"con.txt", "con.txt", false},
		{"CON.tar.gz", "CON.tar.gz", false},
		{"prn", "prn", false},
		{"aux.log", "aux.log", false},
		{"nul", "nul", false},
		{"com1", "com1", false},
		{"COM9.txt", "COM9.txt", false},
		{"lpt1", "lpt1", false},
		{"LPT9.log", "LPT9.log", false},
		{"nested reserved", "dir/con.txt/readme", false},

		// ---- 非法路径：8.3 短名 ----
		{"short name", "PROGRA~1", false},
		{"short name ext", "DOCUME~1.TXT", false},
		{"tilde tail", "foo~", false},
		{"tilde only", "~", false},
		{"tilde digit only", "~1", false},
		{"nested short", "a/PROGRA~1/b", false},

		// ---- 非法路径：长度 ----
		{"len 1025", strings.Repeat("a", 1025), false},
		{"too long segments", strings.Repeat("abc/", 300), false},
	}
	if len(cases) < 55 {
		t.Fatalf("table has %d cases, want >= 55", len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := library.ValidEntryPath(tc.path)
			if tc.ok {
				if err != nil {
					t.Fatalf("ValidEntryPath(%q) = %v, want nil", tc.path, err)
				}
				return
			}
			wantCode(t, err, core.ErrBadRequest)
		})
	}
}

func TestSafeDest(t *testing.T) {
	base := t.TempDir()
	out := filepath.Join(base, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}

	good := []struct {
		entry string
		want  string
	}{
		{"f.bin", filepath.Join(out, "f.bin")},
		{"a/b.txt", filepath.Join(out, "a", "b.txt")},
		{"a/b/c/d.bin", filepath.Join(out, "a", "b", "c", "d.bin")},
		{"中文/报告.pdf", filepath.Join(out, "中文", "报告.pdf")},
	}
	for _, tc := range good {
		got, err := library.SafeDest(out, tc.entry)
		if err != nil {
			t.Fatalf("SafeDest(%q): %v", tc.entry, err)
		}
		if got != tc.want {
			t.Fatalf("SafeDest(%q) = %q, want %q", tc.entry, got, tc.want)
		}
	}

	bad := []string{
		"../evil", "a/../../evil", "/abs/path", `a\..\b`, "C:evil",
		"", "..", "a//b", "x ", "con.txt", "a/./b",
	}
	for _, p := range bad {
		got, err := library.SafeDest(out, p)
		if got != "" {
			t.Errorf("SafeDest(%q) returned path %q on error", p, got)
		}
		if core.CodeOf(err) != core.ErrBadRequest {
			t.Errorf("SafeDest(%q) err = %v, want BAD_REQUEST", p, err)
		}
	}

	// 已存在的普通文件可覆盖写：放行。
	if err := os.WriteFile(filepath.Join(out, "existing.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := library.SafeDest(out, "existing.txt"); err != nil || got != filepath.Join(out, "existing.txt") {
		t.Fatalf("SafeDest existing = (%q, %v)", got, err)
	}

	// 目标本身是 symlink → 拒。
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(out, "link.txt")
	if err := os.Symlink(secret, link); err == nil {
		if _, err := library.SafeDest(out, "link.txt"); core.CodeOf(err) != core.ErrBadRequest {
			t.Errorf("SafeDest symlink dest err = %v, want BAD_REQUEST", err)
		}
	} else {
		t.Logf("symlink dest case skipped (cannot create symlink): %v", err)
	}

	// 父目录段是 symlink → 拒（防目录链接把落盘点带出 outDir）。
	dirLink := filepath.Join(out, "sublink")
	if err := os.Symlink(outside, dirLink); err == nil {
		if _, err := library.SafeDest(out, "sublink/f.txt"); core.CodeOf(err) != core.ErrBadRequest {
			t.Errorf("SafeDest symlink parent err = %v, want BAD_REQUEST", err)
		}
	} else {
		t.Logf("symlink parent case skipped (cannot create symlink): %v", err)
	}

	// 空 outDir → BAD_REQUEST。
	if _, err := library.SafeDest("   ", "a.txt"); core.CodeOf(err) != core.ErrBadRequest {
		t.Errorf("SafeDest empty outDir err = %v, want BAD_REQUEST", err)
	}
}
