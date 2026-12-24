package core

import "strconv"

const (
	// SharePageCaps 是 share.get 游标分页能力位（hello.caps）。
	SharePageCaps = "share.page.v1"
	// SharePageDefault 是分页调用缺省的每页 entry 条数。
	SharePageDefault = 512
	// SharePageMax 是每页 entry 条数上限。
	SharePageMax = 2000
)

// PaginateShareSnapshot 从完整快照里切出一页。游标是"已经返回过的 entry 条数"：
// 把快照的合集按现有顺序、合集内 entry 按现有顺序拉平成一个序列，offset = 游标。
// after 为空表示第一页；limit<=0 用 SharePageDefault，超过 SharePageMax 截到上限。
//
// 返回本页快照（Version 与整份一致；只含本页有 entry 的合集；跨页的合集在相邻两页各出现一次，
// 由客户端按合集名合并）与下一页游标（空 = 已到末尾）。
func PaginateShareSnapshot(snap ShareSnapshot, after string, limit int) (ShareSnapshot, string, error) {
	if limit <= 0 {
		limit = SharePageDefault
	}
	if limit > SharePageMax {
		limit = SharePageMax
	}
	total := 0
	for _, c := range snap.Collections {
		total += len(c.Entries)
	}
	offset := 0
	if after != "" {
		n, err := strconv.Atoi(after)
		if err != nil || n < 0 || n > total {
			return ShareSnapshot{}, "", E(ErrBadRequest, "bad share.get cursor %q", after)
		}
		offset = n
	}
	page := ShareSnapshot{Version: snap.Version, Collections: []Collection{}}
	idx, taken := 0, 0
	for _, c := range snap.Collections {
		if taken >= limit {
			break
		}
		var entries []Entry
		for _, e := range c.Entries {
			if idx >= offset && taken < limit {
				entries = append(entries, e)
				taken++
			}
			idx++
		}
		if len(entries) > 0 {
			page.Collections = append(page.Collections, Collection{Name: c.Name, Entries: entries})
		}
	}
	next := ""
	if offset+taken < total {
		next = strconv.Itoa(offset + taken)
	}
	return page, next, nil
}
