package blob

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Hana-ame/peerdrive/core"
)

// copyBufSize 是流式处理的缓冲：与固定分块大小一致（1 MiB）。
const copyBufSize = core.ChunkSize

// chunkWriteBatch 是 copy 模式下 blob 索引短事务的批量大小。
const chunkWriteBatch = 256

// manifestVersion 是 file_manifest 行格式版本。
const manifestVersion = 1

// index 是 blob 索引的后端抽象；生产后端是 SQLite（见 index_sql.go）。
type index interface {
	putBlobs(recs []blobRecord) error
	putRef(sha string, size int64, name string, addedAt int64, extPath string, extMtime int64) error
	get(sha string) (record, bool, error)
	putManifest(m manifestRecord, chunks []chunkRecord) error
	manifest(fileSha string) (manifestRecord, bool, error)
	manifestChunks(fileSha string, after, limit int) ([]chunkRecord, error)
	chunksInRange(fileSha string, start, end int64) ([]chunkRecord, error)
	chunk(fileSha string, idx int) (chunkRecord, bool, error)
	segments(chunkSha string) ([]segmentRecord, error)
	close() error
}

type blobRecord struct {
	Sha     string
	Size    int64
	Name    string
	AddedAt int64
}

type record struct {
	Size     int64
	Name     string
	AddedAt  int64
	ExtPath  string
	ExtMtime int64
}

type manifestRecord struct {
	FileSha    string
	Size       int64
	ChunkSize  int64
	ChunkCount int
	Name       string
	AddedAt    int64
	Version    int
}

type chunkRecord struct {
	Index int
	Off   int64
	N     int64
	Sha   string
}

type segmentRecord struct {
	FileSha  string
	Index    int
	Off      int64
	N        int64
	ChunkSha core.Hash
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

// putFile 流式读 r，按 core.ChunkSize 切块写入 chunk CAS（chunk 行每 256 块一个短事务），
// 全部块落盘后用最后一个短事务写 manifest；返回完整文件 sha 与大小。
func (s *Store) putFile(r io.Reader, name string) (core.Hash, int64, error) {
	if r == nil {
		return "", 0, core.E(core.ErrBadRequest, "blob: nil reader")
	}
	buf := make([]byte, copyBufSize)
	fileHash := sha256.New()
	chunks := make([]chunkRecord, 0, 8)
	pending := make([]blobRecord, 0, chunkWriteBatch)
	now := time.Now().Unix()
	var total int64

	for {
		n, err := io.ReadFull(r, buf)
		if n > 0 {
			data := buf[:n]
			_, _ = fileHash.Write(data)
			sum := sha256.Sum256(data)
			sha := core.Hash(hex.EncodeToString(sum[:]))
			if werr := s.writeCASChunk(sha, data); werr != nil {
				return "", 0, werr
			}
			chunks = append(chunks, chunkRecord{Index: len(chunks), Off: total, N: int64(n), Sha: string(sha)})
			pending = append(pending, blobRecord{Sha: string(sha), Size: int64(n), AddedAt: now})
			total += int64(n)
			if len(pending) >= chunkWriteBatch {
				if berr := s.idx.putBlobs(pending); berr != nil {
					return "", 0, berr
				}
				pending = pending[:0]
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				break
			}
			return "", 0, core.E(core.ErrInternal, "blob: read: %v", err)
		}
	}
	if err := s.idx.putBlobs(pending); err != nil {
		return "", 0, err
	}
	sha := core.Hash(hex.EncodeToString(fileHash.Sum(nil)))
	// file_sha 自身的 blob 行：清掉同内容旧外部引用（CAS 优先），并记录文件级 name。
	// 多 chunk 文件没有整文件 CAS 文件，这条行不参与路径解析，只用于元数据/清 ext。
	if err := s.idx.putBlobs([]blobRecord{{Sha: string(sha), Size: total, Name: name, AddedAt: now}}); err != nil {
		return "", 0, err
	}
	m := manifestRecord{
		FileSha:    string(sha),
		Size:       total,
		ChunkSize:  core.ChunkSize,
		ChunkCount: len(chunks),
		Name:       name,
		AddedAt:    now,
		Version:    manifestVersion,
	}
	if err := s.idx.putManifest(m, chunks); err != nil {
		return "", 0, err
	}
	return sha, total, nil
}

// writeCASChunk 把一块字节写到 blobs/<sha[:2]>/<sha>；同内容已在盘上则去重。
func (s *Store) writeCASChunk(sha core.Hash, data []byte) error {
	final, err := s.path(sha)
	if err != nil {
		return err
	}
	if st, serr := os.Stat(final); serr == nil {
		if !st.Mode().IsRegular() || st.Size() != int64(len(data)) {
			return core.E(core.ErrInternal, "blob: cas chunk size mismatch")
		}
		return nil
	} else if !errors.Is(serr, os.ErrNotExist) {
		return core.E(core.ErrInternal, "blob: stat cas: %v", serr)
	}
	tmp, err := os.CreateTemp(s.tmp, "*.part")
	if err != nil {
		return core.E(core.ErrInternal, "blob: create tmp: %v", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return core.E(core.ErrInternal, "blob: write tmp: %v", err)
	}
	if err := tmp.Sync(); err != nil {
		return core.E(core.ErrInternal, "blob: sync tmp: %v", err)
	}
	if err := tmp.Close(); err != nil {
		return core.E(core.ErrInternal, "blob: close tmp: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(final), 0o755); err != nil {
		return core.E(core.ErrInternal, "blob: mkdir shard: %v", err)
	}
	if err := os.Rename(tmpPath, final); err != nil {
		if st, serr := os.Stat(final); serr == nil && st.Mode().IsRegular() && st.Size() == int64(len(data)) {
			_ = os.Remove(tmpPath)
		} else {
			return core.E(core.ErrInternal, "blob: rename tmp: %v", err)
		}
	}
	cleanup = false
	return nil
}

// putRef 对外部文件流式计算完整 sha256 与分块 sha256 并登记 manifest，不复制字节。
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
	buf := make([]byte, copyBufSize)
	fileHash := sha256.New()
	chunks := make([]chunkRecord, 0, 8)
	var total int64
	for {
		n, rerr := io.ReadFull(f, buf)
		if n > 0 {
			data := buf[:n]
			_, _ = fileHash.Write(data)
			sum := sha256.Sum256(data)
			chunks = append(chunks, chunkRecord{
				Index: len(chunks),
				Off:   total,
				N:     int64(n),
				Sha:   hex.EncodeToString(sum[:]),
			})
			total += int64(n)
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF) {
				break
			}
			return "", 0, core.E(core.ErrInternal, "blob: read ref: %v", rerr)
		}
	}
	st2, err := f.Stat()
	if err != nil {
		return "", 0, core.E(core.ErrInternal, "blob: stat ref after hash: %v", err)
	}
	if total != st1.Size() || st2.Size() != st1.Size() || st2.ModTime().UnixNano() != st1.ModTime().UnixNano() {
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
	sha := core.Hash(hex.EncodeToString(fileHash.Sum(nil)))
	now := time.Now().Unix()
	// CAS 优先：如果同内容已经是以 chunk CAS 落盘的 copy 文件（manifest 已存在且
	// 所有 chunk 文件都在盘上），不要再给它挂外部引用，以免源文件删除后反而 404。
	registerRef := true
	if existing, ok, gerr := s.idx.get(string(sha)); gerr != nil {
		return "", 0, gerr
	} else if !ok || existing.ExtPath == "" {
		if _, has, merr := s.idx.manifest(string(sha)); merr != nil {
			return "", 0, merr
		} else if has && s.chunkCASPresent(chunks) {
			registerRef = false
		}
	}
	if registerRef {
		if err := s.idx.putRef(string(sha), total, name, now, abs, st1.ModTime().UnixNano()); err != nil {
			return "", 0, err
		}
		m := manifestRecord{
			FileSha:    string(sha),
			Size:       total,
			ChunkSize:  core.ChunkSize,
			ChunkCount: len(chunks),
			Name:       name,
			AddedAt:    now,
			Version:    manifestVersion,
		}
		if err := s.idx.putManifest(m, chunks); err != nil {
			return "", 0, err
		}
	}
	return sha, total, nil
}

func (s *Store) chunkCASPresent(chunks []chunkRecord) bool {
	for _, c := range chunks {
		sha := core.Hash(c.Sha)
		p, err := s.path(sha)
		if err != nil {
			return false
		}
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() || st.Size() != c.N {
			return false
		}
	}
	return true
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
// 外部文件漂移统一返回 NOT_FOUND，不把脏字节发出去。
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
	if _, err := s.path(sha); err != nil {
		return nil, err
	}
	rc, err := s.openWholeRange(sha, off, n)
	if err == nil {
		return rc, nil
	}
	if core.CodeOf(err) != core.ErrNotFound {
		return nil, err
	}
	// 外部引用已坏（缺失/变更）：明确拒绝，不能回退成 manifest 拼装。
	rec, ok, ierr := s.idx.get(string(sha))
	if ierr != nil {
		return nil, ierr
	}
	if ok && rec.ExtPath != "" {
		return nil, err
	}
	m, has, merr := s.idx.manifest(string(sha))
	if merr != nil {
		return nil, merr
	}
	if !has {
		return nil, err
	}
	return s.openManifestRange(m, off, n)
}

// openWholeRange 读普通 CAS 整文件或外部引用整文件。
func (s *Store) openWholeRange(sha core.Hash, off, n int64) (io.ReadCloser, error) {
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
	if _, err := s.path(sha); err != nil {
		return Info{}, err
	}
	f, rb, size, err := s.openResolved(sha)
	if err == nil {
		_ = f.Close()
		info := Info{Sha: sha, Size: size}
		if rb.isExt {
			info.ExtPath = rb.path
		}
		if m, has, merr := s.idx.manifest(string(sha)); merr != nil {
			return Info{}, merr
		} else if has {
			info.Size = m.Size
			info.Name = m.Name
			info.AddedAt = m.AddedAt
			return info, nil
		}
		rec, ok, rerr := s.idx.get(string(sha))
		if rerr != nil {
			return Info{}, rerr
		}
		if ok {
			info.Name = rec.Name
			info.AddedAt = rec.AddedAt
		}
		return info, nil
	}
	if core.CodeOf(err) != core.ErrNotFound {
		return Info{}, err
	}
	rec, ok, ierr := s.idx.get(string(sha))
	if ierr != nil {
		return Info{}, ierr
	}
	if ok && rec.ExtPath != "" {
		return Info{}, err
	}
	m, has, merr := s.idx.manifest(string(sha))
	if merr != nil {
		return Info{}, merr
	}
	if !has {
		return Info{}, err
	}
	return Info{Sha: sha, Size: m.Size, Name: m.Name, AddedAt: m.AddedAt}, nil
}

func (s *Store) has(sha core.Hash) bool {
	_, err := s.stat(sha)
	return err == nil
}

// checkManifestAvailable 校验 manifest 若绑定外部引用，原文件仍与登记时一致。
func (s *Store) checkManifestAvailable(fileSha core.Hash, m manifestRecord) error {
	rec, ok, err := s.idx.get(string(fileSha))
	if err != nil {
		return err
	}
	if !ok || rec.ExtPath == "" {
		return nil
	}
	f, _, size, err := s.openResolved(fileSha)
	if err != nil {
		return err
	}
	_ = f.Close()
	if size != m.Size {
		return core.E(core.ErrNotFound, "blob: external file changed")
	}
	return nil
}

func (s *Store) manifest(fileSha core.Hash) (core.FileManifest, error) {
	if _, err := s.path(fileSha); err != nil {
		return core.FileManifest{}, err
	}
	m, ok, err := s.idx.manifest(string(fileSha))
	if err != nil {
		return core.FileManifest{}, err
	}
	if ok {
		if err := s.checkManifestAvailable(fileSha, m); err != nil {
			return core.FileManifest{}, err
		}
		rows, err := s.idx.manifestChunks(string(fileSha), 0, m.ChunkCount)
		if err != nil {
			return core.FileManifest{}, err
		}
		if len(rows) != m.ChunkCount {
			return core.FileManifest{}, core.E(core.ErrInternal, "blob: manifest chunks incomplete")
		}
		chunks := make([]core.Chunk, len(rows))
		for i, c := range rows {
			chunks[i] = core.Chunk{Index: c.Index, Off: c.Off, N: c.N, Sha: core.Hash(c.Sha)}
		}
		return core.FileManifest{FileSha: fileSha, Size: m.Size, ChunkSize: m.ChunkSize, ChunkCount: m.ChunkCount, Chunks: chunks}, nil
	}
	f, _, size, err := s.openResolved(fileSha)
	if err != nil {
		return core.FileManifest{}, err
	}
	_ = f.Close()
	fm := core.FileManifest{FileSha: fileSha, Size: size, ChunkSize: core.ChunkSize, ChunkCount: 0, Chunks: []core.Chunk{}}
	if size > 0 {
		fm.ChunkCount = 1
		fm.Chunks = []core.Chunk{{Index: 0, Off: 0, N: size, Sha: fileSha}}
	}
	return fm, nil
}

func (s *Store) manifestPage(fileSha core.Hash, after, limit int) (core.ChunkManifestResult, error) {
	if _, err := s.path(fileSha); err != nil {
		return core.ChunkManifestResult{}, err
	}
	if after < 0 {
		return core.ChunkManifestResult{}, core.E(core.ErrBadRequest, "blob: negative after %d", after)
	}
	if limit <= 0 {
		limit = core.ChunkManifestPageDefault
	}
	if limit > core.ChunkManifestPageMax {
		limit = core.ChunkManifestPageMax
	}
	m, ok, err := s.idx.manifest(string(fileSha))
	if err != nil {
		return core.ChunkManifestResult{}, err
	}
	if ok {
		if err := s.checkManifestAvailable(fileSha, m); err != nil {
			return core.ChunkManifestResult{}, err
		}
		res := core.ChunkManifestResult{
			FileSha: fileSha, Size: m.Size, ChunkSize: m.ChunkSize,
			ChunkCount: m.ChunkCount, Chunks: []core.Chunk{}, Next: m.ChunkCount,
		}
		if after >= m.ChunkCount {
			return res, nil
		}
		rows, err := s.idx.manifestChunks(string(fileSha), after, limit)
		if err != nil {
			return core.ChunkManifestResult{}, err
		}
		if len(rows) == 0 {
			return core.ChunkManifestResult{}, core.E(core.ErrInternal, "blob: manifest chunks missing")
		}
		chunks := make([]core.Chunk, len(rows))
		for i, c := range rows {
			chunks[i] = core.Chunk{Index: c.Index, Off: c.Off, N: c.N, Sha: core.Hash(c.Sha)}
		}
		res.Chunks = chunks
		res.Next = after + len(chunks)
		if res.Next > m.ChunkCount {
			res.Next = m.ChunkCount
		}
		return res, nil
	}
	f, _, size, err := s.openResolved(fileSha)
	if err != nil {
		return core.ChunkManifestResult{}, err
	}
	_ = f.Close()
	count := 0
	chunks := []core.Chunk{}
	if size > 0 {
		count = 1
		if after == 0 {
			chunks = []core.Chunk{{Index: 0, Off: 0, N: size, Sha: fileSha}}
		}
	}
	return core.ChunkManifestResult{
		FileSha: fileSha, Size: size, ChunkSize: core.ChunkSize,
		ChunkCount: count, Chunks: chunks, Next: count,
	}, nil
}

func (s *Store) segments(chunkSha core.Hash) ([]Segment, error) {
	if !core.ValidHash(chunkSha) {
		return nil, core.E(core.ErrBadRequest, "blob: invalid chunk sha")
	}
	rows, err := s.idx.segments(string(chunkSha))
	if err != nil {
		return nil, err
	}
	out := make([]Segment, len(rows))
	for i, r := range rows {
		out[i] = Segment{FileSha: core.Hash(r.FileSha), Index: r.Index, Off: r.Off, N: r.N, ChunkSha: chunkSha}
	}
	return out, nil
}

func (s *Store) openChunk(fileSha core.Hash, idx int) (core.Chunk, io.ReadCloser, error) {
	if _, err := s.path(fileSha); err != nil {
		return core.Chunk{}, nil, err
	}
	if idx < 0 {
		return core.Chunk{}, nil, core.E(core.ErrBadRequest, "blob: negative chunk index")
	}
	m, ok, err := s.idx.manifest(string(fileSha))
	if err != nil {
		return core.Chunk{}, nil, err
	}
	if !ok {
		f, _, size, oerr := s.openResolved(fileSha)
		if oerr != nil {
			return core.Chunk{}, nil, oerr
		}
		if idx != 0 || size <= 0 {
			_ = f.Close()
			return core.Chunk{}, nil, core.E(core.ErrNotFound, "blob: chunk not found")
		}
		ch := core.Chunk{Index: 0, Off: 0, N: size, Sha: fileSha}
		return ch, &rangeReader{f: f, r: io.LimitReader(f, size)}, nil
	}
	if err := s.checkManifestAvailable(fileSha, m); err != nil {
		return core.Chunk{}, nil, err
	}
	if idx >= m.ChunkCount {
		return core.Chunk{}, nil, core.E(core.ErrNotFound, "blob: chunk not found")
	}
	rec, found, err := s.idx.chunk(string(fileSha), idx)
	if err != nil {
		return core.Chunk{}, nil, err
	}
	if !found {
		return core.Chunk{}, nil, core.E(core.ErrNotFound, "blob: chunk not found")
	}
	rc, err := s.openChunkReader(fileSha, rec, 0, rec.N)
	if err != nil {
		return core.Chunk{}, nil, err
	}
	ch := core.Chunk{Index: rec.Index, Off: rec.Off, N: rec.N, Sha: core.Hash(rec.Sha)}
	return ch, rc, nil
}

type manifestPart struct {
	rec      chunkRecord
	localOff int64
	take     int64
}

// openChunkReader 读取 chunk 的 [localOff, localOff+take)：
// 先找 chunk CAS（blobs/<chunk_sha>），否则回退到父文件的外部引用 range（同样校验 size/mtime）。
func (s *Store) openChunkReader(fileSha core.Hash, rec chunkRecord, localOff, take int64) (io.ReadCloser, error) {
	if localOff < 0 || take < 0 || localOff+take > rec.N {
		return nil, core.E(core.ErrRange, "blob: chunk slice out of range")
	}
	if take == 0 {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	if core.ValidHash(core.Hash(rec.Sha)) {
		p, err := s.path(core.Hash(rec.Sha))
		if err == nil {
			if st, serr := os.Stat(p); serr == nil {
				if !st.Mode().IsRegular() {
					return nil, core.E(core.ErrInternal, "blob: chunk cas not regular")
				}
				if st.Size() != rec.N {
					return nil, core.E(core.ErrInternal, "blob: chunk cas size mismatch")
				}
				f, oerr := os.Open(p)
				if oerr != nil {
					return nil, core.E(core.ErrInternal, "blob: open chunk cas: %v", oerr)
				}
				return sliceOpenFile(f, localOff, take)
			} else if !errors.Is(serr, os.ErrNotExist) {
				return nil, core.E(core.ErrInternal, "blob: stat chunk cas: %v", serr)
			}
		}
	}
	row, ok, err := s.idx.get(string(fileSha))
	if err != nil {
		return nil, err
	}
	if ok && row.ExtPath != "" {
		f, _, size, oerr := s.openResolved(fileSha)
		if oerr != nil {
			return nil, oerr
		}
		if rec.Off < 0 || rec.N <= 0 || rec.Off+rec.N > size {
			_ = f.Close()
			return nil, core.E(core.ErrNotFound, "blob: chunk out of external file")
		}
		return sliceOpenFile(f, rec.Off+localOff, take)
	}
	return nil, core.E(core.ErrNotFound, "blob: chunk not found")
}

func sliceOpenFile(f *os.File, off, n int64) (io.ReadCloser, error) {
	if off > 0 {
		if _, err := f.Seek(off, io.SeekStart); err != nil {
			_ = f.Close()
			return nil, core.E(core.ErrInternal, "blob: seek chunk: %v", err)
		}
	}
	return &rangeReader{f: f, r: io.LimitReader(f, n)}, nil
}

func (s *Store) openManifestRange(m manifestRecord, off, n int64) (io.ReadCloser, error) {
	if off < 0 || off > m.Size {
		return nil, core.E(core.ErrRange, "blob: offset %d out of range [0,%d]", off, m.Size)
	}
	if n <= 0 || n > m.Size-off {
		n = m.Size - off
	}
	if n == 0 {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	end := off + n
	rows, err := s.idx.chunksInRange(m.FileSha, off, end)
	if err != nil {
		return nil, err
	}
	parts := make([]manifestPart, 0, len(rows))
	cursor := off
	for _, rec := range rows {
		if rec.Off > cursor {
			return nil, core.E(core.ErrNotFound, "blob: manifest chunk gap")
		}
		cEnd := rec.Off + rec.N
		if cEnd <= cursor {
			continue
		}
		start := cursor
		if start < rec.Off {
			start = rec.Off
		}
		partEnd := cEnd
		if partEnd > end {
			partEnd = end
		}
		if partEnd <= start {
			continue
		}
		parts = append(parts, manifestPart{rec: rec, localOff: start - rec.Off, take: partEnd - start})
		cursor = partEnd
		if cursor >= end {
			break
		}
	}
	if cursor < end || len(parts) == 0 {
		return nil, core.E(core.ErrNotFound, "blob: manifest chunk gap")
	}
	r := &manifestRangeReader{s: s, fileSha: core.Hash(m.FileSha), parts: parts}
	if err := r.openPart(0); err != nil {
		return nil, err
	}
	return r, nil
}

type manifestRangeReader struct {
	s       *Store
	fileSha core.Hash
	parts   []manifestPart
	i       int
	cur     io.ReadCloser
	remain  int64
}

func (r *manifestRangeReader) openPart(i int) error {
	if r.cur != nil {
		_ = r.cur.Close()
		r.cur = nil
	}
	p := r.parts[i]
	rc, err := r.s.openChunkReader(r.fileSha, p.rec, p.localOff, p.take)
	if err != nil {
		return err
	}
	r.i = i
	r.cur = rc
	r.remain = p.take
	return nil
}

func (r *manifestRangeReader) Read(p []byte) (int, error) {
	for {
		if r.cur == nil {
			return 0, io.EOF
		}
		if r.remain == 0 {
			if r.i+1 >= len(r.parts) {
				_ = r.cur.Close()
				r.cur = nil
				return 0, io.EOF
			}
			if err := r.openPart(r.i + 1); err != nil {
				return 0, err
			}
			continue
		}
		if int64(len(p)) > r.remain {
			p = p[:r.remain]
		}
		n, err := r.cur.Read(p)
		r.remain -= int64(n)
		if err == io.EOF {
			if r.remain > 0 {
				return n, io.ErrUnexpectedEOF
			}
			if n > 0 {
				return n, nil
			}
			continue
		}
		return n, err
	}
}

func (r *manifestRangeReader) Close() error {
	if r.cur != nil {
		err := r.cur.Close()
		r.cur = nil
		return err
	}
	return nil
}

type rangeReader struct {
	f *os.File
	r io.Reader
}

func (rr *rangeReader) Read(p []byte) (int, error) { return rr.r.Read(p) }

func (rr *rangeReader) Close() error { return rr.f.Close() }
