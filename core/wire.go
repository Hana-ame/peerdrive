package core

import (
	"encoding/json"
	"io"
)

// MaxMsg 是单帧 JSON 的上限：1 MiB。
const MaxMsg = 1 << 20

// Request 是请求帧（一条流一个请求的首帧）。
type Request struct {
	V  int             `json:"v"`
	M  string          `json:"m"`
	ID uint64          `json:"id"`
	P  json.RawMessage `json:"p,omitempty"`
}

// ErrorResponse 是错误响应帧（成功响应无信封，直接写 {"ok":true,...方法字段}）。
type ErrorResponse struct {
	OK   bool    `json:"ok"`
	Code ErrCode `json:"code"`
	Msg  string  `json:"msg"`
}

// HelloParams 是 hello 的入参。
type HelloParams struct {
	V     int      `json:"v"`
	Caps  []string `json:"caps,omitempty"`
	Token string   `json:"token,omitempty"`
}

// HelloResult 是 hello 的成功回包（平铺在 "ok":true 旁边）。
type HelloResult struct {
	Node  NodeInfo `json:"node"`
	Scope string   `json:"scope"`
}

// ShareGetResult 是 share.get 的成功回包。
// Next 非空表示还有下一页（分页调用）：原样作为下一次 ShareGetParams.After 传回。
type ShareGetResult struct {
	Snapshot ShareSnapshot `json:"snapshot"`
	Next     string        `json:"next,omitempty"`
}

// ShareGetParams 是 share.get 的入参。零值（缺省）= 整份快照（v1 行为，兼容旧客户端）；
// 带 After 或 Limit 时按 entry 游标分页，见 PaginateShareSnapshot。
type ShareGetParams struct {
	After string `json:"after,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

// BlobOpenParams 是 blob.open 的入参；Off 缺省 0，N<=0 表示到末尾。
type BlobOpenParams struct {
	Sha Hash  `json:"sha"`
	Off int64 `json:"off,omitempty"`
	N   int64 `json:"n,omitempty"`
}

// BlobOpenHeader 是 blob.open 响应首帧里平铺的元数据；之后跟 N 字节原始数据。
type BlobOpenHeader struct {
	Sha  Hash  `json:"sha"`
	Size int64 `json:"size"`
	Off  int64 `json:"off"`
	N    int64 `json:"n"`
}

// PingParams 是 ping 的入参（空对象）。
type PingParams struct{}

// PingResult 是 ping 的成功回包：服务端 unixnano。
type PingResult struct {
	T int64 `json:"t"`
}

// WriteMsg 写一帧：4 字节大端长度 + JSON。
func WriteMsg(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > MaxMsg {
		return E(ErrBadRequest, "frame too large: %d > %d", len(b), MaxMsg)
	}
	var hdr [4]byte
	n := uint32(len(b))
	hdr[0] = byte(n >> 24)
	hdr[1] = byte(n >> 16)
	hdr[2] = byte(n >> 8)
	hdr[3] = byte(n)
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

// ReadMsg 读一帧 WriteMsg 写出的帧并解到 v。
// 帧边界处 EOF 返回 io.EOF；读到一半短读返回 io.ErrUnexpectedEOF。
func ReadMsg(r io.Reader, v any) error {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	n := uint32(hdr[0])<<24 | uint32(hdr[1])<<16 | uint32(hdr[2])<<8 | uint32(hdr[3])
	if n == 0 {
		return E(ErrBadRequest, "empty frame")
	}
	if n > MaxMsg {
		return E(ErrBadRequest, "frame too large: %d > %d", n, MaxMsg)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return err
	}
	if err := json.Unmarshal(buf, v); err != nil {
		return E(ErrBadRequest, "bad frame json: %v", err)
	}
	return nil
}
