package library_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/Hana-ame/peerdrive/core"
	"github.com/Hana-ame/peerdrive/library"
)

func newLib(t *testing.T) (*library.Library, string) {
	t.Helper()
	dir := t.TempDir()
	l, err := library.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return l, dir
}

func mkEntry(path string, seed byte, size int64) core.Entry {
	sum := sha256.Sum256([]byte{seed})
	return core.Entry{Path: path, Sha: core.Hash(hex.EncodeToString(sum[:])), Size: size}
}

func TestPutGetCollection(t *testing.T) {
	l, _ := newLib(t)
	in := core.Collection{Name: "docs", Entries: []core.Entry{
		mkEntry("b.txt", 2, 20),
		mkEntry("dir/x.bin", 3, 30),
		mkEntry("a.txt", 1, 10),
	}}
	if err := l.PutCollection(in); err != nil {
		t.Fatalf("PutCollection: %v", err)
	}
	got, err := l.GetCollection("docs")
	if err != nil {
		t.Fatalf("GetCollection: %v", err)
	}
	if got.Name != "docs" || len(got.Entries) != 3 {
		t.Fatalf("GetCollection = %+v", got)
	}
	wantPaths := []string{"a.txt", "b.txt", "dir/x.bin"}
	for i, p := range wantPaths {
		if got.Entries[i].Path != p {
			t.Fatalf("entries[%d].Path = %q, want %q", i, got.Entries[i].Path, p)
		}
	}
	// 全量替换：再次 Put 只剩新 entries。
	if err := l.PutCollection(core.Collection{Name: "docs", Entries: []core.Entry{mkEntry("only.txt", 9, 9)}}); err != nil {
		t.Fatalf("PutCollection replace: %v", err)
	}
	got, err = l.GetCollection("docs")
	if err != nil {
		t.Fatalf("GetCollection after replace: %v", err)
	}
	if len(got.Entries) != 1 || got.Entries[0].Path != "only.txt" {
		t.Fatalf("replace result = %+v", got)
	}
	// 空 entries 也合法，读回非 nil。
	if err := l.PutCollection(core.Collection{Name: "empty"}); err != nil {
		t.Fatalf("PutCollection empty: %v", err)
	}
	empty, err := l.GetCollection("empty")
	if err != nil {
		t.Fatalf("GetCollection empty: %v", err)
	}
	if empty.Entries == nil || len(empty.Entries) != 0 {
		t.Fatalf("empty entries = %#v, want non-nil empty", empty.Entries)
	}
}

func TestPutCollectionValidation(t *testing.T) {
	l, _ := newLib(t)
	good := mkEntry("a.txt", 1, 1)

	if err := l.PutCollection(core.Collection{Name: "../evil", Entries: []core.Entry{good}}); core.CodeOf(err) != core.ErrBadRequest {
		t.Errorf("invalid name err = %v, want BAD_REQUEST", err)
	}
	if err := l.PutCollection(core.Collection{Name: "-bad", Entries: []core.Entry{good}}); core.CodeOf(err) != core.ErrBadRequest {
		t.Errorf("invalid name2 err = %v, want BAD_REQUEST", err)
	}
	if err := l.PutCollection(core.Collection{Name: "ok", Entries: []core.Entry{mkEntry("../x", 1, 1)}}); core.CodeOf(err) != core.ErrBadRequest {
		t.Errorf("invalid path err = %v, want BAD_REQUEST", err)
	}
	badSha := core.Entry{Path: "a.txt", Sha: "zz", Size: 1}
	if err := l.PutCollection(core.Collection{Name: "ok", Entries: []core.Entry{badSha}}); core.CodeOf(err) != core.ErrBadRequest {
		t.Errorf("invalid sha err = %v, want BAD_REQUEST", err)
	}
	neg := good
	neg.Size = -1
	if err := l.PutCollection(core.Collection{Name: "ok", Entries: []core.Entry{neg}}); core.CodeOf(err) != core.ErrBadRequest {
		t.Errorf("negative size err = %v, want BAD_REQUEST", err)
	}
	dup := core.Collection{Name: "ok", Entries: []core.Entry{good, good}}
	if err := l.PutCollection(dup); core.CodeOf(err) != core.ErrBadRequest {
		t.Errorf("duplicate path err = %v, want BAD_REQUEST", err)
	}
	if _, err := l.GetCollection("ok"); core.CodeOf(err) != core.ErrNotFound {
		t.Errorf("failed PutCollection must not create collection: %v", err)
	}
	if _, err := l.GetCollection("../evil"); core.CodeOf(err) != core.ErrBadRequest {
		t.Errorf("GetCollection invalid name err = %v, want BAD_REQUEST", err)
	}
	if _, err := l.GetCollection("nope"); core.CodeOf(err) != core.ErrNotFound {
		t.Errorf("GetCollection missing err = %v, want NOT_FOUND", err)
	}
}

func TestAddEntry(t *testing.T) {
	l, _ := newLib(t)
	// 合集不存在则建。
	c, err := l.AddEntry("newcol", mkEntry("b.txt", 2, 2))
	if err != nil {
		t.Fatalf("AddEntry create: %v", err)
	}
	if c.Name != "newcol" || len(c.Entries) != 1 || c.Entries[0].Path != "b.txt" {
		t.Fatalf("AddEntry create result = %+v", c)
	}
	if _, err := l.AddEntry("newcol", mkEntry("a.txt", 1, 1)); err != nil {
		t.Fatalf("AddEntry second: %v", err)
	}
	c, err = l.AddEntry("newcol", mkEntry("dir/c.txt", 3, 3))
	if err != nil {
		t.Fatalf("AddEntry third: %v", err)
	}
	paths := []string{"a.txt", "b.txt", "dir/c.txt"}
	if len(c.Entries) != 3 {
		t.Fatalf("entries = %+v", c.Entries)
	}
	for i, p := range paths {
		if c.Entries[i].Path != p {
			t.Fatalf("entries[%d] = %q, want %q", i, c.Entries[i].Path, p)
		}
	}
	// 同 Path 再 AddEntry → 替换（不重复）。
	upd := mkEntry("a.txt", 7, 77)
	c, err = l.AddEntry("newcol", upd)
	if err != nil {
		t.Fatalf("AddEntry update: %v", err)
	}
	if len(c.Entries) != 3 || c.Entries[0].Sha != upd.Sha || c.Entries[0].Size != 77 {
		t.Fatalf("AddEntry update result = %+v", c)
	}
	got, err := l.GetCollection("newcol")
	if err != nil || !reflect.DeepEqual(got.Entries, c.Entries) {
		t.Fatalf("GetCollection after updates = (%+v, %v)", got, err)
	}
	// 非法输入。
	if _, err := l.AddEntry("bad/name", mkEntry("a.txt", 1, 1)); core.CodeOf(err) != core.ErrBadRequest {
		t.Errorf("invalid collection err = %v", err)
	}
	if _, err := l.AddEntry("newcol", mkEntry("../x", 1, 1)); core.CodeOf(err) != core.ErrBadRequest {
		t.Errorf("invalid path err = %v", err)
	}
	if _, err := l.AddEntry("newcol", core.Entry{Path: "z.txt", Sha: "short", Size: 1}); core.CodeOf(err) != core.ErrBadRequest {
		t.Errorf("invalid sha err = %v", err)
	}
}

func TestListDeleteAndPersistence(t *testing.T) {
	l, dir := newLib(t)
	if lc, err := l.ListCollections(); err != nil || lc == nil || len(lc) != 0 {
		t.Fatalf("empty ListCollections = (%#v, %v), want non-nil empty", lc, err)
	}
	for _, n := range []string{"zeta", "alpha", "mid"} {
		if err := l.PutCollection(core.Collection{Name: n, Entries: []core.Entry{mkEntry("f.txt", 1, 1)}}); err != nil {
			t.Fatalf("PutCollection %s: %v", n, err)
		}
	}
	lc, err := l.ListCollections()
	if err != nil {
		t.Fatalf("ListCollections: %v", err)
	}
	if len(lc) != 3 || lc[0].Name != "alpha" || lc[1].Name != "mid" || lc[2].Name != "zeta" {
		t.Fatalf("ListCollections order = %+v", lc)
	}
	if err := l.DeleteCollection("mid"); err != nil {
		t.Fatalf("DeleteCollection: %v", err)
	}
	if _, err := l.GetCollection("mid"); core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("Get after delete err = %v, want NOT_FOUND", err)
	}
	if err := l.DeleteCollection("mid"); core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("Delete missing err = %v, want NOT_FOUND", err)
	}
	// 重开同一目录仍在（不做内存缓存，数据全在盘上）。
	l2, err := library.Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	lc2, err := l2.ListCollections()
	if err != nil || len(lc2) != 2 || lc2[0].Name != "alpha" || lc2[1].Name != "zeta" {
		t.Fatalf("reopened ListCollections = (%+v, %v)", lc2, err)
	}
	// 文件应存在且是格式化 JSON。
	b, err := os.ReadFile(filepath.Join(dir, "collections", "alpha.json"))
	if err != nil {
		t.Fatalf("read collection file: %v", err)
	}
	if !strings.Contains(string(b), "\n  \"name\": \"alpha\"") || !strings.HasSuffix(string(b), "\n") {
		t.Fatalf("collection file not pretty JSON: %q", b)
	}
}

func TestConcurrentAddEntry(t *testing.T) {
	l, _ := newLib(t)
	const n = 16
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			e := mkEntry(fmt.Sprintf("f%02d.txt", i), byte(i+1), int64(i))
			if _, err := l.AddEntry("conc", e); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent AddEntry: %v", err)
	}
	c, err := l.GetCollection("conc")
	if err != nil {
		t.Fatalf("GetCollection: %v", err)
	}
	if len(c.Entries) != n {
		t.Fatalf("entries after concurrent AddEntry = %d, want %d", len(c.Entries), n)
	}
	for i, e := range c.Entries {
		if want := fmt.Sprintf("f%02d.txt", i); e.Path != want {
			t.Fatalf("entries[%d].Path = %q, want %q", i, e.Path, want)
		}
	}
}
