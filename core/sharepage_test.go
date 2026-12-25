package core

import "testing"

func TestPaginateShareSnapshot(t *testing.T) {
	snap := ShareSnapshot{Version: "v1", Collections: []Collection{
		{Name: "a", Entries: []Entry{{Path: "a/1"}, {Path: "a/2"}}},
		{Name: "b", Entries: []Entry{{Path: "b/1"}, {Path: "b/2"}, {Path: "b/3"}}},
	}}

	// 页大小 2：第一页 = a/1,a/2；游标 2。
	p1, next, err := PaginateShareSnapshot(snap, "", 2)
	if err != nil {
		t.Fatalf("page1: %v", err)
	}
	if p1.Version != "v1" || next != "2" || len(p1.Collections) != 1 || p1.Collections[0].Name != "a" || len(p1.Collections[0].Entries) != 2 {
		t.Fatalf("page1 = %+v next=%q", p1, next)
	}
	// 第二页：跨合集，b 的前两条。
	p2, next, err := PaginateShareSnapshot(snap, next, 2)
	if err != nil {
		t.Fatalf("page2: %v", err)
	}
	if next != "4" || len(p2.Collections) != 1 || p2.Collections[0].Name != "b" || len(p2.Collections[0].Entries) != 2 || p2.Collections[0].Entries[0].Path != "b/1" {
		t.Fatalf("page2 = %+v next=%q", p2, next)
	}
	// 第三页：只剩 b/3，next 为空。
	p3, next, err := PaginateShareSnapshot(snap, next, 2)
	if err != nil {
		t.Fatalf("page3: %v", err)
	}
	if next != "" || len(p3.Collections) != 1 || len(p3.Collections[0].Entries) != 1 || p3.Collections[0].Entries[0].Path != "b/3" {
		t.Fatalf("page3 = %+v next=%q", p3, next)
	}
	// limit<=0 用默认页大小；超过上限截到 SharePageMax。
	if _, next, err := PaginateShareSnapshot(snap, "", 0); err != nil || next != "" {
		t.Fatalf("default limit: next=%q err=%v", next, err)
	}
	// 恰好落在末尾：空页 + next 为空。
	pEnd, next, err := PaginateShareSnapshot(snap, "5", 2)
	if err != nil || next != "" || len(pEnd.Collections) != 0 {
		t.Fatalf("end page = %+v next=%q err=%v", pEnd, next, err)
	}
	// 非法游标。
	for _, after := range []string{"-1", "6", "abc"} {
		if _, _, err := PaginateShareSnapshot(snap, after, 2); CodeOf(err) != ErrBadRequest {
			t.Fatalf("cursor %q err = %v, want BAD_REQUEST", after, err)
		}
	}
	// 页大小上限。
	big := ShareSnapshot{Version: "v2"}
	var entries []Entry
	for i := 0; i < SharePageMax+10; i++ {
		entries = append(entries, Entry{Path: "x"})
	}
	big.Collections = []Collection{{Name: "x", Entries: entries}}
	pMax, next, err := PaginateShareSnapshot(big, "", SharePageMax+100)
	if err != nil || len(pMax.Collections[0].Entries) != SharePageMax || next == "" {
		t.Fatalf("max page: len=%d next=%q err=%v", len(pMax.Collections[0].Entries), next, err)
	}
}
