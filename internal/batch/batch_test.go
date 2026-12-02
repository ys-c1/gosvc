package batch

import (
	"encoding/json"
	"testing"
)

// TestMappingCardinalityEqualsCategories 是本任务的核心不变量：
// 结果分类数必须等于映射集合数，且分类与映射一一对应、返回码不重复。
func TestMappingCardinalityEqualsCategories(t *testing.T) {
	cats := Categories()
	ms := MappingSet()
	if len(cats) != 4 {
		t.Fatalf("结果分类数应为 4，实为 %d", len(cats))
	}
	if len(ms) != len(cats) {
		t.Fatalf("映射数 %d != 结果分类数 %d（映射数必须等于结果分类数）", len(ms), len(cats))
	}
	seenCat := map[Category]bool{}
	seenCode := map[int]bool{}
	for _, m := range ms {
		if seenCat[m.Category] {
			t.Fatalf("分类 %s 出现多条映射", m.Category)
		}
		seenCat[m.Category] = true
		if m.Category == CatRejected {
			// Rejected 是码族分类，规范码 400 仍须唯一。
			if m.Code != CodeRejected {
				t.Fatalf("Rejected 规范码应为 %d，实为 %d", CodeRejected, m.Code)
			}
			continue
		}
		if seenCode[m.Code] {
			t.Fatalf("返回码 %d 被多个分类共用，语义被压平", m.Code)
		}
		seenCode[m.Code] = true
		if m.Schema == "" || m.CallerAction == "" {
			t.Fatalf("映射 %s 缺少结构或调用方动作", m.Category)
		}
	}
	for _, c := range cats {
		if !seenCat[c] {
			t.Fatalf("分类 %s 没有对应映射", c)
		}
		if _, ok := MappingFor(c); !ok {
			t.Fatalf("MappingFor(%s) 未命中", c)
		}
	}
	// 三个逐项处理类的码必须互不相同，且都不是「只有一个 200」的压平形态。
	if CodeFor(CatAllOK) != 200 || CodeFor(CatPartial) != 207 || CodeFor(CatAllFailed) != 422 {
		t.Fatalf("处理类码映射异常: %d/%d/%d", CodeFor(CatAllOK), CodeFor(CatPartial), CodeFor(CatAllFailed))
	}
}

// TestFiveExampleProfiles 用报告中的五批示例（每批 100 条）核对分类与码值。
func TestFiveExampleProfiles(t *testing.T) {
	cases := []struct {
		batchID   string
		ok        int
		wantCat   Category
		wantCode  int
		wantOutcome string
	}{
		{"B-EX01", 100, CatAllOK, CodeAllOK, "succeeded"},
		{"B-EX02", 50, CatPartial, CodePartial, "partial"},
		{"B-EX03", 87, CatPartial, CodePartial, "partial"},
		{"B-EX04", 12, CatPartial, CodePartial, "partial"},
		{"B-EX05", 0, CatAllFailed, CodeAllFailed, "failed"},
	}
	for _, tc := range cases {
		cat, err := Classify(100, tc.ok)
		if err != nil {
			t.Fatalf("%s Classify 报错: %v", tc.batchID, err)
		}
		if cat != tc.wantCat {
			t.Fatalf("%s 分类应为 %s，实为 %s", tc.batchID, tc.wantCat, cat)
		}
		if got := CodeFor(cat); got != tc.wantCode {
			t.Fatalf("%s 码值应为 %d，实为 %d", tc.batchID, tc.wantCode, got)
		}
		items := make([]ItemResult, 100)
		for i := range items {
			if i < tc.ok {
				items[i] = ItemResult{Index: i + 1, RecordKey: "R", Status: "ok"}
			} else {
				items[i] = ItemResult{Index: i + 1, RecordKey: "R", Status: "failed", Code: "E_FIELD"}
			}
		}
		r, gotCat := NewResult(tc.batchID, items)
		if gotCat != tc.wantCat || r.Outcome != tc.wantOutcome {
			t.Fatalf("%s outcome=%s cat=%s，期望 %s/%s", tc.batchID, r.Outcome, gotCat, tc.wantOutcome, tc.wantCat)
		}
		code, body, err := EncodeResult(r)
		if err != nil {
			t.Fatal(err)
		}
		if code != tc.wantCode {
			t.Fatalf("%s EncodeResult 码=%d 期望 %d", tc.batchID, code, tc.wantCode)
		}
		var got map[string]any
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("%s JSON 非法: %v", tc.batchID, err)
		}
		if got["outcome"] != tc.wantOutcome || int(got["succeeded"].(float64)) != tc.ok {
			t.Fatalf("%s JSON 字段不符: %s", tc.batchID, string(body))
		}
	}
}

// TestPartialResultCarriesRetryableFailures 验证 207 结构必须带逐项失败明细与可重试标记，
// 否则调用方仍然无法决定重试什么。
func TestPartialResultCarriesRetryableFailures(t *testing.T) {
	items := []ItemResult{
		{Index: 1, RecordKey: "B-EX02-R001", Status: "ok"},
		{Index: 2, RecordKey: "B-EX02-R002", Status: "failed", Code: "E_DEP_TIMEOUT", Message: "下游超时", Retryable: true},
		{Index: 3, RecordKey: "B-EX02-R003", Status: "failed", Code: "E_FIELD", Message: "字段非法", Retryable: false},
	}
	r, cat := NewResult("B-EX02", items)
	if cat != CatPartial || CodeFor(cat) != 207 {
		t.Fatalf("应判为 partial/207，实为 %s/%d", cat, CodeFor(cat))
	}
	if r.Failed != 2 || len(r.Failures) != 2 {
		t.Fatalf("失败计数/明细不符: %+v", r)
	}
	var retryable int
	for _, f := range r.Failures {
		if f.Retryable {
			retryable++
		}
	}
	if retryable != 1 {
		t.Fatalf("应有 1 条可重试失败项，实为 %d", retryable)
	}
}

// TestErrorEnvelopeShape 验证 M4 结构与码族。
func TestErrorEnvelopeShape(t *testing.T) {
	code, body, err := EncodeError(429, "rate limit exceeded", "req-9", true)
	if err != nil || code != 429 {
		t.Fatalf("EncodeError 异常 code=%d err=%v", code, err)
	}
	var e ErrorEnvelope
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatal(err)
	}
	if e.Schema != SchemaErrorEnvelope || e.Error.Code != "RATE_LIMITED" || !e.Error.Retryable {
		t.Fatalf("错误信封内容不符: %s", body)
	}
	if _, err := Classify(0, 0); err == nil {
		t.Fatal("空批次应报错")
	}
	if _, err := Classify(MaxBatchSize+1, 0); err == nil {
		t.Fatal("超上限批次应报错")
	}
}

// TestCallerDecisionMatrixDistinct 验证四个分类对应四种互不相同的调用方决策，
// 这是「部分成功必须单独表达」的契约侧保障。
func TestCallerDecisionMatrixDistinct(t *testing.T) {
	actions := map[Category]string{}
	for _, c := range Categories() {
		m, ok := MappingFor(c)
		if !ok {
			t.Fatalf("缺映射 %s", c)
		}
		actions[c] = m.CallerAction
	}
	if actions[CatAllOK] == actions[CatPartial] || actions[CatPartial] == actions[CatAllFailed] {
		t.Fatal("不同结果分类的调用方动作被压平")
	}
}
