package library_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Hana-ame/peerdrive/core"
	"github.com/Hana-ame/peerdrive/library"
)

func newFixture(t *testing.T) *library.Library {
	t.Helper()
	l, _ := newLib(t)
	colA := core.Collection{Name: "colA", Entries: []core.Entry{
		mkEntry("dir/a.txt", 1, 1),
		mkEntry("dir/b.txt", 2, 2),
		mkEntry("dir/sub/c.txt", 3, 3),
		mkEntry("dir2/d.txt", 4, 4),
		mkEntry("other.txt", 5, 5),
	}}
	colB := core.Collection{Name: "colB", Entries: []core.Entry{
		mkEntry("x.txt", 6, 6),
	}}
	colC := core.Collection{Name: "colC", Entries: []core.Entry{}}
	for _, c := range []core.Collection{colA, colB, colC} {
		if err := l.PutCollection(c); err != nil {
			t.Fatalf("PutCollection %s: %v", c.Name, err)
		}
	}
	return l
}

func wantVersion(scope string, cols []core.Collection) string {
	b, _ := json.Marshal(cols)
	sum := sha256.Sum256([]byte("scope=" + scope + "\n" + string(b)))
	return hex.EncodeToString(sum[:])[:16]
}

func pathsOf(c core.Collection) []string {
	out := make([]string, len(c.Entries))
	for i, e := range c.Entries {
		out[i] = e.Path
	}
	return out
}

func TestSnapshotForAll(t *testing.T) {
	l := newFixture(t)
	snap, err := l.SnapshotFor("all")
	if err != nil {
		t.Fatalf("SnapshotFor(all): %v", err)
	}
	if len(snap.Collections) != 2 {
		t.Fatalf("collections = %d, want 2 (empty colC excluded)", len(snap.Collections))
	}
	if snap.Collections[0].Name != "colA" || snap.Collections[1].Name != "colB" {
		t.Fatalf("collection order = %s,%s", snap.Collections[0].Name, snap.Collections[1].Name)
	}
	if got := pathsOf(snap.Collections[0]); !reflect.DeepEqual(got, []string{
		"dir/a.txt", "dir/b.txt", "dir/sub/c.txt", "dir2/d.txt", "other.txt",
	}) {
		t.Fatalf("colA paths = %v", got)
	}
	if got := pathsOf(snap.Collections[1]); !reflect.DeepEqual(got, []string{"x.txt"}) {
		t.Fatalf("colB paths = %v", got)
	}
	if len(snap.Version) != 16 {
		t.Fatalf("version = %q, want 16 hex", snap.Version)
	}
	if want := wantVersion("all", snap.Collections); snap.Version != want {
		t.Fatalf("version = %q, want %q", snap.Version, want)
	}

	empty, err := l.SnapshotFor("")
	if err != nil {
		t.Fatalf("SnapshotFor(\"\"): %v", err)
	}
	if !reflect.DeepEqual(empty.Collections, snap.Collections) {
		t.Fatalf("\"\" collections differ from all")
	}
	if want := wantVersion("", empty.Collections); empty.Version != want {
		t.Fatalf("\"\" version = %q, want %q", empty.Version, want)
	}
	if empty.Version == snap.Version {
		t.Fatalf("version for \"\" and \"all\" should differ (scope is part of hash)")
	}
}

func TestSnapshotForScopes(t *testing.T) {
	l := newFixture(t)
	cases := []struct {
		scope string
		col   string
		paths []string
	}{
		{"colA", "colA", []string{"dir/a.txt", "dir/b.txt", "dir/sub/c.txt", "dir2/d.txt", "other.txt"}},
		{"colA/dir", "colA", []string{"dir/a.txt", "dir/b.txt", "dir/sub/c.txt"}},
		{"colA/dir/sub", "colA", []string{"dir/sub/c.txt"}},
		{"colA/dir2", "colA", []string{"dir2/d.txt"}},
		{"colA/other.txt", "colA", []string{"other.txt"}},
		{"colB", "colB", []string{"x.txt"}},
	}
	for _, tc := range cases {
		t.Run(tc.scope, func(t *testing.T) {
			snap, err := l.SnapshotFor(tc.scope)
			if err != nil {
				t.Fatalf("SnapshotFor(%q): %v", tc.scope, err)
			}
			if len(snap.Collections) != 1 {
				t.Fatalf("collections = %d, want 1", len(snap.Collections))
			}
			c := snap.Collections[0]
			if c.Name != tc.col {
				t.Fatalf("collection = %q, want %q", c.Name, tc.col)
			}
			if got := pathsOf(c); !reflect.DeepEqual(got, tc.paths) {
				t.Fatalf("paths = %v, want %v", got, tc.paths)
			}
			if want := wantVersion(tc.scope, snap.Collections); snap.Version != want {
				t.Fatalf("version = %q, want %q", snap.Version, want)
			}
		})
	}

	// 前缀不命中但合集存在 → 空快照，不报错，Collections 是 [] 不是 null。
	empty, err := l.SnapshotFor("colA/nope")
	if err != nil {
		t.Fatalf("SnapshotFor(colA/nope): %v", err)
	}
	if empty.Collections == nil || len(empty.Collections) != 0 {
		t.Fatalf("Collections = %#v, want non-nil empty", empty.Collections)
	}
	if b, _ := json.Marshal(empty.Collections); string(b) != "[]" {
		t.Fatalf("empty collections JSON = %s, want []", b)
	}
	if want := wantVersion("colA/nope", empty.Collections); empty.Version != want || len(empty.Version) != 16 {
		t.Fatalf("version = %q, want %q", empty.Version, want)
	}

	// 空合集单独取 → 也不出现在 snapshot 里。
	ec, err := l.SnapshotFor("colC")
	if err != nil {
		t.Fatalf("SnapshotFor(colC): %v", err)
	}
	if len(ec.Collections) != 0 {
		t.Fatalf("empty collection leaked into snapshot: %+v", ec.Collections)
	}
}

func TestSnapshotForErrors(t *testing.T) {
	l := newFixture(t)
	notFound := []string{"missing", "missing/dir"}
	for _, s := range notFound {
		if _, err := l.SnapshotFor(s); core.CodeOf(err) != core.ErrNotFound {
			t.Errorf("SnapshotFor(%q) err = %v, want NOT_FOUND", s, err)
		}
	}
	bad := []string{"../x", "/x", "bad name/x", "colA/", "colA//a", "colA/../x", "colA/dir/../x", "a b"}
	for _, s := range bad {
		if _, err := l.SnapshotFor(s); core.CodeOf(err) != core.ErrBadRequest {
			t.Errorf("SnapshotFor(%q) err = %v, want BAD_REQUEST", s, err)
		}
	}
}

func TestVersionStability(t *testing.T) {
	l := newFixture(t)
	v1, err := l.SnapshotFor("colA/dir")
	if err != nil {
		t.Fatal(err)
	}
	v2, err := l.SnapshotFor("colA/dir")
	if err != nil {
		t.Fatal(err)
	}
	if v1.Version != v2.Version {
		t.Fatalf("version not stable: %q vs %q", v1.Version, v2.Version)
	}
	dir2Before, err := l.SnapshotFor("colA/dir2")
	if err != nil {
		t.Fatal(err)
	}
	allBefore, err := l.SnapshotFor("all")
	if err != nil {
		t.Fatal(err)
	}
	// 改 dir 下任一 entry → "colA/dir" 与 "all" 的 version 变；不相关 scope "colA/dir2" 不变。
	if _, err := l.AddEntry("colA", mkEntry("dir/a.txt", 99, 999)); err != nil {
		t.Fatal(err)
	}
	v3, err := l.SnapshotFor("colA/dir")
	if err != nil {
		t.Fatal(err)
	}
	if v3.Version == v1.Version {
		t.Fatal("version unchanged after entry modification")
	}
	allAfter, err := l.SnapshotFor("all")
	if err != nil {
		t.Fatal(err)
	}
	if allAfter.Version == allBefore.Version {
		t.Fatal("all version unchanged after entry modification")
	}
	dir2After, err := l.SnapshotFor("colA/dir2")
	if err != nil {
		t.Fatal(err)
	}
	if dir2After.Version != dir2Before.Version {
		t.Fatal("unrelated scope version changed")
	}
	// 新增 dir/z.txt → colA/dir 变。
	if _, err := l.AddEntry("colA", mkEntry("dir/z.txt", 42, 42)); err != nil {
		t.Fatal(err)
	}
	v4, err := l.SnapshotFor("colA/dir")
	if err != nil {
		t.Fatal(err)
	}
	if v4.Version == v3.Version {
		t.Fatal("version unchanged after adding entry")
	}
}

func TestVersionExactFormula(t *testing.T) {
	l := newFixture(t)
	snap, err := l.SnapshotFor("colB")
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(snap.Collections)
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	if !strings.HasPrefix(js, `[{"name":"colB","entries":[{"path":"x.txt","sha":"`) {
		t.Fatalf("canonical JSON shape unexpected: %s", js)
	}
	sum := sha256.Sum256([]byte("scope=colB\n" + js))
	want := hex.EncodeToString(sum[:])[:16]
	if snap.Version != want {
		t.Fatalf("version = %q, want %q", snap.Version, want)
	}
}

func TestAllows(t *testing.T) {
	l := newFixture(t)
	shaDirA := mkEntry("dir/a.txt", 1, 1).Sha
	shaDir2D := mkEntry("dir2/d.txt", 4, 4).Sha
	shaB := mkEntry("x.txt", 6, 6).Sha

	if !l.Allows("colA/dir", shaDirA) {
		t.Error("colA/dir should allow dir/a.txt")
	}
	if l.Allows("colA/dir", shaDir2D) {
		t.Error("colA/dir must not allow dir2/d.txt")
	}
	if !l.Allows("colA/dir2", shaDir2D) {
		t.Error("colA/dir2 should allow dir2/d.txt")
	}
	if !l.Allows("all", shaDirA) || !l.Allows("", shaB) {
		t.Error("all/\"\" should allow every shared sha")
	}
	if l.Allows("colB", shaDirA) {
		t.Error("colB must not allow colA's sha")
	}
	if l.Allows("missing", shaDirA) {
		t.Error("missing collection must not allow")
	}
	if l.Allows("bad scope!", shaDirA) {
		t.Error("invalid scope must not allow")
	}
	if l.Allows("colA/dir", core.Hash(strings.Repeat("0", 64))) {
		t.Error("unknown sha must not be allowed")
	}
}

func TestSetScopeAndSnapshot(t *testing.T) {
	dir := t.TempDir()
	l, err := library.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.PutCollection(core.Collection{Name: "colA", Entries: []core.Entry{
		mkEntry("dir/a.txt", 1, 1),
		mkEntry("dir/b.txt", 2, 2),
		mkEntry("dir/sub/c.txt", 3, 3),
		mkEntry("dir2/d.txt", 4, 4),
		mkEntry("other.txt", 5, 5),
	}}); err != nil {
		t.Fatal(err)
	}
	if err := l.PutCollection(core.Collection{Name: "colB", Entries: []core.Entry{mkEntry("x.txt", 6, 6)}}); err != nil {
		t.Fatal(err)
	}

	// 初始 scope：空，Snapshot 为空。
	if s := l.Scope(); s.Roots == nil || len(s.Roots) != 0 {
		t.Fatalf("default Scope = %#v, want non-nil empty roots", s)
	}
	empty := l.Snapshot()
	if empty.Collections == nil || len(empty.Collections) != 0 || len(empty.Version) != 16 {
		t.Fatalf("empty Snapshot = %+v", empty)
	}

	if err := l.SetScope(library.Scope{Roots: []string{"colA/dir", "colB"}}); err != nil {
		t.Fatalf("SetScope: %v", err)
	}
	if got := l.Scope().Roots; !reflect.DeepEqual(got, []string{"colA/dir", "colB"}) {
		t.Fatalf("Scope roots = %v", got)
	}
	// share.json 落在盘上。
	b, err := os.ReadFile(filepath.Join(dir, "share.json"))
	if err != nil {
		t.Fatalf("read share.json: %v", err)
	}
	var sc library.Scope
	if err := json.Unmarshal(b, &sc); err != nil || !reflect.DeepEqual(sc.Roots, []string{"colA/dir", "colB"}) {
		t.Fatalf("share.json = %s (%v)", b, err)
	}
	snap := l.Snapshot()
	if len(snap.Collections) != 2 {
		t.Fatalf("Snapshot collections = %d, want 2", len(snap.Collections))
	}
	if snap.Collections[0].Name != "colA" || snap.Collections[1].Name != "colB" {
		t.Fatalf("Snapshot collection order = %s,%s", snap.Collections[0].Name, snap.Collections[1].Name)
	}
	if got := pathsOf(snap.Collections[0]); !reflect.DeepEqual(got, []string{"dir/a.txt", "dir/b.txt", "dir/sub/c.txt"}) {
		t.Fatalf("Snapshot colA paths = %v", got)
	}
	if want := wantVersion("colA/dir,colB", snap.Collections); snap.Version != want {
		t.Fatalf("Snapshot version = %q, want %q", snap.Version, want)
	}
	if !l.Allows("colA/dir", mkEntry("dir/a.txt", 1, 1).Sha) {
		t.Fatal("Allows(colA/dir) false after SetScope")
	}

	// 多 root 指向同一合集：并集 + 按 Path 去重。
	if err := l.SetScope(library.Scope{Roots: []string{"colA/dir", "colA/dir/sub", "colA/other.txt"}}); err != nil {
		t.Fatalf("SetScope multi: %v", err)
	}
	snap = l.Snapshot()
	if len(snap.Collections) != 1 || snap.Collections[0].Name != "colA" {
		t.Fatalf("multi-root Snapshot = %+v", snap)
	}
	if got := pathsOf(snap.Collections[0]); !reflect.DeepEqual(got, []string{
		"dir/a.txt", "dir/b.txt", "dir/sub/c.txt", "other.txt",
	}) {
		t.Fatalf("multi-root colA paths = %v (want union, dedup, no dir2)", got)
	}
	if want := wantVersion("colA/dir,colA/dir/sub,colA/other.txt", snap.Collections); snap.Version != want {
		t.Fatalf("multi-root version = %q, want %q", snap.Version, want)
	}

	// 重复 root 去重。
	if err := l.SetScope(library.Scope{Roots: []string{"colB", "colB"}}); err != nil {
		t.Fatalf("SetScope dup: %v", err)
	}
	if got := l.Scope().Roots; !reflect.DeepEqual(got, []string{"colB"}) {
		t.Fatalf("dedup roots = %v", got)
	}

	// 非法 SetScope 不改变已有 scope。
	before := l.Scope()
	invalid := []struct {
		roots []string
		code  core.ErrCode
	}{
		{[]string{"nope"}, core.ErrNotFound},
		{[]string{"colB", "nope"}, core.ErrNotFound},
		{[]string{"bad name"}, core.ErrBadRequest},
		{[]string{"colA/"}, core.ErrBadRequest},
		{[]string{""}, core.ErrBadRequest},
		{[]string{"colA/../x"}, core.ErrBadRequest},
	}
	for _, tc := range invalid {
		err := l.SetScope(library.Scope{Roots: tc.roots})
		if core.CodeOf(err) != tc.code {
			t.Errorf("SetScope(%v) err = %v, want %s", tc.roots, err, tc.code)
		}
	}
	if after := l.Scope(); !reflect.DeepEqual(after.Roots, before.Roots) {
		t.Fatalf("scope changed by failed SetScope: %v -> %v", before.Roots, after.Roots)
	}
}

func TestScopeFallbackOnMissingOrCorrupt(t *testing.T) {
	dir := t.TempDir()
	l, err := library.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "share.json")); err != nil {
		t.Fatal(err)
	}
	if s := l.Scope(); s.Roots == nil || len(s.Roots) != 0 {
		t.Fatalf("Scope after remove = %#v", s)
	}
	if err := os.WriteFile(filepath.Join(dir, "share.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if s := l.Scope(); s.Roots == nil || len(s.Roots) != 0 {
		t.Fatalf("Scope after corrupt = %#v", s)
	}
}
