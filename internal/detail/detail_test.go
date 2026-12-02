package detail

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCatalogShape(t *testing.T) {
	if len(Cat.Fields) != 40 {
		t.Fatalf("字段目录应为 40，实为 %d", len(Cat.Fields))
	}
	if got := Cat.CommonKeys(); len(got) != 3 {
		t.Fatalf("公共字段应为 3，实为 %v", got)
	}
	wantCommon := []string{"order_no", "status", "total_amount"}
	if strings.Join(Cat.CommonKeys(), ",") != strings.Join(wantCommon, ",") {
		t.Fatalf("公共字段集合不符：%v", Cat.CommonKeys())
	}
	// 四组字段数与声明一致，且都是目录字段的子集。
	idx := Cat.FieldIndex()
	for _, g := range Cat.Groups {
		if len(g.Fields) != g.FieldCount {
			t.Fatalf("组 %s 声明 field_count=%d 但实际 %d", g.ID, g.FieldCount, len(g.Fields))
		}
		for _, k := range g.Fields {
			if _, ok := idx[k]; !ok {
				t.Fatalf("组 %s 引用了不存在的字段 %q", g.ID, k)
			}
		}
	}
	// 各端用量集合的交集必须恰好等于公共三字段（题设口径）。
	inter := Cat.IntersectionOfClients()
	if strings.Join(inter, ",") != strings.Join(wantCommon, ",") {
		t.Fatalf("各端用量交集应为 %v，实为 %v", wantCommon, inter)
	}
}

func TestDefaultIsFull40(t *testing.T) {
	keys, err := SelectKeys("", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 40 {
		t.Fatalf("默认（旧行为）应返回 40 字段，实为 %d", len(keys))
	}
	body, err := Render(42, keys)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("输出不是合法 JSON: %v\n%s", err, body)
	}
	if len(m) != 40 {
		t.Fatalf("渲染结果应有 40 个键，实为 %d", len(m))
	}
}

func TestCommonFieldsAlwaysKept(t *testing.T) {
	// 调用方只请求 order_no，公共集中的 status/total_amount 也必须被强制保留。
	keys, err := SelectKeys("order_no", "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, k := range keys {
		got[k] = true
	}
	for _, c := range Cat.CommonFields {
		if !got[c] {
			t.Fatalf("公共字段 %s 被裁剪掉了；keys=%v", c, keys)
		}
	}
	body, err := Render(7, keys)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	if len(m) != 3 {
		t.Fatalf("只请求 1 个字段并集公共集后应恰好 3 键，实为 %d: %s", len(m), body)
	}
}

func TestViewSelection(t *testing.T) {
	for _, tc := range []struct {
		view string
		want int
	}{
		{"core", 3},
		{"mobile", 12},
		{"pc", 24},
		{"full", 40},
		{"mini", 8},
		{"bi", 18},
	} {
		keys, err := SelectKeys("", tc.view)
		if err != nil {
			t.Fatalf("view=%s: %v", tc.view, err)
		}
		if len(keys) != tc.want {
			t.Fatalf("view=%s 应选 %d 字段，实为 %d", tc.view, tc.want, len(keys))
		}
	}
	if _, err := SelectKeys("", "no-such-view"); err == nil {
		t.Fatal("未知 view 应报错")
	}
	if _, err := SelectKeys("order_no,bogus_field", ""); err == nil {
		t.Fatal("未知 fields 应报错")
	}
}

func TestProjectionShrinksBody(t *testing.T) {
	full, err := RenderFull(1)
	if err != nil {
		t.Fatal(err)
	}
	coreKeys, _ := SelectKeys("", "core")
	core, err := Render(1, coreKeys)
	if err != nil {
		t.Fatal(err)
	}
	if len(core) >= len(full) {
		t.Fatalf("公共集响应应小于全量：core=%d full=%d", len(core), len(full))
	}
	// 确定性：同一 id 两次渲染逐字节一致。
	core2, _ := Render(1, coreKeys)
	if string(core) != string(core2) {
		t.Fatal("相同输入的渲染结果不确定")
	}
	t.Logf("id=1 全量 %d B，公共集 %d B，节省 %.1f%%",
		len(full), len(core), 100*(1-float64(len(core))/float64(len(full))))
}

func TestHandlerThroughCtx(t *testing.T) {
	c := newCtxFor("123", "view=core")
	Handler()(c)
	if c.Resp.Code != 200 {
		t.Fatalf("应 200，实为 %d body=%s", c.Resp.Code, c.Resp.Body)
	}
	var m map[string]any
	if err := json.Unmarshal(c.Resp.Body, &m); err != nil {
		t.Fatal(err)
	}
	if len(m) != 3 {
		t.Fatalf("handler core 应返回 3 键，实为 %d", len(m))
	}

	bad := newCtxFor("123", "fields=id,nope")
	Handler()(bad)
	if bad.Resp.Code != 400 {
		t.Fatalf("非法字段应 400，实为 %d", bad.Resp.Code)
	}

	badID := newCtxFor("abc", "")
	Handler()(badID)
	if badID.Resp.Code != 400 {
		t.Fatalf("非法 id 应 400，实为 %d", badID.Resp.Code)
	}
}
