package audit

import (
	"context"
	"testing"
	"time"
)

func seedStore(t *testing.T) *Store {
	t.Helper()
	s := NewStore()
	base := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	rows := []Record{
		{Time: base.Add(-48 * time.Hour), Kind: KindOperation, Actor: "u1", Action: "view", Target: "p1"},
		{Time: base.Add(-24 * time.Hour), Kind: KindFinancial, Actor: "u2", Action: "pay", Target: "o9", Extra: map[string]string{"amount": "100"}},
		{Time: base.Add(-1 * time.Hour), Kind: KindSecurity, Actor: "u1", Action: "login", Target: "svc"},
		{Time: base, Kind: KindSecurity, Actor: "admin", Action: "perm.change", Target: "role-2"},
		{Time: base.Add(2 * time.Hour), Kind: KindOperation, Actor: "u3", Action: "edit", Target: "doc-1"},
	}
	for _, r := range rows {
		s.Append(r)
	}
	return s
}

func TestStoreTimeRangeAndFilters(t *testing.T) {
	s := seedStore(t)
	ctx := context.Background()

	// 时间范围：1月8日0点 ~ 1月10日12点（含端点），应命中前 4 条（base 恰在端点）。
	page, err := NewQueryService(s).Query(ctx, Query{
		From: time.Date(2026, 1, 8, 0, 0, 0, 0, time.UTC),
		To:   time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 4 {
		t.Fatalf("时间范围应命中 4 条，got %d", len(page.Items))
	}
	// 倒序：第一条应是 base 的 perm.change。
	if page.Items[0].Action != "perm.change" {
		t.Fatalf("应按时间倒序，首条=%s", page.Items[0].Action)
	}

	// 类型过滤。
	page, err = NewQueryService(s).Query(ctx, Query{Kinds: []Kind{KindSecurity}})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 {
		t.Fatalf("security 应 2 条，got %d", len(page.Items))
	}

	// 操作人 + 动作。
	page, err = NewQueryService(s).Query(ctx, Query{Actor: "u1", Action: "login"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Target != "svc" {
		t.Fatalf("u1/login 应命中 1 条 svc，got %+v", page.Items)
	}

	// 闭区间边界：base+2h 单独在 To=base+2h 时应命中。
	page, err = NewQueryService(s).Query(ctx, Query{
		From: baseTime(), To: baseTime().Add(2 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 { // base 的 perm.change 与 base+2h 的 edit
		t.Fatalf("闭区间边界应命中 2 条，got %d", len(page.Items))
	}
}

func baseTime() time.Time { return time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC) }

func TestQueryCursorPagination(t *testing.T) {
	s := seedStore(t)
	qs := NewQueryService(s)
	ctx := context.Background()

	var got []string
	cursor := ""
	pages := 0
	for {
		page, err := qs.Query(ctx, Query{Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) > 2 {
			t.Fatalf("Limit=2 但返回 %d", len(page.Items))
		}
		for _, r := range page.Items {
			got = append(got, r.ID)
		}
		pages++
		cursor = page.NextCursor
		if cursor == "" {
			break
		}
		if pages > 10 {
			t.Fatal("分页未收敛")
		}
	}
	if pages != 3 { // 5 条 / 每页 2 -> 3 页
		t.Fatalf("应分 3 页，got %d", pages)
	}
	if len(got) != 5 {
		t.Fatalf("游标翻页应取全 5 条，got %d", len(got))
	}
	uniq := map[string]struct{}{}
	for _, id := range got {
		if _, ok := uniq[id]; ok {
			t.Fatalf("分页出现重复记录 %s", id)
		}
		uniq[id] = struct{}{}
	}
}

func TestEventSinkAndMaskKind(t *testing.T) {
	s := NewStore()
	sink := s.EventSink(KindFinancial)
	if err := sink(Event{Actor: "u", Action: "pay"}); err != nil {
		t.Fatal(err)
	}
	// Event 自带 Kind 时以事件为准。
	if err := sink(Event{Kind: KindSecurity, Actor: "u", Action: "login"}); err != nil {
		t.Fatal(err)
	}
	page, err := NewQueryService(s).Query(context.Background(), Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 {
		t.Fatalf("应落 2 条，got %d", len(page.Items))
	}
	if page.Items[1].Kind != KindFinancial || page.Items[0].Kind != KindSecurity {
		t.Fatalf("分级落库不对：%s / %s", page.Items[1].Kind, page.Items[0].Kind)
	}
}
