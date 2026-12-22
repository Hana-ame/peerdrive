package transfer_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hana-ame/peerdrive/core"
	"github.com/Hana-ame/peerdrive/transfer"
)

func shaOf(b []byte) core.Hash {
	h := sha256.Sum256(b)
	return core.Hash(hex.EncodeToString(h[:]))
}

// pattern 造一段可复现的字节（不同位置内容不同，便于暴露错位）。
func pattern(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*31 + i/251)
	}
	return b
}

// ---- fake Source ----

// memSource 是内存 fake：从 off 起吐 data[off:]；可注入 openErr / 每次 Read 的延迟与块大小。
type memSource struct {
	name    string
	data    []byte
	openErr error
	delay   time.Duration // 每次 Read 延迟
	chunk   int           // 每次 Read 最多给多少字节（0=不限）

	mu   sync.Mutex
	offs []int64
}

func (s *memSource) Name() string { return s.name }

func (s *memSource) Open(ctx context.Context, _ core.Hash, off int64) (io.ReadCloser, error) {
	s.mu.Lock()
	s.offs = append(s.offs, off)
	s.mu.Unlock()
	if s.openErr != nil {
		return nil, s.openErr
	}
	if off < 0 || off > int64(len(s.data)) {
		return nil, core.E(core.ErrRange, "bad off %d", off)
	}
	if s.delay == 0 && s.chunk == 0 {
		return io.NopCloser(bytes.NewReader(s.data[off:])), nil
	}
	return &slowReader{ctx: ctx, data: s.data[off:], delay: s.delay, chunk: s.chunk}, nil
}

func (s *memSource) offsets() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int64(nil), s.offs...)
}

type slowReader struct {
	ctx   context.Context
	data  []byte
	pos   int
	delay time.Duration
	chunk int
}

func (r *slowReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	if r.delay > 0 {
		select {
		case <-time.After(r.delay):
		case <-r.ctx.Done():
			return 0, r.ctx.Err()
		}
	}
	n := len(p)
	if r.chunk > 0 && n > r.chunk {
		n = r.chunk
	}
	if rem := len(r.data) - r.pos; n > rem {
		n = rem
	}
	n = copy(p[:n], r.data[r.pos:r.pos+n])
	r.pos += n
	return n, nil
}

func (r *slowReader) Close() error { return nil }

// gatedSource：第一次 Read 吐出 first 字节，之后阻塞在 Read 直到 Close（模拟挂住的慢源）。
type gatedSource struct {
	data      []byte
	first     int
	blocked   chan struct{}
	blockOnce sync.Once
}

func newGatedSource(data []byte, first int) *gatedSource {
	return &gatedSource{data: data, first: first, blocked: make(chan struct{})}
}

func (g *gatedSource) Name() string { return "gated" }

func (g *gatedSource) Open(_ context.Context, _ core.Hash, off int64) (io.ReadCloser, error) {
	return &gatedReader{src: g, data: g.data[off:], first: g.first, closed: make(chan struct{})}, nil
}

type gatedReader struct {
	src      *gatedSource
	data     []byte
	pos      int
	first    int
	closed   chan struct{}
	closeOne sync.Once
}

func (r *gatedReader) Read(p []byte) (int, error) {
	if r.pos < r.first {
		n := r.first - r.pos
		if n > len(p) {
			n = len(p)
		}
		if rem := len(r.data) - r.pos; n > rem {
			n = rem
		}
		copy(p[:n], r.data[r.pos:r.pos+n])
		r.pos += n
		return n, nil
	}
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	r.src.blockOnce.Do(func() { close(r.src.blocked) })
	<-r.closed
	return 0, io.ErrClosedPipe
}

func (r *gatedReader) Close() error {
	r.closeOne.Do(func() { close(r.closed) })
	return nil
}

// ---- event collector ----

type eventLog struct {
	mu     sync.Mutex
	events []transfer.Event
}

func (l *eventLog) add(ev transfer.Event) {
	l.mu.Lock()
	l.events = append(l.events, ev)
	l.mu.Unlock()
}

func (l *eventLog) all() []transfer.Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]transfer.Event(nil), l.events...)
}

func (l *eventLog) count(typ string) int {
	n := 0
	for _, ev := range l.all() {
		if ev.Type == typ {
			n++
		}
	}
	return n
}

func waitOrFail(t *testing.T, g *gatedSource, what string) {
	t.Helper()
	select {
	case <-g.blocked:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: source never reached the blocking read", what)
	}
}

// ---- tests ----

func TestSaveNormal(t *testing.T) {
	data := pattern(1 << 20) // 1 MiB
	src := &memSource{name: "local", data: data}
	log := &eventLog{}
	m := transfer.NewManager(transfer.Options{Sources: []transfer.Source{src}, OnEvent: log.add})

	dst := filepath.Join(t.TempDir(), "nested", "dir", "file.bin")
	entry := core.Entry{Path: "file.bin", Sha: shaOf(data), Size: int64(len(data))}
	id, err := m.Save(context.Background(), "col/file.bin", entry, dst)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if len(id) != 8 {
		t.Fatalf("job id = %q, want 8 hex chars", id)
	}
	job, err := m.Wait(context.Background(), id)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if job.State != transfer.StateDone {
		t.Fatalf("state = %q, err = %q, want done", job.State, job.Err)
	}
	if job.Done != entry.Size || job.Size != entry.Size || job.Sha != entry.Sha || job.Dst != dst || job.Path != "col/file.bin" {
		t.Fatalf("job = %+v", job)
	}
	if job.Err != "" {
		t.Fatalf("job.Err = %q, want empty", job.Err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read dst: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("dst content mismatch (len %d)", len(got))
	}
	if _, err := os.Stat(dst + ".part"); !os.IsNotExist(err) {
		t.Fatalf(".part should be gone after rename, stat err = %v", err)
	}
	if offs := src.offsets(); len(offs) != 1 || offs[0] != 0 {
		t.Fatalf("source offsets = %v, want [0]", offs)
	}

	evs := log.all()
	if len(evs) < 2 || evs[0].Type != transfer.EventStart || evs[len(evs)-1].Type != transfer.EventDone {
		t.Fatalf("events = %v, want start ... done", evTypes(evs))
	}
	if last := evs[len(evs)-1]; last.Job.State != transfer.StateDone || last.Job.Done != entry.Size {
		t.Fatalf("done event job = %+v", last.Job)
	}
	if get, ok := m.Get(id); !ok || get.State != transfer.StateDone {
		t.Fatalf("Get = %+v, %v", get, ok)
	}
	if list := m.List(); len(list) != 1 || list[0].ID != id {
		t.Fatalf("List = %+v", list)
	}
}

func evTypes(evs []transfer.Event) []string {
	out := make([]string, len(evs))
	for i, ev := range evs {
		out[i] = ev.Type
	}
	return out
}

func TestSaveProgressEvents(t *testing.T) {
	data := pattern(512 << 10) // 512 KiB
	// 32 KiB/次、每次 50ms → ≈ 0.8s，足够触发 ≥1 次 200ms 节流的 progress。
	src := &memSource{name: "slow", data: data, delay: 50 * time.Millisecond, chunk: 32 << 10}
	log := &eventLog{}
	m := transfer.NewManager(transfer.Options{Sources: []transfer.Source{src}, OnEvent: log.add})

	dst := filepath.Join(t.TempDir(), "slow.bin")
	entry := core.Entry{Path: "slow.bin", Sha: shaOf(data), Size: int64(len(data))}
	id, err := m.Save(context.Background(), "col/slow.bin", entry, dst)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	job, err := m.Wait(context.Background(), id)
	if err != nil || job.State != transfer.StateDone {
		t.Fatalf("Wait: state=%q err=%v job.Err=%q", job.State, err, job.Err)
	}
	evs := log.all()
	if n := log.count(transfer.EventProgress); n < 1 {
		t.Fatalf("progress events = %d, want >= 1 (events=%v)", n, evTypes(evs))
	}
	prev := int64(-1)
	for _, ev := range evs {
		if ev.Type != transfer.EventProgress {
			continue
		}
		if ev.Job.Done < prev || ev.Job.Done > entry.Size {
			t.Fatalf("progress Done not monotonic/in-range: prev=%d now=%d size=%d", prev, ev.Job.Done, entry.Size)
		}
		if ev.Job.State != transfer.StateRunning {
			t.Fatalf("progress event state = %q, want running", ev.Job.State)
		}
		prev = ev.Job.Done
	}
}

func TestSaveResumeFromPart(t *testing.T) {
	data := pattern(300 << 10)
	const half = 120 << 10
	src := &memSource{name: "peer", data: data}
	m := transfer.NewManager(transfer.Options{Sources: []transfer.Source{src}})

	dst := filepath.Join(t.TempDir(), "resume.bin")
	if err := os.WriteFile(dst+".part", data[:half], 0o644); err != nil {
		t.Fatal(err)
	}
	entry := core.Entry{Path: "resume.bin", Sha: shaOf(data), Size: int64(len(data))}
	id, err := m.Save(context.Background(), "col/resume.bin", entry, dst)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	job, err := m.Wait(context.Background(), id)
	if err != nil || job.State != transfer.StateDone {
		t.Fatalf("Wait: state=%q err=%v job.Err=%q", job.State, err, job.Err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("dst mismatch: err=%v len=%d", err, len(got))
	}
	if offs := src.offsets(); len(offs) != 1 || offs[0] != half {
		t.Fatalf("source offsets = %v, want [%d]", offs, half)
	}
}

func TestSaveOversizedPartResets(t *testing.T) {
	data := pattern(300 << 10)
	src := &memSource{name: "local", data: data}
	m := transfer.NewManager(transfer.Options{Sources: []transfer.Source{src}})

	dst := filepath.Join(t.TempDir(), "over.bin")
	// 预置比 Size 更大的垃圾 .part
	if err := os.WriteFile(dst+".part", pattern(400<<10), 0o644); err != nil {
		t.Fatal(err)
	}
	entry := core.Entry{Path: "over.bin", Sha: shaOf(data), Size: int64(len(data))}
	id, err := m.Save(context.Background(), "col/over.bin", entry, dst)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	job, err := m.Wait(context.Background(), id)
	if err != nil || job.State != transfer.StateDone {
		t.Fatalf("Wait: state=%q err=%v job.Err=%q", job.State, err, job.Err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("dst mismatch: err=%v len=%d", err, len(got))
	}
	if offs := src.offsets(); len(offs) != 1 || offs[0] != 0 {
		t.Fatalf("source offsets = %v, want [0] (reset)", offs)
	}
}

func TestSaveCompletePartSkipsSource(t *testing.T) {
	data := pattern(64 << 10)
	src := &memSource{name: "local", data: data}
	m := transfer.NewManager(transfer.Options{Sources: []transfer.Source{src}})

	dst := filepath.Join(t.TempDir(), "complete.bin")
	if err := os.WriteFile(dst+".part", data, 0o644); err != nil {
		t.Fatal(err)
	}
	entry := core.Entry{Path: "complete.bin", Sha: shaOf(data), Size: int64(len(data))}
	id, _ := m.Save(context.Background(), "col/complete.bin", entry, dst)
	job, err := m.Wait(context.Background(), id)
	if err != nil || job.State != transfer.StateDone {
		t.Fatalf("Wait: state=%q err=%v job.Err=%q", job.State, err, job.Err)
	}
	if offs := src.offsets(); len(offs) != 0 {
		t.Fatalf("source should not be opened when .part == Size, offsets = %v", offs)
	}
	got, _ := os.ReadFile(dst)
	if !bytes.Equal(got, data) {
		t.Fatal("dst content mismatch")
	}
}

func TestSaveCompletePartCorruptIsRemoved(t *testing.T) {
	data := pattern(64 << 10)
	bad := append([]byte(nil), data...)
	bad[10] ^= 0xff
	src := &memSource{name: "local", data: data}
	m := transfer.NewManager(transfer.Options{Sources: []transfer.Source{src}})

	dst := filepath.Join(t.TempDir(), "badpart.bin")
	if err := os.WriteFile(dst+".part", bad, 0o644); err != nil {
		t.Fatal(err)
	}
	entry := core.Entry{Path: "badpart.bin", Sha: shaOf(data), Size: int64(len(data))}
	id, _ := m.Save(context.Background(), "col/badpart.bin", entry, dst)
	job, err := m.Wait(context.Background(), id)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if job.State != transfer.StateFailed {
		t.Fatalf("state = %q, want failed", job.State)
	}
	if !strings.Contains(job.Err, "sha mismatch") {
		t.Fatalf("job.Err = %q, want sha mismatch", job.Err)
	}
	if _, err := os.Stat(dst + ".part"); !os.IsNotExist(err) {
		t.Fatalf("bad .part must be removed, stat err = %v", err)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatalf("dst must not exist, stat err = %v", err)
	}
}

func TestSaveWrongBytesFailsAndRemovesPart(t *testing.T) {
	good := pattern(256 << 10)
	bad := append([]byte(nil), good...)
	bad[123] ^= 0x01
	src := &memSource{name: "peer", data: bad}
	m := transfer.NewManager(transfer.Options{Sources: []transfer.Source{src}})

	dst := filepath.Join(t.TempDir(), "corrupt.bin")
	entry := core.Entry{Path: "corrupt.bin", Sha: shaOf(good), Size: int64(len(good))}
	id, _ := m.Save(context.Background(), "col/corrupt.bin", entry, dst)
	job, err := m.Wait(context.Background(), id)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if job.State != transfer.StateFailed {
		t.Fatalf("state = %q, want failed", job.State)
	}
	if !strings.Contains(job.Err, "sha mismatch") {
		t.Fatalf("job.Err = %q, want sha mismatch", job.Err)
	}
	if _, err := os.Stat(dst + ".part"); !os.IsNotExist(err) {
		t.Fatalf(".part must be removed on sha mismatch, stat err = %v", err)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatalf("dst must not exist, stat err = %v", err)
	}
}

func TestSaveShortSourceFails(t *testing.T) {
	data := pattern(64 << 10)
	src := &memSource{name: "peer", data: data[:1000]} // 源提前 EOF
	m := transfer.NewManager(transfer.Options{Sources: []transfer.Source{src}})

	dst := filepath.Join(t.TempDir(), "short.bin")
	entry := core.Entry{Path: "short.bin", Sha: shaOf(data), Size: int64(len(data))}
	id, _ := m.Save(context.Background(), "col/short.bin", entry, dst)
	job, err := m.Wait(context.Background(), id)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if job.State != transfer.StateFailed {
		t.Fatalf("state = %q, want failed", job.State)
	}
	if !strings.Contains(job.Err, "sha mismatch") {
		t.Fatalf("job.Err = %q, want sha mismatch", job.Err)
	}
	if _, err := os.Stat(dst + ".part"); !os.IsNotExist(err) {
		t.Fatalf(".part must be removed on size mismatch, stat err = %v", err)
	}
}

func TestSaveCancelKeepsPart(t *testing.T) {
	data := pattern(64 << 10)
	const first = 1000
	src := newGatedSource(data, first)
	log := &eventLog{}
	m := transfer.NewManager(transfer.Options{Sources: []transfer.Source{src}, OnEvent: log.add})

	dst := filepath.Join(t.TempDir(), "cancel.bin")
	entry := core.Entry{Path: "cancel.bin", Sha: shaOf(data), Size: int64(len(data))}
	id, err := m.Save(context.Background(), "col/cancel.bin", entry, dst)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	waitOrFail(t, src, "cancel")

	if err := m.Cancel(id); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	job, err := m.Wait(context.Background(), id)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if job.State != transfer.StateCanceled {
		t.Fatalf("state = %q, want canceled", job.State)
	}
	if job.Done != first {
		t.Fatalf("job.Done = %d, want %d", job.Done, first)
	}
	part, err := os.ReadFile(dst + ".part")
	if err != nil {
		t.Fatalf(".part must be kept on cancel: %v", err)
	}
	if len(part) != first || !bytes.Equal(part, data[:first]) {
		t.Fatalf(".part content mismatch: len=%d want %d", len(part), first)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatalf("dst must not exist after cancel, stat err = %v", err)
	}
	if evs := log.all(); evs[len(evs)-1].Type != transfer.EventCanceled {
		t.Fatalf("last event = %q, want canceled (all=%v)", evs[len(evs)-1].Type, evTypes(evs))
	}
	// 终态后再 Cancel → BAD_REQUEST
	if err := m.Cancel(id); core.CodeOf(err) != core.ErrBadRequest {
		t.Fatalf("second Cancel err = %v, want BAD_REQUEST", err)
	}
}

func TestSaveCanceledByParentContext(t *testing.T) {
	data := pattern(32 << 10)
	src := newGatedSource(data, 500)
	m := transfer.NewManager(transfer.Options{Sources: []transfer.Source{src}})

	ctx, cancel := context.WithCancel(context.Background())
	dst := filepath.Join(t.TempDir(), "ctx.bin")
	entry := core.Entry{Path: "ctx.bin", Sha: shaOf(data), Size: int64(len(data))}
	id, err := m.Save(ctx, "col/ctx.bin", entry, dst)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	waitOrFail(t, src, "parent ctx")
	cancel()
	job, err := m.Wait(context.Background(), id)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if job.State != transfer.StateCanceled {
		t.Fatalf("state = %q, want canceled", job.State)
	}
	if _, err := os.Stat(dst + ".part"); err != nil {
		t.Fatalf(".part must be kept: %v", err)
	}
}

func TestSaveFallbackSource(t *testing.T) {
	data := pattern(32 << 10)
	bad := &memSource{name: "local", openErr: core.E(core.ErrNotFound, "not in local store")}
	good := &memSource{name: "peer", data: data}
	m := transfer.NewManager(transfer.Options{Sources: []transfer.Source{bad, good}})

	dst := filepath.Join(t.TempDir(), "fb.bin")
	entry := core.Entry{Path: "fb.bin", Sha: shaOf(data), Size: int64(len(data))}
	id, _ := m.Save(context.Background(), "col/fb.bin", entry, dst)
	job, err := m.Wait(context.Background(), id)
	if err != nil || job.State != transfer.StateDone {
		t.Fatalf("Wait: state=%q err=%v job.Err=%q", job.State, err, job.Err)
	}
	if len(bad.offsets()) != 1 || len(good.offsets()) != 1 {
		t.Fatalf("offsets bad=%v good=%v, want both tried once", bad.offsets(), good.offsets())
	}
	got, _ := os.ReadFile(dst)
	if !bytes.Equal(got, data) {
		t.Fatal("dst content mismatch")
	}
}

func TestSaveAllSourcesFail(t *testing.T) {
	e1 := core.E(core.ErrNotFound, "down")
	s1 := &memSource{name: "local", openErr: e1}
	s2 := &memSource{name: "peer", openErr: errors.New("dial refused")}
	m := transfer.NewManager(transfer.Options{Sources: []transfer.Source{s1, s2}})

	data := pattern(16 << 10)
	dst := filepath.Join(t.TempDir(), "fail.bin")
	entry := core.Entry{Path: "fail.bin", Sha: shaOf(data), Size: int64(len(data))}
	id, _ := m.Save(context.Background(), "col/fail.bin", entry, dst)
	job, err := m.Wait(context.Background(), id)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if job.State != transfer.StateFailed {
		t.Fatalf("state = %q, want failed", job.State)
	}
	if !strings.Contains(job.Err, "open source") || !strings.Contains(job.Err, "dial refused") {
		t.Fatalf("job.Err = %q, want open source + last err", job.Err)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatalf("dst must not exist, stat err = %v", err)
	}
}

func TestSaveNoSourcesFails(t *testing.T) {
	m := transfer.NewManager(transfer.Options{})
	data := pattern(1024)
	dst := filepath.Join(t.TempDir(), "nosrc.bin")
	entry := core.Entry{Path: "nosrc.bin", Sha: shaOf(data), Size: int64(len(data))}
	id, _ := m.Save(context.Background(), "col/nosrc.bin", entry, dst)
	job, _ := m.Wait(context.Background(), id)
	if job.State != transfer.StateFailed || !strings.Contains(job.Err, "no source") {
		t.Fatalf("job = %+v, want failed/no source", job)
	}
}

func TestSaveEmptyFile(t *testing.T) {
	src := &memSource{name: "local", data: []byte{}}
	m := transfer.NewManager(transfer.Options{Sources: []transfer.Source{src}})
	dst := filepath.Join(t.TempDir(), "empty.bin")
	entry := core.Entry{Path: "empty.bin", Sha: shaOf(nil), Size: 0}
	id, err := m.Save(context.Background(), "col/empty.bin", entry, dst)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	job, err := m.Wait(context.Background(), id)
	if err != nil || job.State != transfer.StateDone {
		t.Fatalf("Wait: state=%q err=%v job.Err=%q", job.State, err, job.Err)
	}
	st, err := os.Stat(dst)
	if err != nil {
		t.Fatalf("dst stat: %v", err)
	}
	if st.Size() != 0 {
		t.Fatalf("dst size = %d, want 0", st.Size())
	}
	if offs := src.offsets(); len(offs) != 0 {
		t.Fatalf("empty entry must not open the source, offsets = %v", offs)
	}
}

func TestSaveQueuedWaitsForSlot(t *testing.T) {
	data := pattern(64 << 10)
	src := newGatedSource(data, 100)
	m := transfer.NewManager(transfer.Options{Sources: []transfer.Source{src}, MaxJobs: 1})

	dir := t.TempDir()
	entry := core.Entry{Path: "x.bin", Sha: shaOf(data), Size: int64(len(data))}
	id1, err := m.Save(context.Background(), "col/x1.bin", entry, filepath.Join(dir, "x1.bin"))
	if err != nil {
		t.Fatalf("Save1: %v", err)
	}
	waitOrFail(t, src, "job1") // job1 占着唯一槽位并阻塞在读上

	id2, err := m.Save(context.Background(), "col/x2.bin", entry, filepath.Join(dir, "x2.bin"))
	if err != nil {
		t.Fatalf("Save2: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		j2, _ := m.Get(id2)
		if j2.State == transfer.StateQueued {
			break
		}
		if j2.State != transfer.StateQueued || time.Now().After(deadline) {
			t.Fatalf("job2 state = %q while slot is full, want queued", j2.State)
		}
		time.Sleep(5 * time.Millisecond)
	}

	if err := m.Cancel(id1); err != nil {
		t.Fatalf("Cancel1: %v", err)
	}
	if j1, _ := m.Wait(context.Background(), id1); j1.State != transfer.StateCanceled {
		t.Fatalf("job1 state = %q, want canceled", j1.State)
	}
	// 槽位释放后 job2 应进入 running（同样阻塞在 gated 源上）
	for {
		j2, _ := m.Get(id2)
		if j2.State == transfer.StateRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job2 never started after slot freed: state=%q", j2.State)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := m.Cancel(id2); err != nil {
		t.Fatalf("Cancel2: %v", err)
	}
	if j2, _ := m.Wait(context.Background(), id2); j2.State != transfer.StateCanceled {
		t.Fatalf("job2 state = %q, want canceled", j2.State)
	}
}

func TestSaveValidationAndLookup(t *testing.T) {
	m := transfer.NewManager(transfer.Options{})
	ctx := context.Background()
	good := shaOf([]byte("x"))

	if _, err := m.Save(ctx, "col/x", core.Entry{Sha: "nothex", Size: 1}, "dst"); core.CodeOf(err) != core.ErrBadRequest {
		t.Fatalf("bad sha err = %v, want BAD_REQUEST", err)
	}
	if _, err := m.Save(ctx, "col/x", core.Entry{Sha: good, Size: -1}, "dst"); core.CodeOf(err) != core.ErrBadRequest {
		t.Fatalf("bad size err = %v, want BAD_REQUEST", err)
	}
	if _, err := m.Save(ctx, "col/x", core.Entry{Sha: good, Size: 1}, ""); core.CodeOf(err) != core.ErrBadRequest {
		t.Fatalf("empty dst err = %v, want BAD_REQUEST", err)
	}
	if _, err := m.Wait(ctx, "nope"); core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("Wait unknown err = %v, want NOT_FOUND", err)
	}
	if err := m.Cancel("nope"); core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("Cancel unknown err = %v, want NOT_FOUND", err)
	}
	if _, ok := m.Get("nope"); ok {
		t.Fatal("Get(unknown) ok = true")
	}
	if list := m.List(); list == nil || len(list) != 0 {
		t.Fatalf("List = %#v, want empty non-nil", list)
	}
}

func TestSaveUsesDstNotEntryPath(t *testing.T) {
	// 落盘位置只由调用方给的 dst 决定（调用方必须先经 library.SafeDest）；
	// entry.Path 里的 ../ 不会影响写到哪里。
	data := pattern(4096)
	src := &memSource{name: "peer", data: data}
	m := transfer.NewManager(transfer.Options{Sources: []transfer.Source{src}})

	root := t.TempDir()
	dst := filepath.Join(root, "out", "safe.bin")
	entry := core.Entry{Path: "../../evil.bin", Sha: shaOf(data), Size: int64(len(data))}
	id, err := m.Save(context.Background(), "col/../../evil.bin", entry, dst)
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	job, err := m.Wait(context.Background(), id)
	if err != nil || job.State != transfer.StateDone {
		t.Fatalf("Wait: state=%q err=%v job.Err=%q", job.State, err, job.Err)
	}
	if got, err := os.ReadFile(dst); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("dst not written: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "evil.bin")); !os.IsNotExist(err) {
		t.Fatalf("entry.Path must not influence dst: evil.bin exists")
	}
}

func TestFindEntry(t *testing.T) {
	sha := shaOf([]byte("abc"))
	snap := core.ShareSnapshot{
		Version: "0123456789abcdef",
		Collections: []core.Collection{
			{Name: "colA", Entries: []core.Entry{
				{Path: "dir/f.bin", Sha: sha, Size: 3},
				{Path: "g.txt", Sha: sha, Size: 3},
			}},
			{Name: "colB", Entries: []core.Entry{}},
		},
	}
	e, err := transfer.FindEntry(snap, "colA/dir/f.bin")
	if err != nil {
		t.Fatalf("FindEntry: %v", err)
	}
	if e.Path != "dir/f.bin" || e.Sha != sha || e.Size != 3 {
		t.Fatalf("entry = %+v", e)
	}

	cases := []struct {
		path string
		code core.ErrCode
	}{
		{"colA/missing.bin", core.ErrNotFound},
		{"colA/dir", core.ErrNotFound},
		{"colB/anything", core.ErrNotFound},
		{"colC/dir/f.bin", core.ErrNotFound},
		{"colA", core.ErrNotFound},
		{"colA/", core.ErrNotFound},
		{"/dir/f.bin", core.ErrNotFound},
		{"", core.ErrBadRequest},
	}
	for _, tc := range cases {
		if _, err := transfer.FindEntry(snap, tc.path); core.CodeOf(err) != tc.code {
			t.Errorf("FindEntry(%q) err = %v, want %s", tc.path, err, tc.code)
		}
	}
}

// ---- LocalSource / PeerSource ----

type fakeLocalStore struct {
	sha core.Hash
	off int64
	n   int64
	rc  io.ReadCloser
	err error
}

func (s *fakeLocalStore) Open(sha core.Hash, off, n int64) (io.ReadCloser, error) {
	s.sha, s.off, s.n = sha, off, n
	return s.rc, s.err
}

func TestLocalSource(t *testing.T) {
	data := []byte("0123456789")
	st := &fakeLocalStore{rc: io.NopCloser(bytes.NewReader(data[4:]))}
	src := transfer.LocalSource{Store: st}
	if src.Name() != "local" {
		t.Fatalf("Name = %q", src.Name())
	}
	sha := shaOf(data)
	rc, err := src.Open(context.Background(), sha, 4)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer rc.Close()
	if st.sha != sha || st.off != 4 || st.n > 0 {
		t.Fatalf("store call = (%s, %d, %d), want (sha, 4, <=0)", st.sha, st.off, st.n)
	}
	got, _ := io.ReadAll(rc)
	if string(got) != "456789" {
		t.Fatalf("read = %q", got)
	}

	if _, err := (transfer.LocalSource{}).Open(context.Background(), sha, 0); err == nil {
		t.Fatal("nil store must error")
	}
	if _, err := (transfer.LocalSource{Store: &fakeLocalStore{err: core.E(core.ErrNotFound, "gone")}}).Open(context.Background(), sha, 0); core.CodeOf(err) != core.ErrNotFound {
		t.Fatalf("store error not propagated: %v", err)
	}
}

type fakeStreamer struct {
	sha core.Hash
	off int64
	n   int64
	rc  io.ReadCloser
	err error
}

func (f *fakeStreamer) BlobOpen(_ context.Context, sha core.Hash, off, n int64) (io.ReadCloser, error) {
	f.sha, f.off, f.n = sha, off, n
	return f.rc, f.err
}

func TestPeerSource(t *testing.T) {
	data := []byte("abcdefghij")
	st := &fakeStreamer{rc: io.NopCloser(bytes.NewReader(data[3:]))}
	src := transfer.PeerSource{Client: st}
	if src.Name() != "peer" {
		t.Fatalf("Name = %q", src.Name())
	}
	sha := shaOf(data)
	rc, err := src.Open(context.Background(), sha, 3)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer rc.Close()
	if st.sha != sha || st.off != 3 || st.n > 0 {
		t.Fatalf("BlobOpen call = (%s, %d, %d), want (sha, 3, <=0)", st.sha, st.off, st.n)
	}
	got, _ := io.ReadAll(rc)
	if string(got) != "defghij" {
		t.Fatalf("read = %q", got)
	}
	if _, err := (transfer.PeerSource{}).Open(context.Background(), sha, 0); err == nil {
		t.Fatal("nil client must error")
	}
}
