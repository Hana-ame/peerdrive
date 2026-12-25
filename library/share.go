package library

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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

// allowEntry 是某 scope 的 allow 集缓存：sig 是合集文件指纹（见 scopeSignature）。
type allowEntry struct {
	sig string
	set map[core.Hash]struct{}
}

// scopeSignature 返回 scope 依赖的合集文件廉价指纹（文件名 + mtime + size，不读 JSON）。
// 任何合集被增删或重写都会改变指纹，供 allowCache 失效。
func (l *Library) scopeSignature(scope string) (string, error) {
	if scope == "" || scope == "all" {
		des, err := os.ReadDir(filepath.Join(l.dir, "collections"))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return "all:", nil
			}
			return "", core.E(core.ErrInternal, "library: read collections dir: %v", err)
		}
		var sb strings.Builder
		sb.WriteString("all:")
		for _, de := range des {
			fn := de.Name()
			if de.IsDir() || filepath.Ext(fn) != ".json" || !validName(strings.TrimSuffix(fn, ".json")) {
				continue
			}
			info, err := de.Info()
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return "", core.E(core.ErrInternal, "library: stat collection: %v", err)
			}
			fmt.Fprintf(&sb, "%s=%d:%d;", fn, info.ModTime().UnixNano(), info.Size())
		}
		return sb.String(), nil
	}
	spec, err := parseRoot(scope)
	if err != nil {
		return "", err
	}
	p, err := l.colPath(spec.col)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", core.E(core.ErrNotFound, "library: collection %q not found", spec.col)
		}
		return "", core.E(core.ErrInternal, "library: stat collection: %v", err)
	}
	return fmt.Sprintf("%s=%d:%d", scope, info.ModTime().UnixNano(), info.Size()), nil
}

// allowSetFor 返回 scope 允许访问的 sha 集合。命中缓存（scope 不变、文件指纹不变）时
// 只做 ReadDir/Stat，不解析合集 JSON，也不再全表扫描 entry。
func (l *Library) allowSetFor(scope string) (map[core.Hash]struct{}, error) {
	sig, err := l.scopeSignature(scope)
	if err != nil {
		return nil, err
	}
	l.allowMu.Lock()
	if e, ok := l.allowCache[scope]; ok && e.sig == sig {
		set := e.set
		l.allowMu.Unlock()
		return set, nil
	}
	l.allowMu.Unlock()

	set := make(map[core.Hash]struct{})
	if scope == "" || scope == "all" {
		cols, err := l.listCollections()
		if err != nil {
			return nil, err
		}
		for _, c := range cols {
			for _, e := range c.Entries {
				set[e.Sha] = struct{}{}
			}
		}
	} else {
		spec, err := parseRoot(scope)
		if err != nil {
			return nil, err
		}
		c, err := l.readCollection(spec.col)
		if err != nil {
			return nil, err
		}
		for _, e := range c.Entries {
			if matchPrefix(e.Path, spec.prefix) {
				set[e.Sha] = struct{}{}
			}
		}
	}
	l.allowMu.Lock()
	if l.allowCache == nil || len(l.allowCache) >= 128 {
		// 未初始化或 scope 种类过多：重建，避免无界增长。
		l.allowCache = make(map[string]allowEntry)
	}
	l.allowCache[scope] = allowEntry{sig: sig, set: set}
	l.allowMu.Unlock()
	return set, nil
}

// allows 报告 scope 的共享面是否含该 sha。不在 scope 内 → (false, nil)；
// scope 格式非法 / 合集缺失 / 合集 JSON 损坏 → (false, error)，保留 core 错误码。
func (l *Library) allows(scope string, sha core.Hash) (bool, error) {
	set, err := l.allowSetFor(scope)
	if err != nil {
		return false, err
	}
	_, ok := set[sha]
	return ok, nil
}
