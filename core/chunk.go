package core

// 分块（chunk）契约：协议仍为 v1，新能力只经 hello.caps + x.chunk.* 扩展暴露。
const (
	// ChunkCaps 是节点支持分块扩展的能力位。
	ChunkCaps = "chunk.v1"
	// ChunkSize 是第一版固定分块大小：1 MiB。
	ChunkSize = 1 << 20
	// ChunkManifestPageDefault / ChunkManifestPageMax 是 manifest 分页默认 / 最大条数。
	ChunkManifestPageDefault = 256
	ChunkManifestPageMax     = 1024
)

// Chunk 是文件内的一个片段：索引 + 字节范围 + 片段 sha256。
type Chunk struct {
	Index int   `json:"i"`
	Off   int64 `json:"off"`
	N     int64 `json:"n"`
	Sha   Hash  `json:"sha"`
}

// FileManifest 是一个文件的完整分块清单（非线上单帧，由 manifest 分页拼出）。
type FileManifest struct {
	FileSha    Hash    `json:"fileSha"`
	Size       int64   `json:"size"`
	ChunkSize  int64   `json:"chunkSize"`
	ChunkCount int     `json:"chunkCount"`
	Chunks     []Chunk `json:"chunks"`
}

// ChunkManifestParams 是 x.chunk.manifest 的入参。
type ChunkManifestParams struct {
	FileSha Hash `json:"fileSha"`
	After   int  `json:"after,omitempty"`
	Limit   int  `json:"limit,omitempty"`
}

// ChunkManifestResult 是 x.chunk.manifest 一页的成功回包字段（ok:true 平铺）。
type ChunkManifestResult struct {
	FileSha    Hash    `json:"fileSha"`
	Size       int64   `json:"size"`
	ChunkSize  int64   `json:"chunkSize"`
	ChunkCount int     `json:"chunkCount"`
	Chunks     []Chunk `json:"chunks"`
	Next       int     `json:"next"`
}

// ChunkOpenParams 是 x.chunk.open 的入参：按 (fileSha, idx) 取块，禁止按 chunk sha 裸查。
type ChunkOpenParams struct {
	FileSha Hash `json:"fileSha"`
	Index   int  `json:"idx"`
}

// ChunkOpenHeader 是 x.chunk.open 响应首帧（之后跟 Size 字节原始数据）。
type ChunkOpenHeader struct {
	FileSha Hash  `json:"fileSha"`
	Index   int   `json:"idx"`
	Sha     Hash  `json:"sha"`
	Size    int64 `json:"size"`
}
