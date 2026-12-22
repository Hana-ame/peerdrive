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
	putRef(sha string, size int64, name string, addedAt int64, extPath string, extMtime int64) error
	get(sha string) (record, bool, error)
	close() error
}

type record struct {
	Size     int64
	Name     string
	AddedAt  int64
	ExtPath  string
	ExtMtime int64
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

// putRef 对外部文件流式计算 sha256 并登记绝对路径，不复制字节。
// 只登记普通文件；哈希前后用同一 fd 校验 size/mtime，避免把算到一半的文件记进去。
func (s *Store) putRef(filePath, name string) (core.Hash, int64, error) {
	if filePath == "" {
		return "", 0, core.E(core.ErrBadRequest, "blob: empty file path")
	}
	origBase := filepath.Base(filePath)
	abs, err := filepath.Abs(filePath)
	if err != nil {
		return "", 0, core.E(core.ErrBadRequest, "blob: bad file path: %v", err)
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", 0, core.E(core.ErrNotFound, "blob: file not found: %s", filePath)
		}
		return "", 0, core.E(core.ErrInternal, "blob: resolve path: %v", err)
	}
	f, err := os.Open(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", 0, core.E(core.ErrNotFound, "blob: file not found: %s", filePath)
		}
		return "", 0, core.E(core.ErrInternal, "blob: open ref: %v", err)
	}
	defer f.Close()
	st1, err := f.Stat()
	if err != nil {
		return "", 0, core.E(core.ErrInternal, "blob: stat ref: %v", err)
	}
	if !st1.Mode().IsRegular() {
		return "", 0, core.E(core.ErrBadRequest, "blob: not a regular file: %s", filePath)
	}
	h := sha256.New()
	buf := make([]byte, copyBufSize)
	n, err := io.CopyBuffer(h, f, buf)
	if err != nil {
		return "", 0, core.E(core.ErrInternal, "blob: read ref: %v", err)
	}
	st2, err := f.Stat()
	if err != nil {
		return "", 0, core.E(core.ErrInternal, "blob: stat ref after hash: %v", err)
	}
	if n != st1.Size() || st2.Size() != st1.Size() || st2.ModTime().UnixNano() != st1.ModTime().UnixNano() {
		return "", 0, core.E(core.ErrInternal, "blob: file changed while hashing: %s", filePath)
	}
	pathSt, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", 0, core.E(core.ErrNotFound, "blob: file not found: %s", filePath)
		}
		return "", 0, core.E(core.ErrInternal, "blob: stat ref path: %v", err)
	}
	if !os.SameFile(st2, pathSt) || pathSt.Size() != st1.Size() || pathSt.ModTime().UnixNano() != st1.ModTime().UnixNano() {
		return "", 0, core.E(core.ErrInternal, "blob: file changed while hashing: %s", filePath)
	}
	if name == "" {
		name = origBase
	}
	sha := core.Hash(hex.EncodeToString(h.Sum(nil)))
	if err := s.idx.putRef(string(sha), n, name, time.Now().Unix(), abs, st1.ModTime().UnixNano()); err != nil {
		return "", 0, err
	}
	return sha, n, nil
}

type resolvedBlob struct {
	path        string
	isExt       bool
	expectSize  int64
	expectMtime int64
}

// resolvePath 优先 CAS 文件；CAS 不存在时只回退到 SQLite 里已登记的外部引用。
// 也就是说：没有通过 PutRef/ingest --ref 进入 DB 的路径不可访问，返回 NOT_FOUND。
func (s *Store) resolvePath(sha core.Hash) (resolvedBlob, error) {
	casPath, err := s.path(sha)
	if err != nil {
		return resolvedBlob{}, err
	}
	st, err := os.Stat(casPath)
	switch {
	case err == nil:
		if st.Mode().IsRegular() {
			return resolvedBlob{path: casPath}, nil
		}
		return resolvedBlob{}, core.E(core.ErrInternal, "blob: cas path is not a regular file")
	case !errors.Is(err, os.ErrNotExist):
		return resolvedBlob{}, core.E(core.ErrInternal, "blob: stat: %v", err)
	}
	rec, ok, err := s.idx.get(string(sha))
	if err != nil {
		return resolvedBlob{}, err
	}
	if !ok || rec.ExtPath == "" {
		return resolvedBlob{}, core.E(core.ErrNotFound, "blob: not found")
	}
	if !filepath.IsAbs(rec.ExtPath) {
		return resolvedBlob{}, core.E(core.ErrNotFound, "blob: external path invalid")
	}
	return resolvedBlob{
		path:        rec.ExtPath,
		isExt:       true,
		expectSize:  rec.Size,
		expectMtime: rec.ExtMtime,
	}, nil
}

// openResolved 打开解析后的文件，并用打开后的 fd 再校验外部引用的 size/mtime。
func (s *Store) openResolved(sha core.Hash) (*os.File, resolvedBlob, int64, error) {
	rb, err := s.resolvePath(sha)
	if err != nil {
		return nil, resolvedBlob{}, 0, err
	}
	f, err := os.Open(rb.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, resolvedBlob{}, 0, core.E(core.ErrNotFound, "blob: not found")
		}
		return nil, resolvedBlob{}, 0, core.E(core.ErrInternal, "blob: open: %v", err)
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, resolvedBlob{}, 0, core.E(core.ErrInternal, "blob: stat: %v", err)
	}
	if !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, resolvedBlob{}, 0, core.E(core.ErrNotFound, "blob: not a regular file")
	}
	if rb.isExt && (st.Size() != rb.expectSize || st.ModTime().UnixNano() != rb.expectMtime) {
		_ = f.Close()
		return nil, resolvedBlob{}, 0, core.E(core.ErrNotFound, "blob: external file changed")
	}
	return f, rb, st.Size(), nil
}

func (s *Store) openRange(sha core.Hash, off, n int64) (io.ReadCloser, error) {
	f, _, size, err := s.openResolved(sha)
	if err != nil {
		return nil, err
	}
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
	f, rb, size, err := s.openResolved(sha)
	if err != nil {
		return Info{}, err
	}
	_ = f.Close()
	info := Info{Sha: sha, Size: size}
	if rb.isExt {
		info.ExtPath = rb.path
	}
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
	f, _, _, err := s.openResolved(sha)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

type rangeReader struct {
	f *os.File
	r io.Reader
}

func (rr *rangeReader) Read(p []byte) (int, error) { return rr.r.Read(p) }

func (rr *rangeReader) Close() error { return rr.f.Close() }
