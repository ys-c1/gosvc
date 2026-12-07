package audit

import (
	"strings"
	"testing"
)

func TestTail4(t *testing.T) {
	got := Tail4("ORD202612080001")
	if !strings.HasSuffix(got, "0001") {
		t.Fatalf("应保留后四位 0001：%q", got)
	}
	if strings.Contains(got, "ORD20261208") {
		t.Fatalf("前缀不应残留：%q", got)
	}
	if strings.Count(got, "*") != 11 {
		t.Fatalf("15 位串应有 11 个星号：%q", got)
	}
	if got := Tail4("12"); got != "**" {
		t.Fatalf("不足四位应整体打星：%q", got)
	}
	if got := Tail4(""); got != "" {
		t.Fatalf("空串应为空：%q", got)
	}
	// 后四位集合字段都必须走尾四位口径。
	for _, f := range Tail4RetainFields() {
		spec, ok := Spec(f)
		if !ok || spec.CS != KeepTail4 {
			t.Fatalf("字段 %s 应登记为客服 KeepTail4", f)
		}
	}
}

func TestMaskVariants(t *testing.T) {
	if got := MaskPhone("13800138000"); got != "138****8000" {
		t.Fatalf("手机号掩码不对：%s", got)
	}
	if got := MaskName("张三"); got != "张*" {
		t.Fatalf("姓名掩码不对：%s", got)
	}
	if got := MaskName("欧阳修"); got != "欧**" {
		t.Fatalf("复姓/三字名掩码不对：%s", got)
	}
	if got := MaskEmail("zhangsan@example.com"); got != "z***@example.com" {
		t.Fatalf("邮箱掩码不对：%s", got)
	}
	id := "11010119900307777X"
	if got := MaskIDCardCS(id); !strings.HasSuffix(got, "777X") || strings.Contains(got, "19900307") {
		t.Fatalf("客服身份证应仅留后四位：%s", got)
	}
	if got := MaskIDCardAuditor(id); got != "110101********777X" {
		t.Fatalf("审计身份证应留地区码+后四位：%s", got)
	}
	if got := MaskBankCard("6222021234567890123"); !strings.HasSuffix(got, "0123") || strings.Contains(got, "622202") {
		t.Fatalf("银行卡应仅留后四位：%s", got)
	}
	if got := MaskAddress("北京市朝阳区建国路88号"); !strings.HasPrefix(got, "北京市") || strings.Contains(got, "建国路") {
		t.Fatalf("地址应保留前3字符：%s", got)
	}
}

func TestCatalogSets(t *testing.T) {
	keep := MustKeepFields()
	want := map[string]bool{
		"seq": true, "entity_type": true, "order_id": true, "tx_id": true,
		"ticket_id": true, "trace_id": true, "action": true, "status": true,
	}
	for _, f := range keep {
		if !SpecMustKeep(f) {
			t.Fatalf("MustKeepFields 返回了未标记字段 %s", f)
		}
	}
	for f := range want {
		if !contains(keep, f) {
			t.Fatalf("必须保留集合缺少 %s：%v", f, keep)
		}
	}
	// 敏感字段不得出现在必须保留集合。
	for _, f := range []string{"phone", "id_card", "bank_card", "name", "email", "token", "password", "secret"} {
		if contains(keep, f) {
			t.Fatalf("敏感字段 %s 不应进入必须保留集合", f)
		}
	}
	plain := PlaintextRetainFields()
	for _, f := range plain {
		s, _ := Spec(f)
		if s.CS != KeepPlain || s.Level >= LevelPersonal {
			t.Fatalf("原文保留集合中的 %s 应为 L0/L1 非个人字段且客服原文", f)
		}
	}
}

func SpecMustKeep(name string) bool {
	s, ok := Spec(name)
	return ok && s.MustKeep
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func sampleRow() AuditRow {
	return AuditRow{
		EventID: "EV0000000001", EntityType: "order", Seq: 1,
		OccurredAt: "2026-12-08 10:00:00", Actor: "cs-07", Action: "pay",
		Status: "success", Amount: "128.00", TicketID: "TK000001",
		TraceID: "TR0123456789abcdef", OrderID: "ORD202612080001", TxID: "TX000000000001",
		Extra: map[string]string{
			"name": "张三", "phone": "13800138000", "email": "zhangsan@example.com",
			"id_card": "11010119900307777X", "bank_card": "6222021234567890",
			"address": "北京市朝阳区建国路88号", "token": "tok-deadbeefdeadbeef",
			"unknown_field": "某个新字段原值",
		},
	}
}

func TestRoleViewsDifferAndMinimize(t *testing.T) {
	r := sampleRow()
	cs := r.RenderMap(RoleCS)
	au := r.RenderMap(RoleAuditor)

	// 角色差异：订单号/流水号客服只见后四位，审计见全文。
	if cs["order_id"] == r.OrderID || !strings.HasSuffix(cs["order_id"], "0001") {
		t.Fatalf("客服订单号应尾四位化：%q", cs["order_id"])
	}
	if au["order_id"] != r.OrderID {
		t.Fatalf("审计订单号应原文：%q", au["order_id"])
	}
	if cs["tx_id"] == r.TxID || !strings.HasSuffix(cs["tx_id"], "0001") {
		t.Fatalf("客服流水号应尾四位化：%q", cs["tx_id"])
	}
	if au["tx_id"] != r.TxID {
		t.Fatalf("审计流水号应原文：%q", au["tx_id"])
	}
	// 身份证粒度按角色不同。
	if cs["id_card"] == au["id_card"] {
		t.Fatalf("客服与审计身份证视图不应相同：cs=%q au=%q", cs["id_card"], au["id_card"])
	}
	if !strings.HasPrefix(au["id_card"], "110101") || !strings.HasSuffix(au["id_card"], "777X") {
		t.Fatalf("审计身份证应保留地区码+尾4：%q", au["id_card"])
	}
	if strings.Contains(cs["id_card"], "19900307") {
		t.Fatalf("客服身份证不应泄露出生日期段：%q", cs["id_card"])
	}
	// 任何角色都不得残留 PII/凭据原文。
	for role, view := range map[Role]map[string]string{RoleCS: cs, RoleAuditor: au} {
		blob := strings.Join(mapValues(view), "\n")
		for _, secret := range []string{"13800138000", "11010119900307777X", "6222021234567890", "zhangsan@example.com", "tok-deadbeefdeadbeef", "张三"} {
			if strings.Contains(blob, secret) {
				t.Fatalf("角色 %s 视图残留明文 %q：\n%s", role, secret, blob)
			}
		}
		if view["token"] != "***" {
			t.Fatalf("凭据对 %s 必须恒遮：%q", role, view["token"])
		}
		// L0 排查列两角色都原文。
		if view["seq"] != "1" || view["action"] != "pay" || view["ticket_id"] != "TK000001" {
			t.Fatalf("L0 排查列应原文保留：%v", view)
		}
	}
	// 未登记字段 fail-closed：走通用 Mask，不允许原值裸奔。
	if cs["unknown_field"] == "某个新字段原值" {
		t.Fatalf("未登记字段应兜底脱敏：%q", cs["unknown_field"])
	}
	if cs["unknown_field"] == "" {
		t.Fatal("兜底脱敏不应清空字段")
	}
}

func mapValues(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

func TestUniformRedactDestroysKeys(t *testing.T) {
	r := sampleRow()
	u := r.UniformView()
	for k, v := range u {
		if r.RawMap()[k] != "" && v != "***" {
			t.Fatalf("全量脱敏应全部 ***，字段 %s=%q", k, v)
		}
	}
}

func TestRedactEventAdapter(t *testing.T) {
	e := Event{
		Actor: "cs-07", Action: "pay", Target: "ORD202612080001",
		Extra: map[string]string{"phone": "13800138000", "note": "ok"},
	}
	cs := RedactEvent(e, RoleCS)
	if cs.Actor != "cs-07" || cs.Action != "pay" {
		t.Fatal("L0 字段应原样")
	}
	if cs.Target != Tail4("ORD202612080001") {
		t.Fatalf("Target 应按 order 类可逆标识尾四位：%q", cs.Target)
	}
	if cs.Extra["phone"] != "138****8000" {
		t.Fatalf("Extra phone 应分级掩码：%q", cs.Extra["phone"])
	}
	// 未登记的 note 走兜底 Mask（短串全星）。
	if cs.Extra["note"] == "ok" {
		t.Fatalf("未登记 note 应兜底脱敏：%q", cs.Extra["note"])
	}
	au := RedactEvent(e, RoleAuditor)
	if au.Target != "ORD202612080001" {
		t.Fatalf("审计 Target 应原文：%q", au.Target)
	}
	// 输入不被修改。
	if e.Extra["phone"] != "13800138000" || e.Target != "ORD202612080001" {
		t.Fatal("RedactEvent 不应修改输入事件")
	}
}
