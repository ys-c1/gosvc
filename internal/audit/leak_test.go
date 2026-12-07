package audit

import (
	"strings"
	"testing"
)

func TestLeakAuditTieredZeroRisk(t *testing.T) {
	_, w := Compare(DefaultSimConfig())
	la := RunLeakAudit(w)

	if la.CS.RiskCount != 0 {
		t.Fatalf("客服分级视图不应有泄露风险，got %d 条；首条：%+v",
			la.CS.RiskCount, firstFinding(la.CS.Findings))
	}
	if la.Auditor.RiskCount != 0 {
		t.Fatalf("审计分级视图不应有策略外泄露，got %d 条；首条：%+v",
			la.Auditor.RiskCount, firstFinding(la.Auditor.Findings))
	}
	if la.CS.PatternHits != 0 || la.Auditor.PatternHits != 0 {
		t.Fatalf("分级视图正则敏感命中应为 0：cs=%d au=%d", la.CS.PatternHits, la.Auditor.PatternHits)
	}
	// 受控尾号单元数 = 行数 × 各角色尾号字段数。
	if want := len(w.Rows) * 4; la.CS.ControlledTailCells != want {
		t.Fatalf("客服受控尾号单元应为 %d（4 字段/行），got=%d", want, la.CS.ControlledTailCells)
	}
	if want := len(w.Rows) * 2; la.Auditor.ControlledTailCells != want {
		t.Fatalf("审计受控尾号单元应为 %d（身份证+银行卡），got=%d", want, la.Auditor.ControlledTailCells)
	}
	// 审计授权原文单元比客服多 order_id/tx_id 两列。
	if la.Auditor.AuthorizedPlainCells != la.CS.AuthorizedPlainCells+2*len(w.Rows) {
		t.Fatalf("审计授权原文应比客服多 2R：cs=%d au=%d",
			la.CS.AuthorizedPlainCells, la.Auditor.AuthorizedPlainCells)
	}
}

func TestLeakCounterfactualCounts(t *testing.T) {
	_, w := Compare(DefaultSimConfig())
	la := RunLeakAudit(w)
	r := len(w.Rows)

	// 客服把订单/流水号改回全文：每行 2 条可逆标识明文风险。
	if la.KeepFullIDsCS.RiskCount != 2*r {
		t.Fatalf("保留全文 ID 反事实应有 %d 条风险，got=%d", 2*r, la.KeepFullIDsCS.RiskCount)
	}
	if la.KeepFullIDsCS.RiskByField["order_id"] != r || la.KeepFullIDsCS.RiskByField["tx_id"] != r {
		t.Fatalf("风险应按 order_id/tx_id 各 %d 计：%v", r, la.KeepFullIDsCS.RiskByField)
	}
	// 完全不脱敏：客服策略下受保护的 9 个字段/行全部暴露。
	if want := 9 * r; la.RawPlain.RiskCount != want {
		t.Fatalf("完全不脱敏应有 %d 条单元格风险，got=%d", want, la.RawPlain.RiskCount)
	}
	for _, f := range []string{"order_id", "tx_id", "name", "phone", "email", "id_card", "bank_card", "address", "token"} {
		if la.RawPlain.RiskByField[f] != r {
			t.Fatalf("字段 %s 应有 %d 条风险，map=%v", f, r, la.RawPlain.RiskByField)
		}
	}
	// 去重面：订单 120 个不同值，流水每行唯一。
	if n := DistinctRawValues(w, "order_id"); n != 120 {
		t.Fatalf("订单去重值应为 120，got=%d", n)
	}
	if n := DistinctRawValues(w, "tx_id"); n != r {
		t.Fatalf("流水去重值应为 %d，got=%d", r, n)
	}
	// 全量脱敏零风险但也零授权原文。
	if la.Uniform.RiskCount != 0 || la.Uniform.AuthorizedPlainCells != 0 {
		t.Fatalf("全量扫描应零风险零授权：risk=%d auth=%d",
			la.Uniform.RiskCount, la.Uniform.AuthorizedPlainCells)
	}
}

func TestDetectPatternsBoundaries(t *testing.T) {
	hits := DetectPatterns("contact 13800138000 ok")
	if len(hits) != 1 || hits[0].Kind != "phone" {
		t.Fatalf("应检出手机号：%+v", hits)
	}
	if hits := DetectPatterns("ORD202612080001"); len(hits) != 0 {
		t.Fatalf("订单号数字段不应误报敏感模式：%+v", hits)
	}
	if hits := DetectPatterns("11010119900307777X"); len(hits) == 0 {
		t.Fatal("应检出身份证格式")
	}
	if hits := DetectPatterns("6222021234567890"); len(hits) != 1 || hits[0].Kind != "bank_card" {
		t.Fatalf("应检出银行卡：%+v", hits)
	}
	if hits := DetectPatterns("a@b.com"); len(hits) != 1 || hits[0].Kind != "email" {
		t.Fatalf("应检出邮箱：%+v", hits)
	}
	if hits := DetectPatterns("tok-0123456789abcdef01234567"); len(hits) != 1 || hits[0].Kind != "token" {
		t.Fatalf("应检出令牌：%+v", hits)
	}
}

func TestScanPlantedLeak(t *testing.T) {
	// 手工构造一行：分级视图安全；原始扫描必须能抓住植入的明文手机。
	w := &World{Rows: []AuditRow{{
		EventID: "EV-PLANT",
		Extra:   map[string]string{"phone": "13912345678"},
	}}}
	cs := ScanTiered(w, RoleCS)
	if cs.RiskCount != 0 {
		t.Fatalf("分级掩码后不应有风险：%+v", cs.Findings)
	}
	raw := ScanRawPlain(w)
	if raw.RiskCount != 1 || raw.RiskByField["phone"] != 1 {
		t.Fatalf("明文手机应被原始扫描抓住：risk=%d map=%v findings=%+v",
			raw.RiskCount, raw.RiskByField, raw.Findings)
	}
	if !strings.Contains(raw.Findings[0].Detail, "原始值") {
		t.Fatalf("应为夹具明文命中：%+v", raw.Findings[0])
	}
}

func firstFinding(fs []LeakFinding) *LeakFinding {
	if len(fs) == 0 {
		return nil
	}
	return &fs[0]
}
