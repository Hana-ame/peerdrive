// Package core 定义 1214 全仓唯一的共享数据类型、线上信封与错误码。
// 规矩：core 只 import 标准库，不放任何 IO / 业务逻辑。
package core

// ProtocolVersion 是线上协议 v1 的版本号。
const ProtocolVersion = 1

// Hash 是文件的 sha256，64 位小写 hex。
type Hash string

// Entry 是合集里的一条文件记录；Path 相对合集根，'/' 分隔，禁止 .. / 绝对路径 / 反斜杠。
type Entry struct {
	Path string `json:"path"`
	Sha  Hash   `json:"sha"`
	Size int64  `json:"size"`
}

// Collection 是一个具名合集；Entries 永远按 Path 字典序排序。
type Collection struct {
	Name    string  `json:"name"`
	Entries []Entry `json:"entries"`
}

// ShareSnapshot 是对外暴露的唯一共享视图；Version 是 16 位 hex。
type ShareSnapshot struct {
	Version     string       `json:"version"`
	Collections []Collection `json:"collections"`
}

// NodeInfo 是 hello 回来的节点身份；NodeID 是 32 位 hex。
type NodeInfo struct {
	NodeID string   `json:"nodeId"`
	Proto  string   `json:"proto,omitempty"`
	Caps   []string `json:"caps"`
}
