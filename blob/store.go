package blob

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Hana-ame/peerdrive/core"
)

// copyBufSize 是 Put 流式计算 sha 时的拷贝缓冲：1 MiB。
const copyBufSize = 1 << 20

// index 是 blob 索引的后端抽象；生产后端是 SQLite 单表 blob（见 index_sql.go）。
type index interface {
	put(sha string, size int64, name string, addedAt int64) error
	get(sha string) (record, bool, error)
	close() error
}

type record struct {
	Size    int64
	Name    string
	AddedAt int64
}

func openStore(root string) (*Store, error) {
	if root == "" {
		return nil, core.E(core.ErrBadRequest, "blob: empty root")
	}
	s := &Store{
		root:  root,
		blobs: filepath.Join(root, "blobs"),
		tmp:   filepath.Join(root, "tmp"),
	}
	if err := os.MkdirAll(s.blobs, 0o755); err != nil {
		return nil, core.E(core.ErrInternal, "blob: mkdir blobs: %v", err)
	}
	if err := os.MkdirAll(s.tmp, 0o755); err != nil {
		return nil, core.E(core.ErrInternal, "blob: mkdir tmp: %v", err)
	}
	idx, err := openIndex(root)
	if err != nil {
		return nil, err
	}
	s.idx = idx
	return s, nil
}

// path 把 sha 映射到 blobs/<sha[:2]>/<sha>；先校验 hash 再拼路径（防穿越第一道闸）。
func (s *Store) path(sha core.Hash) (string, error) {
	if !core.ValidHash(sha) {
		return "", core.E(core.ErrBadRequest, "blob: invalid sha")
	}
	h := string(sha)
	return filepath.Join(s.blobs, h[:2], h), nil
}

func (s *Store) put(r io.Reader, name string) (core.Hash, int64, error) {
	if r == nil {
		return "", 0, core.E(core.ErrBadRequest, "blob: nil reader")
	}
	tmp, err := os.CreateTemp(s.tmp, "*.part")
	if err != nil {
		return "", 0, core.E(core.ErrInternal, "blob: create tmp: %v", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	h := sha256.New()
	buf := make([]byte, copyBufSize)
	n, err := io.CopyBuffer(io.MultiWriter(tmp, h), r, buf)
	if err != nil {
		return "", 0, core.E(core.ErrInternal, "blob: write tmp: %v", err)
	}
	if err := tmp.Sync(); err != nil {
		return "", 0, core.E(core.ErrInternal, "blob: sync tmp: %v", err)
	}
	if err := tmp.Close(); err != nil {
		return "", 0, core.E(core.ErrInternal, "blob: close tmp: %v", err)
	}

	sha := core.Hash(hex.EncodeToString(h.Sum(nil)))
	final, err := s.path(sha)
	if err != nil {
		return "", 0, err
	}
	size := n
	if st, serr := os.Stat(final); serr == nil {
		// 去重：同一内容已在盘上，丢弃 tmp，size 以落盘文件为准。
		_ = os.Remove(tmpPath)
		cleanup = false
		size = st.Size()
	} else if errors.Is(serr, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(final), 0o755); err != nil {
			return "", 0, core.E(core.ErrInternal, "blob: mkdir shard: %v", err)
		}
		if err := os.Rename(tmpPath, final); err != nil {
			// 并发 Put 同内容：另一路已先落盘则视为成功。
			if _, serr2 := os.Stat(final); serr2 == nil {
				_ = os.Remove(tmpPath)
			} else {
				return "", 0, core.E(core.ErrInternal, "blob: rename tmp: %v", err)
			}
		}
		cleanup = false
	} else {
		return "", 0, core.E(core.ErrInternal, "blob: stat final: %v", serr)
	}

	if err := s.idx.put(string(sha), size, name, time.Now().Unix()); err != nil {
		return "", 0, err
	}
	return sha, size, nil
}

func (s *Store) openRange(sha core.Hash, off, n int64) (io.ReadCloser, error) {
	p, err := s.path(sha)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, core.E(core.ErrNotFound, "blob: not found")
		}
		return nil, core.E(core.ErrInternal, "blob: open: %v", err)
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, core.E(core.ErrInternal, "blob: stat: %v", err)
	}
	size := st.Size()
	if off < 0 || off > size {
		_ = f.Close()
		return nil, core.E(core.ErrRange, "blob: offset %d out of range [0,%d]", off, size)
	}
	if n <= 0 || n > size-off {
		n = size - off
	}
	if off > 0 {
		if _, err := f.Seek(off, io.SeekStart); err != nil {
			_ = f.Close()
			return nil, core.E(core.ErrInternal, "blob: seek: %v", err)
		}
	}
	return &rangeReader{f: f, r: io.LimitReader(f, n)}, nil
}

func (s *Store) stat(sha core.Hash) (Info, error) {
	p, err := s.path(sha)
	if err != nil {
		return Info{}, err
	}
	st, err := os.Stat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Info{}, core.E(core.ErrNotFound, "blob: not found")
		}
		return Info{}, core.E(core.ErrInternal, "blob: stat: %v", err)
	}
	info := Info{Sha: sha, Size: st.Size()}
	rec, ok, err := s.idx.get(string(sha))
	if err != nil {
		return Info{}, err
	}
	if ok {
		info.Name = rec.Name
		info.AddedAt = rec.AddedAt
	}
	return info, nil
}

func (s *Store) has(sha core.Hash) bool {
	p, err := s.path(sha)
	if err != nil {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

type rangeReader struct {
	f *os.File
	r io.Reader
}

func (rr *rangeReader) Read(p []byte) (int, error) { return rr.r.Read(p) }

func (rr *rangeReader) Close() error { return rr.f.Close() }
