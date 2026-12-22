package transfer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"github.com/Hana-ame/peerdrive/core"
)

// Job.State 的取值。
const (
	StateQueued   = "queued"
	StateRunning  = "running"
	StateDone     = "done"
	StateFailed   = "failed"
	StateCanceled = "canceled"
)

// Event.Type 的取值。
const (
	EventStart    = "transfer.start"
	EventProgress = "transfer.progress"
	EventDone     = "transfer.done"
	EventFailed   = "transfer.failed"
	EventCanceled = "transfer.canceled"
)

// 默认值 / 内部常量（Options 里 <=0 的项用默认补上）。
const (
	defaultMaxJobs = 2
	defaultBuffer  = 256 << 10 // 256 KiB
	progressEvery  = 200 * time.Millisecond
)

// Job 是一次保存任务的快照（值拷贝；List/Get/Wait/Event 都拿到互不干扰的副本）。
type Job struct {
	ID        string    `json:"id"`
	Path      string    `json:"path"` // "collection/entrypath"
	Sha       core.Hash `json:"sha"`
	Size      int64     `json:"size"`
	Done      int64     `json:"done"`
	State     string    `json:"state"` // queued | running | done | failed | canceled
	Err       string    `json:"err,omitempty"`
	Dst       string    `json:"dst"`
	StartedAt time.Time `json:"startedAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Event 是任务生命周期事件（api 可把它直接投递到 SSE）。
type Event struct {
	Type string `json:"type"` // transfer.start | transfer.progress | transfer.done | transfer.failed | transfer.canceled
	Job  Job    `json:"job"`
}

// Options 是 Manager 的构造参数。
type Options struct {
	Sources []Source    // 按优先级尝试；v1 = [LocalSource, PeerSource]
	MaxJobs int         // 同时 running 的任务上限；默认 2
	OnEvent func(Event) // 可选；可能被多个任务 goroutine 并发调用
	Buffer  int         // 拷贝缓冲字节数；默认 256 KiB
	// ChunkProviders 可选：对端支持 chunk.v1 时优先走 ChunkFetcher（分块并发 +
	// 逐块重试 + .part.state 位图续传）；取不到 manifest 时回退 Sources。
	ChunkProviders   []ChunkProvider
	ChunkConcurrency int // 默认 4
	ChunkMaxAttempts int // 默认 3
}

// Manager 管理保存任务：map[jobID]*job + 每任务 1 goroutine + 并发信号量。
type Manager struct {
	opts Options
	sem  chan struct{}

	mu       sync.Mutex
	jobs     map[string]*job
	order    []string // 创建顺序（List 按它返回）
	fallback uint64   // crypto/rand 失败时的 ID 计数器
}

// job 是一个任务的可变状态；所有字段由 mu 保护。
type job struct {
	mu     sync.Mutex
	snap   Job
	done   chan struct{} // 进入终态时 close（只 close 一次）
	closed bool          // 是否已进入终态
	cancel context.CancelFunc
}

// NewManager 构造 Manager；Options 里的 0 值用默认补上。
func NewManager(opts Options) *Manager {
	if opts.MaxJobs <= 0 {
		opts.MaxJobs = defaultMaxJobs
	}
	if opts.Buffer <= 0 {
		opts.Buffer = defaultBuffer
	}
	if opts.Sources == nil {
		opts.Sources = []Source{}
	}
	return &Manager{
		opts: opts,
		sem:  make(chan struct{}, opts.MaxJobs),
		jobs: make(map[string]*job),
	}
}

// Save 同步创建任务（state=queued）并起 goroutine 执行，立刻返回 jobID。
// 状态机：queued → running → done | failed | canceled。
// ctx 取消与 Cancel(id) 同效：任务转 canceled 并保留 .part。
func (m *Manager) Save(ctx context.Context, jobPath string, entry core.Entry, dst string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !core.ValidHash(entry.Sha) {
		return "", core.E(core.ErrBadRequest, "invalid sha %q", entry.Sha)
	}
	if entry.Size < 0 {
		return "", core.E(core.ErrBadRequest, "invalid size %d", entry.Size)
	}
	if dst == "" {
		return "", core.E(core.ErrBadRequest, "empty dst")
	}
	jobCtx, cancel := context.WithCancel(ctx)
	now := time.Now()

	m.mu.Lock()
	id := m.newIDLocked()
	j := &job{
		snap: Job{
			ID:        id,
			Path:      jobPath,
			Sha:       entry.Sha,
			Size:      entry.Size,
			State:     StateQueued,
			Dst:       dst,
			StartedAt: now,
			UpdatedAt: now,
		},
		done:   make(chan struct{}),
		cancel: cancel,
	}
	m.jobs[id] = j
	m.order = append(m.order, id)
	m.mu.Unlock()

	go m.run(jobCtx, j, entry)
	return id, nil
}

// List 按创建顺序返回所有任务的当前快照（永远非 nil）。
func (m *Manager) List() []Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Job, 0, len(m.order))
	for _, id := range m.order {
		if j, ok := m.jobs[id]; ok {
			out = append(out, j.snapshot())
		}
	}
	return out
}

// Get 返回指定任务的当前快照；不存在时 ok=false。
func (m *Manager) Get(id string) (Job, bool) {
	j, ok := m.lookup(id)
	if !ok {
		return Job{}, false
	}
	return j.snapshot(), true
}

// Cancel 请求取消任务：转 canceled 并保留 .part（可续传）。
// 未知 id → NOT_FOUND；已终态 → BAD_REQUEST。
func (m *Manager) Cancel(id string) error {
	j, ok := m.lookup(id)
	if !ok {
		return core.E(core.ErrNotFound, "unknown job %q", id)
	}
	j.mu.Lock()
	if j.closed {
		state := j.snap.State
		j.mu.Unlock()
		return core.E(core.ErrBadRequest, "job %s already %s", id, state)
	}
	j.cancel()
	j.mu.Unlock()
	return nil
}

// Wait 阻塞到任务进入终态并返回最终 Job 快照（成败看 Job.State / Job.Err）。
// 未知 id → NOT_FOUND；ctx 先结束 → 返回当前快照 + ctx.Err()。
func (m *Manager) Wait(ctx context.Context, id string) (Job, error) {
	j, ok := m.lookup(id)
	if !ok {
		return Job{}, core.E(core.ErrNotFound, "unknown job %q", id)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-j.done:
		return j.snapshot(), nil
	case <-ctx.Done():
		return j.snapshot(), ctx.Err()
	}
}

func (m *Manager) lookup(id string) (*job, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	return j, ok
}

// run 是每任务 1 goroutine 的主体：抢并发槽 → running → saveOne → 终态。
func (m *Manager) run(ctx context.Context, j *job, entry core.Entry) {
	defer j.cancel()

	if ctx.Err() != nil { // 排队前就被取消了
		m.finish(j, StateCanceled, "", -1)
		return
	}
	select {
	case m.sem <- struct{}{}:
	case <-ctx.Done():
		m.finish(j, StateCanceled, "", -1)
		return
	}
	defer func() { <-m.sem }()

	m.emit(EventStart, j.markRunning())

	if state, done, errMsg, handled := m.tryChunkSave(ctx, j, entry); handled {
		m.finish(j, state, errMsg, done)
		return
	}
	state, done, errMsg := m.saveOne(ctx, j, entry)
	m.finish(j, state, errMsg, done)
}

// snapshot 返回任务当前状态的副本。
func (j *job) snapshot() Job {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.snap
}

// markRunning 把 queued 置为 running 并返回快照。
func (j *job) markRunning() Job {
	j.mu.Lock()
	j.snap.State = StateRunning
	j.snap.UpdatedAt = time.Now()
	snap := j.snap
	j.mu.Unlock()
	return snap
}

// finish 把任务置为终态（done | failed | canceled），close(done) 只生效一次，然后发终态事件。
// done < 0 表示保留现有 Done（例：排队中被取消）。
func (m *Manager) finish(j *job, state, errMsg string, done int64) {
	j.mu.Lock()
	if j.closed {
		j.mu.Unlock()
		return
	}
	j.snap.State = state
	j.snap.Err = errMsg
	if done >= 0 {
		j.snap.Done = done
	}
	j.snap.UpdatedAt = time.Now()
	j.closed = true
	final := j.snap
	close(j.done)
	j.mu.Unlock()

	m.emit("transfer."+state, final)
}

// reportProgress 更新 Done 并发一条 transfer.progress（时间节流由调用方做）。
func (m *Manager) reportProgress(j *job, done int64) {
	j.mu.Lock()
	if j.closed {
		j.mu.Unlock()
		return
	}
	j.snap.Done = done
	j.snap.UpdatedAt = time.Now()
	snap := j.snap
	j.mu.Unlock()
	m.emit(EventProgress, snap)
}

// emit 调 OnEvent（不持锁，避免回调重入 Manager 时死锁）。
func (m *Manager) emit(typ string, snapshot Job) {
	if m.opts.OnEvent != nil {
		m.opts.OnEvent(Event{Type: typ, Job: snapshot})
	}
}

// newIDLocked 生成 8 位 hex 的任务 ID（randHex(4)）；调用方须持有 m.mu。
func (m *Manager) newIDLocked() string {
	for i := 0; i < 16; i++ {
		var b [4]byte
		if _, err := rand.Read(b[:]); err == nil {
			id := hex.EncodeToString(b[:])
			if _, exists := m.jobs[id]; !exists {
				return id
			}
			continue
		}
		m.fallback++
		id := fmt.Sprintf("%08x", uint32(m.fallback))
		if _, exists := m.jobs[id]; !exists {
			return id
		}
	}
	for { // 极端兜底：绕开随机数继续找不撞的 ID
		m.fallback++
		id := fmt.Sprintf("f%07x", m.fallback&0xfffffff)
		if _, exists := m.jobs[id]; !exists {
			return id
		}
	}
}
