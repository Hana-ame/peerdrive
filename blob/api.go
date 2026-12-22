// Package blob 实现内容寻址存储（CAS）与唯一的 blob 索引表。
//
// 磁盘布局：<root>/blobs/<sha[:2]>/<sha>、<root>/tmp/<rand>.part、<root>/blob.db。
// 对外只经本文件（api.go）暴露接口；不感知合集概念，不含网络。
package blob

import (
	"io"

	"github.com/Hana-ame/peerdrive/core"
)

// Info 是一条 blob 的元数据。
type Info struct {
	Sha     core.Hash
	Size    int64
	Name    string // 仅显示用，可空
	AddedAt int64  // unix 秒
	ExtPath string `json:"-"` // 非空表示外部引用（绝对路径），仅本地可见
}

// Store 是 root 下的 CAS + 索引，可并发使用。
type Store struct {
	root  string
	blobs string
	tmp   string
	idx   index
}

// Open 打开（不存在则创建）root 下的存储：blobs/、tmp/、blob.db。
func Open(root string) (*Store, error) { return openStore(root) }

// Close 关闭索引；Open 返回的 reader 独立于 Store，可读完再自行 Close。
func (s *Store) Close() error {
	if s == nil || s.idx == nil {
		return nil
	}
	return s.idx.close()
}

// Put 流式读 r 写入 CAS，返回内容的 sha256 与字节数；相同内容自动去重。
func (s *Store) Put(r io.Reader) (core.Hash, int64, error) { return s.put(r, "") }

// PutNamed 同 Put，并把 name 记入索引；已有记录保留旧名。
func (s *Store) PutNamed(r io.Reader, name string) (core.Hash, int64, error) {
	return s.put(r, name)
}

// PutRef 对外部文件流式计算 sha256 并登记外部路径，不拷贝进 blobs/。
// 只有登记成功的 sha 才能通过 Stat/Open/Has 访问；文件缺失或 size/mtime 变化返回 NOT_FOUND。
func (s *Store) PutRef(filePath, name string) (core.Hash, int64, error) {
	return s.putRef(filePath, name)
}

// Open 返回 sha 对应 blob 的 [off, off+n) 字节；n<=0 表示到末尾，超出自动 clamp。
// 非法 sha 返回 BAD_REQUEST（先校验再拼路径），off 越界返回 RANGE，文件不存在返回 NOT_FOUND。
func (s *Store) Open(sha core.Hash, off, n int64) (io.ReadCloser, error) {
	return s.openRange(sha, off, n)
}

// Stat 返回 blob 元数据；索引缺行但文件在时以文件大小为准、AddedAt=0 兜底。
func (s *Store) Stat(sha core.Hash) (Info, error) { return s.stat(sha) }

// Has 报告 sha 对应的 blob 文件是否存在（不查索引）。
func (s *Store) Has(sha core.Hash) bool { return s.has(sha) }
