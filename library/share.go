package library

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Hana-ame/peerdrive/core"
)

type rootSpec struct {
	col    string
	prefix string
}

// parseRoot 解析 "col" 或 "col/prefix"；prefix 为空表示整个合集，否则按路径边界匹配。
func parseRoot(root string) (rootSpec, error) {
	if root == "" {
		return rootSpec{}, core.E(core.ErrBadRequest, "library: empty scope root")
	}
	col, prefix, hasSlash := strings.Cut(root, "/")
	if !validName(col) {
		return rootSpec{}, core.E(core.ErrBadRequest, "library: invalid scope root %q", root)
	}
	if hasSlash {
		if prefix == "" {
			return rootSpec{}, core.E(core.ErrBadRequest, "library: empty prefix in scope root %q", root)
		}
		if err := validEntryPath(prefix); err != nil {
			return rootSpec{}, core.E(core.ErrBadRequest, "library: invalid prefix in scope root %q", root)
		}
	}
	return rootSpec{col: col, prefix: prefix}, nil
}

func (l *Library) setScope(s Scope) error {
	roots := make([]string, 0, len(s.Roots))
	seen := make(map[string]struct{}, len(s.Roots))
	for _, r := range s.Roots {
		spec, err := parseRoot(r)
		if err != nil {
			return err
		}
		if _, dup := seen[r]; dup {
			continue
		}
		seen[r] = struct{}{}
		if _, err := l.readCollection(spec.col); err != nil {
			if core.CodeOf(err) == core.ErrNotFound {
				return core.E(core.ErrNotFound, "library: scope collection %q not found", spec.col)
			}
			return err
		}
		roots = append(roots, r)
	}
	data, err := json.MarshalIndent(Scope{Roots: roots}, "", "  ")
	if err != nil {
		return core.E(core.ErrInternal, "library: marshal share: %v", err)
	}
	data = append(data, '\n')
	sharePath := filepath.Join(l.dir, "share.json")
	return withLock(l.dir, func() error { return writeFileAtomic(sharePath, data) })
}

func (l *Library) readScope() Scope {
	b, err := os.ReadFile(filepath.Join(l.dir, "share.json"))
	if err != nil {
		return Scope{Roots: []string{}}
	}
	var s Scope
	if err := json.Unmarshal(b, &s); err != nil {
		return Scope{Roots: []string{}}
	}
	if s.Roots == nil {
		s.Roots = []string{}
	}
	return s
}

func sortedCopy(in []string) []string {
	out := make([]string, len(in))
	copy(out, in)
	sort.Strings(out)
	return out
}

func (l *Library) snapshot() core.ShareSnapshot {
	roots := l.readScope().Roots
	label := strings.Join(sortedCopy(roots), ",")
	return l.buildSnapshot(label, roots)
}

// buildSnapshot 合并多个 root：同合集多个 prefix 的 entries 取并集并按 Path 去重；
// 空合集不出现；Collections 按 Name、entries 按 Path 排序。
func (l *Library) buildSnapshot(label string, roots []string) core.ShareSnapshot {
	prefixes := make(map[string][]string)
	for _, r := range roots {
		spec, err := parseRoot(r)
		if err != nil {
			continue
		}
		prefixes[spec.col] = append(prefixes[spec.col], spec.prefix)
	}
	names := make([]string, 0, len(prefixes))
	for name := range prefixes {
		names = append(names, name)
	}
	sort.Strings(names)
	cols := make([]core.Collection, 0, len(names))
	for _, name := range names {
		c, err := l.readCollection(name)
		if err != nil {
			continue
		}
		entries := make([]core.Entry, 0, len(c.Entries))
		seen := make(map[string]struct{}, len(c.Entries))
		for _, e := range c.Entries {
			if !matchAny(e.Path, prefixes[name]) {
				continue
			}
			if _, dup := seen[e.Path]; dup {
				continue
			}
			seen[e.Path] = struct{}{}
			entries = append(entries, e)
		}
		if len(entries) == 0 {
			continue
		}
		sortEntries(entries)
		cols = append(cols, core.Collection{Name: name, Entries: entries})
	}
	sort.Slice(cols, func(i, j int) bool { return cols[i].Name < cols[j].Name })
	return core.ShareSnapshot{Version: snapshotVersion(label, cols), Collections: cols}
}

func (l *Library) snapshotFor(scope string) (core.ShareSnapshot, error) {
	if scope == "" || scope == "all" {
		cols, err := l.listCollections()
		if err != nil {
			return core.ShareSnapshot{}, err
		}
		kept := make([]core.Collection, 0, len(cols))
		for _, c := range cols {
			if len(c.Entries) == 0 {
				continue
			}
			entries := make([]core.Entry, len(c.Entries))
			copy(entries, c.Entries)
			sortEntries(entries)
			kept = append(kept, core.Collection{Name: c.Name, Entries: entries})
		}
		sort.Slice(kept, func(i, j int) bool { return kept[i].Name < kept[j].Name })
		return core.ShareSnapshot{Version: snapshotVersion(scope, kept), Collections: kept}, nil
	}
	spec, err := parseRoot(scope)
	if err != nil {
		return core.ShareSnapshot{}, err
	}
	c, err := l.readCollection(spec.col)
	if err != nil {
		return core.ShareSnapshot{}, err
	}
	entries := make([]core.Entry, 0, len(c.Entries))
	for _, e := range c.Entries {
		if matchPrefix(e.Path, spec.prefix) {
			entries = append(entries, e)
		}
	}
	sortEntries(entries)
	cols := make([]core.Collection, 0, 1)
	if len(entries) > 0 {
		cols = append(cols, core.Collection{Name: c.Name, Entries: entries})
	}
	return core.ShareSnapshot{Version: snapshotVersion(scope, cols), Collections: cols}, nil
}

func matchAny(path string, prefixes []string) bool {
	for _, p := range prefixes {
		if matchPrefix(path, p) {
			return true
		}
	}
	return false
}

// matchPrefix 按路径边界匹配：prefix "dir" 命中 "dir" 与 "dir/..."，不命中 "dir2"。
func matchPrefix(path, prefix string) bool {
	if prefix == "" {
		return true
	}
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

// snapshotVersion = hex(sha256("scope=" + scope + "\n" + canonicalJSON))[:16]。
func snapshotVersion(scope string, cols []core.Collection) string {
	if cols == nil {
		cols = []core.Collection{}
	}
	b, err := json.Marshal(cols)
	if err != nil {
		b = []byte("[]")
	}
	sum := sha256.Sum256([]byte("scope=" + scope + "\n" + string(b)))
	return hex.EncodeToString(sum[:])[:16]
}

func (l *Library) allows(scope string, sha core.Hash) bool {
	snap, err := l.snapshotFor(scope)
	if err != nil {
		return false
	}
	for _, c := range snap.Collections {
		for _, e := range c.Entries {
			if e.Sha == sha {
				return true
			}
		}
	}
	return false
}
