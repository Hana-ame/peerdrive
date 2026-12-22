package library

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"

	"github.com/Hana-ame/peerdrive/core"
)

func openLibrary(dir string) (*Library, error) {
	if dir == "" {
		return nil, core.E(core.ErrBadRequest, "library: empty dir")
	}
	if err := os.MkdirAll(filepath.Join(dir, "collections"), 0o755); err != nil {
		return nil, core.E(core.ErrInternal, "library: mkdir collections: %v", err)
	}
	sharePath := filepath.Join(dir, "share.json")
	if _, err := os.Stat(sharePath); errors.Is(err, os.ErrNotExist) {
		if err := writeFileAtomic(sharePath, []byte("{\"roots\":[]}\n")); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, core.E(core.ErrInternal, "library: stat share.json: %v", err)
	}
	return &Library{dir: dir}, nil
}

func (l *Library) colPath(name string) (string, error) {
	if !validName(name) {
		return "", core.E(core.ErrBadRequest, "library: invalid collection name %q", name)
	}
	return filepath.Join(l.dir, "collections", name+".json"), nil
}

func writeFileAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return core.E(core.ErrInternal, "library: create tmp: %v", err)
	}
	tmpPath := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = f.Close()
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return core.E(core.ErrInternal, "library: write tmp: %v", err)
	}
	if err := f.Sync(); err != nil {
		return core.E(core.ErrInternal, "library: sync tmp: %v", err)
	}
	if err := f.Close(); err != nil {
		return core.E(core.ErrInternal, "library: close tmp: %v", err)
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		return core.E(core.ErrInternal, "library: chmod tmp: %v", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return core.E(core.ErrInternal, "library: rename tmp: %v", err)
	}
	cleanup = false
	return nil
}

func sortEntries(entries []core.Entry) {
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
}

func validateEntry(e core.Entry) error {
	if err := validEntryPath(e.Path); err != nil {
		return err
	}
	if !core.ValidHash(e.Sha) {
		return core.E(core.ErrBadRequest, "library: invalid sha for %q", e.Path)
	}
	if e.Size < 0 {
		return core.E(core.ErrBadRequest, "library: negative size for %q", e.Path)
	}
	return nil
}

func encodeCollection(c core.Collection) ([]byte, error) {
	if c.Entries == nil {
		c.Entries = []core.Entry{}
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return nil, core.E(core.ErrInternal, "library: marshal collection: %v", err)
	}
	return append(b, '\n'), nil
}

func (l *Library) putCollection(c core.Collection) error {
	if !validName(c.Name) {
		return core.E(core.ErrBadRequest, "library: invalid collection name %q", c.Name)
	}
	entries := make([]core.Entry, len(c.Entries))
	seen := make(map[string]struct{}, len(c.Entries))
	for i, e := range c.Entries {
		if err := validateEntry(e); err != nil {
			return err
		}
		if _, dup := seen[e.Path]; dup {
			return core.E(core.ErrBadRequest, "library: duplicate path %q", e.Path)
		}
		seen[e.Path] = struct{}{}
		entries[i] = e
	}
	sortEntries(entries)
	c.Entries = entries
	data, err := encodeCollection(c)
	if err != nil {
		return err
	}
	p, err := l.colPath(c.Name)
	if err != nil {
		return err
	}
	return withLock(l.dir, func() error { return writeFileAtomic(p, data) })
}

func (l *Library) getCollection(name string) (core.Collection, error) {
	return l.readCollection(name)
}

func (l *Library) readCollection(name string) (core.Collection, error) {
	p, err := l.colPath(name)
	if err != nil {
		return core.Collection{}, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return core.Collection{}, core.E(core.ErrNotFound, "library: collection %q not found", name)
		}
		return core.Collection{}, core.E(core.ErrInternal, "library: read collection: %v", err)
	}
	var c core.Collection
	if err := json.Unmarshal(b, &c); err != nil {
		return core.Collection{}, core.E(core.ErrInternal, "library: decode collection %q: %v", name, err)
	}
	c.Name = name
	if c.Entries == nil {
		c.Entries = []core.Entry{}
	}
	sortEntries(c.Entries)
	return c, nil
}

func (l *Library) addEntry(name string, e core.Entry) (core.Collection, error) {
	if !validName(name) {
		return core.Collection{}, core.E(core.ErrBadRequest, "library: invalid collection name %q", name)
	}
	if err := validateEntry(e); err != nil {
		return core.Collection{}, err
	}
	p, err := l.colPath(name)
	if err != nil {
		return core.Collection{}, err
	}
	var out core.Collection
	err = withLock(l.dir, func() error {
		c, rerr := l.readCollection(name)
		if rerr != nil {
			if core.CodeOf(rerr) != core.ErrNotFound {
				return rerr
			}
			c = core.Collection{Name: name, Entries: []core.Entry{}}
		}
		replaced := false
		for i := range c.Entries {
			if c.Entries[i].Path == e.Path {
				c.Entries[i] = e
				replaced = true
				break
			}
		}
		if !replaced {
			c.Entries = append(c.Entries, e)
		}
		sortEntries(c.Entries)
		b, err := encodeCollection(c)
		if err != nil {
			return err
		}
		if err := writeFileAtomic(p, b); err != nil {
			return err
		}
		out = c
		return nil
	})
	if err != nil {
		return core.Collection{}, err
	}
	return out, nil
}

func (l *Library) listCollections() ([]core.Collection, error) {
	des, err := os.ReadDir(filepath.Join(l.dir, "collections"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []core.Collection{}, nil
		}
		return nil, core.E(core.ErrInternal, "library: read collections dir: %v", err)
	}
	out := make([]core.Collection, 0, len(des))
	for _, de := range des {
		if de.IsDir() {
			continue
		}
		fn := de.Name()
		if filepath.Ext(fn) != ".json" {
			continue
		}
		name := fn[:len(fn)-len(".json")]
		if !validName(name) {
			continue
		}
		c, err := l.readCollection(name)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (l *Library) deleteCollection(name string) error {
	p, err := l.colPath(name)
	if err != nil {
		return err
	}
	return withLock(l.dir, func() error {
		if err := os.Remove(p); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return core.E(core.ErrNotFound, "library: collection %q not found", name)
			}
			return core.E(core.ErrInternal, "library: delete collection: %v", err)
		}
		return nil
	})
}
