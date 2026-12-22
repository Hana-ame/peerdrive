package library

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
