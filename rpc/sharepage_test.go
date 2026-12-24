package rpc_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/Hana-ame/peerdrive/core"
	"github.com/Hana-ame/peerdrive/net"
	"github.com/Hana-ame/peerdrive/rpc"
)

type sharePageResp struct {
	OK bool `json:"ok"`
	core.ShareGetResult
}

// shareGetRaw 在已 hello 的会话上直接发一次 share.get（绕过 Client 的自动分页）。
func shareGetRaw(t *testing.T, cs net.Session, after string, limit int) sharePageResp {
	t.Helper()
	st, err := cs.OpenStream(context.Background())
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}
	defer st.Close()
	req := core.Request{V: core.ProtocolVersion, M: "share.get", ID: 9, P: mustParam(t, core.ShareGetParams{After: after, Limit: limit})}
	if err := core.WriteMsg(st, req); err != nil {
		t.Fatalf("WriteMsg: %v", err)
	}
	var resp sharePageResp
	if err := core.ReadMsg(st, &resp); err != nil {
		t.Fatalf("ReadMsg: %v", err)
	}
	return resp
}

// TestShareGetPaginationServer：带 after/limit 时按 entry 游标分页；零值参数保持整份回包（v1 兼容）。
func TestShareGetPaginationServer(t *testing.T) {
	fx := newFixture()
	cs, _, stop := startPair(t, fx, "p2pd/1;proto=classic")
	defer func() { _ = stop() }()

	ctx := context.Background()
	cl, err := rpc.Dial(ctx, cs, rpc.ClientOptions{Token: "tokAll"})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer cl.Close()
	if !cl.HasCap(core.SharePageCaps) {
		t.Fatalf("caps = %v, want %s", cl.Node().Caps, core.SharePageCaps)
	}

	// 整份（零值参数）：4 条、无 next。
	full := shareGetRaw(t, cs, "", 0)
	if !full.OK || full.Next != "" || len(full.Snapshot.Collections) != 2 || len(full.Snapshot.Collections[0].Entries) != 3 || len(full.Snapshot.Collections[1].Entries) != 1 {
		t.Fatalf("full share.get = %+v", full)
	}
	if full.Snapshot.Version != fx.snapAll.Version {
		t.Fatalf("version = %q, want %q", full.Snapshot.Version, fx.snapAll.Version)
	}

	// 页大小 2：第一页 colA 前两条，next=2。
	p1 := shareGetRaw(t, cs, "", 2)
	if !p1.OK || p1.Next != "2" || p1.Snapshot.Version != fx.snapAll.Version || len(p1.Snapshot.Collections) != 1 ||
		p1.Snapshot.Collections[0].Name != "colA" || len(p1.Snapshot.Collections[0].Entries) != 2 || p1.Snapshot.Collections[0].Entries[0].Path != "dir/data.bin" {
		t.Fatalf("page1 = %+v", p1)
	}
	// 第二页：colA 剩 1 条 + colB 1 条，next 为空。
	p2 := shareGetRaw(t, cs, p1.Next, 2)
	if !p2.OK || p2.Next != "" || len(p2.Snapshot.Collections) != 2 ||
		len(p2.Snapshot.Collections[0].Entries) != 1 || p2.Snapshot.Collections[0].Entries[0].Path != "empty.bin" ||
		len(p2.Snapshot.Collections[1].Entries) != 1 || p2.Snapshot.Collections[1].Entries[0].Path != "b.bin" {
		t.Fatalf("page2 = %+v", p2)
	}

	// 非法游标 → BAD_REQUEST（不是服务端 500/内部错）。
	st, env := rawDo(t, cs, core.Request{V: core.ProtocolVersion, M: "share.get", ID: 10, P: mustParam(t, core.ShareGetParams{After: "999", Limit: 2})})
	_ = st.Close()
	if env.OK || env.Code != core.ErrBadRequest {
		t.Fatalf("bad cursor resp = %+v, want BAD_REQUEST", env)
	}
}

// TestShareGetClientAutoPagination：条目数超过单页（SharePageDefault）时，Client.ShareGet 自动翻页并无损合并。
func TestShareGetClientAutoPagination(t *testing.T) {
	fx := newFixture()
	var aEntries, bEntries []core.Entry
	for i := 0; i < 300; i++ {
		aEntries = append(aEntries, core.Entry{
			Path: fmt.Sprintf("a/%04d", i),
			Sha:  shaOf([]byte(fmt.Sprintf("a-%d", i))),
			Size: int64(i),
		})
		bEntries = append(bEntries, core.Entry{
			Path: fmt.Sprintf("b/%04d", i),
			Sha:  shaOf([]byte(fmt.Sprintf("b-%d", i))),
			Size: int64(i),
		})
	}
	fx.lib.snapshots["big"] = core.ShareSnapshot{
		Version:     "dddddddddddddddd",
		Collections: []core.Collection{{Name: "a", Entries: aEntries}, {Name: "b", Entries: bEntries}},
	}
	fx.gate.tokens["tokBig"] = fakeToken{scope: "big"}

	cs, _, stop := startPair(t, fx, "p2pd/1;proto=classic")
	defer func() { _ = stop() }()
	ctx := context.Background()
	cl, err := rpc.Dial(ctx, cs, rpc.ClientOptions{Token: "tokBig"})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer cl.Close()

	snap, err := cl.ShareGet(ctx)
	if err != nil {
		t.Fatalf("ShareGet: %v", err)
	}
	if snap.Version != "dddddddddddddddd" || len(snap.Collections) != 2 {
		t.Fatalf("merged snapshot = version %q, %d collections", snap.Version, len(snap.Collections))
	}
	if len(snap.Collections[0].Entries) != 300 || snap.Collections[0].Name != "a" || snap.Collections[0].Entries[299].Path != "a/0299" {
		t.Fatalf("merged a = %d entries", len(snap.Collections[0].Entries))
	}
	if len(snap.Collections[1].Entries) != 300 || snap.Collections[1].Name != "b" || snap.Collections[1].Entries[0].Path != "b/0000" || snap.Collections[1].Entries[299].Path != "b/0299" {
		t.Fatalf("merged b = %d entries", len(snap.Collections[1].Entries))
	}
}
