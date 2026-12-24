// Package library 管理合集（collections），并把 scope 解析为带版本号的 ShareSnapshot。
//
// 存储：<dir>/collections/<name>.json；不做内存缓存（每次调用读盘），
// 写入一律 tmp + rename，读改写用 withLock（unix flock / windows LockFileEx）串行化。
// 对外只经本文件（api.go）暴露接口；不管字节、不管传输。
package library

import (
	"sync"

	"github.com/Hana-ame/peerdrive/core"
)

// Library 是 dir 下的合集目录。
// 合集 JSON 不做常驻缓存（写操作读改写走磁盘锁）；只缓存各 scope 的 allow 集合（sha 集合），
// 以合集文件指纹（文件名+mtime+size）失效，见 share.go allowSetFor。
type Library struct {
	dir string

	allowMu    sync.Mutex
	allowCache map[string]allowEntry
}

// Open 打开（不存在则创建）dir：<dir>/collections/。
func Open(dir string) (*Library, error) { return openLibrary(dir) }

// PutCollection 全量替换合集：校验 name / 路径 / 重复 / sha / size，entries 按 Path 排序后原子写入。
func (l *Library) PutCollection(c core.Collection) error { return l.putCollection(c) }

// AddEntry 往合集追加一条 entry（合集不存在则建；同 Path 已存在则替换），返回写入后的合集。
func (l *Library) AddEntry(collection string, e core.Entry) (core.Collection, error) {
	return l.addEntry(collection, e)
}

// GetCollection 读一个合集；不存在返回 NOT_FOUND。
func (l *Library) GetCollection(name string) (core.Collection, error) {
	return l.getCollection(name)
}

// ListCollections 列出全部合集，按 Name 排序；没有时返回空切片（非 nil）。
func (l *Library) ListCollections() ([]core.Collection, error) { return l.listCollections() }

// DeleteCollection 删除合集；不存在返回 NOT_FOUND。
func (l *Library) DeleteCollection(name string) error { return l.deleteCollection(name) }

// SnapshotFor 返回某个 scope 的共享快照：""/"all" = 全量；"col[/prefix]" = 过滤后（prefix 按路径边界匹配）。
func (l *Library) SnapshotFor(scope string) (core.ShareSnapshot, error) {
	return l.snapshotFor(scope)
}

// Allows 报告 scope 的共享面是否含该 sha：不在 scope 内 → (false, nil)；
// scope 格式非法 / 合集缺失 / 合集 JSON 损坏 → (false, error)，保留 core 错误码。
func (l *Library) Allows(scope string, sha core.Hash) (bool, error) { return l.allows(scope, sha) }

// ValidScope 校验 scope 可用：""/"all" 通过；否则必须是 "col" 或 "col/prefix" 且合集存在。
func (l *Library) ValidScope(scope string) error {
	if scope == "" || scope == "all" {
		return nil
	}
	spec, err := parseRoot(scope)
	if err != nil {
		return err
	}
	_, err = l.readCollection(spec.col)
	return err
}

// ValidName 报告合集名是否合法：^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$。
func ValidName(name string) bool { return validName(name) }

// ValidEntryPath 校验合集内相对路径；非法返回 *core.Error{BAD_REQUEST}。
func ValidEntryPath(p string) error { return validEntryPath(p) }

// SafeDest 把 entryPath 解析为 outDir 下的落盘目标；穿越、symlink（含已存在的父目录段）一律拒。
func SafeDest(outDir, entryPath string) (string, error) { return safeDest(outDir, entryPath) }
