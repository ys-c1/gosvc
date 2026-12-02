package amountv

import (
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// dataDir 返回 analysis/data 的绝对路径：go test 的工作目录是包目录 internal/amountv。
func dataDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join("..", "..", "analysis", "data")
	if _, err := os.Stat(filepath.Join(dir, "fields.json")); err != nil {
		t.Fatalf("找不到数据目录 %s: %v", dir, err)
	}
	abs, _ := filepath.Abs(dir)
	return abs
}

func TestUnitConversionHundredX(t *testing.T) {
	if YuanPerFen != 100 {
		t.Fatalf("元分换算比应为 100，实际 %d", YuanPerFen)
	}
	// 129.99 元 = 12999 分。
	if got := YuanToFen(129.99); got != 12999 {
		t.Fatalf("YuanToFen(129.99)=%d， want 12999", got)
	}
	if got := FenToYuan(12999); got != 129.99 {
		t.Fatalf("FenToYuan(12999)=%v， want 129.99", got)
	}

	// 方向一：老调用方（元合同）按同名 amount 读到 v2 的分字面量 10000。
	over := Replay(Observation{Caller: "g1", CallerContract: Yuan, APIVersion: "v2", ServedUnit: Fen, Field: "amount", Raw: 10000})
	if !over.Cross || !over.Wrong {
		t.Fatalf("元合同读分字段应判定为跨版本错误: %+v", over)
	}
	if over.TrueYuan != 100 || over.BookedYuan != 10000 || over.Factor != 100 {
		t.Fatalf("高估方向数字错误: true=%.2f booked=%.2f factor=%v", over.TrueYuan, over.BookedYuan, over.Factor)
	}

	// 方向二：新调用方（分合同）按同名 amount 读到 v1 的元字面量 100。
	under := Replay(Observation{Caller: "g2", CallerContract: Fen, APIVersion: "v1", ServedUnit: Yuan, Field: "amount", Raw: 100})
	if !under.Cross || !under.Wrong {
		t.Fatalf("分合同读元字段应判定为跨版本错误: %+v", under)
	}
	if under.TrueYuan != 100 || under.BookedYuan != 1 || math.Abs(under.Factor-0.01) > 1e-12 {
		t.Fatalf("低估方向数字错误: true=%.2f booked=%.2f factor=%v", under.TrueYuan, under.BookedYuan, under.Factor)
	}

	// 同版本：元合同读 v1 元字面量、分合同读 v2 分字面量，都不错。
	for _, o := range []Observation{
		{CallerContract: Yuan, APIVersion: "v1", ServedUnit: Yuan, Raw: 129.99},
		{CallerContract: Fen, APIVersion: "v2", ServedUnit: Fen, Raw: 12999},
	} {
		ev := Replay(o)
		if ev.Cross || ev.Wrong || ev.Factor != 1 {
			t.Fatalf("同版本调用不应出错: %+v", ev)
		}
	}
}

func TestZeroAmountIsOnlyCoincidentalNoDamage(t *testing.T) {
	ev := Replay(Observation{CallerContract: Yuan, APIVersion: "v2", ServedUnit: Fen, Raw: 0})
	if !ev.Cross {
		t.Fatal("零金额跨版本仍是合同错位")
	}
	if ev.Wrong {
		t.Fatal("0 乘 100 仍为 0，钱面无差异，不应计为金额算错事件")
	}
	if ev.Direction != "zero_amount_no_money_impact" {
		t.Fatalf("零金额方向标签错误: %s", ev.Direction)
	}
}

// TestTheoremErrorCountEqualsCrossCount 用独立构造的混合流证明命题一：
// 正金额下错误事件集合 == 跨版本调用集合，E = C_cross；同版本零错误。
func TestTheoremErrorCountEqualsCrossCount(t *testing.T) {
	var obs []Observation
	// 10 条同版本 v1（元合同读元）。
	for i := 0; i < 10; i++ {
		obs = append(obs, Observation{Caller: "old", CallerContract: Yuan, APIVersion: "v1", ServedUnit: Yuan, Field: "amount", Raw: float64(100 + i)})
	}
	// 5 条跨版本：元合同读 v2 分字面量（高估百倍）。
	for i := 0; i < 5; i++ {
		obs = append(obs, Observation{Caller: "old", CallerContract: Yuan, APIVersion: "v2", ServedUnit: Fen, Field: "amount", Raw: float64(10000 + i*100)})
	}
	// 5 条同版本 v2（分合同读分）。
	for i := 0; i < 5; i++ {
		obs = append(obs, Observation{Caller: "new", CallerContract: Fen, APIVersion: "v2", ServedUnit: Fen, Field: "amount", Raw: float64(10000 + i*100)})
	}
	// 3 条跨版本：分合同读 v1 元字面量（低估到百分之一）。
	for i := 0; i < 3; i++ {
		obs = append(obs, Observation{Caller: "new", CallerContract: Fen, APIVersion: "v1", ServedUnit: Yuan, Field: "amount", Raw: float64(50 + i*10)})
	}

	r := VerifyTheorem(obs)
	if r.TotalObservations != 23 || r.CrossCalls != 8 || r.WrongEvents != 8 || r.SameVersionErrors != 0 {
		t.Fatalf("定理计数错误: %+v", r)
	}
	if !r.Equal {
		t.Fatal("正金额混合流上 E 必须等于 C_cross")
	}
}

func TestChangedFieldSetIsExactlyTwo(t *testing.T) {
	f, err := LoadFields(filepath.Join(dataDir(t), "fields.json"))
	if err != nil {
		t.Fatal(err)
	}
	chs := f.ChangedFields()
	if len(chs) != 2 {
		t.Fatalf("语义变更字段数应为 2（题面参数），实际 %d: %+v", len(chs), chs)
	}
	names := f.DualWriteSet()
	want := []string{"amount", "refund_amount"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("双写集合 = %v， want %v", names, want)
	}
	for _, fd := range chs {
		if !fd.DualWrite || fd.NewName != fd.Name+"_fen" {
			t.Fatalf("字段 %s 的双写/新名配置错误: %+v", fd.Name, fd)
		}
	}
}

func TestRenameDisambiguatesAndHardRenameBreaksOldCaller(t *testing.T) {
	f, err := LoadFields(filepath.Join(dataDir(t), "fields.json"))
	if err != nil {
		t.Fatal(err)
	}
	amount := f.Fields[0]
	if amount.Name != "amount" {
		t.Fatalf("fields.json 第一个字段应为 amount，实际 %s", amount.Name)
	}

	// 事故报文：旧名装分。
	buggy := BuggyV2Payload("amount", 12999)
	raw, ok := ExtractByName(buggy, "amount")
	if !ok || raw != 12999 {
		t.Fatalf("事故报文按旧名应取到 12999: raw=%v ok=%v", raw, ok)
	}
	// 老调用方按元解释 → 12999 元 = 1,299,900 分，真值 12,999 分。
	ev := Replay(Observation{CallerContract: Yuan, APIVersion: "v2", ServedUnit: Fen, Field: "amount", Raw: raw})
	if ev.BookedYuan != 12999 || ev.TrueYuan != 129.99 || !ev.Wrong {
		t.Fatalf("事故重放错误: %+v", ev)
	}

	// 直接改名：只有 amount_fen，老调用方按 amount 取 → 缺字段（破坏）。
	hard := HardRenamedPayload("amount_fen", 12999)
	if _, ok := ExtractByName(hard, "amount"); ok {
		t.Fatal("硬改名后旧名必须消失，老调用方应取不到 amount")
	}
	newRaw, ok := ExtractByName(hard, "amount_fen")
	if !ok || newRaw != 12999 {
		t.Fatalf("新调用方按新名应取到 12999 分: %v %v", newRaw, ok)
	}

	// 双写过渡：两个名字同包，各自语义正确且由同一真值派生。
	dw := DualWritePayload(amount, 12999)
	oldVal, oldOK := ExtractByName(dw, "amount")
	newVal, newOK := ExtractByName(dw, "amount_fen")
	if !oldOK || !newOK {
		t.Fatal("双写报文两个键都应存在")
	}
	if YuanToFen(oldVal) != 12999 || int64(newVal) != 12999 {
		t.Fatalf("双写不变量破坏: old=%v new=%v", oldVal, newVal)
	}
	oldEv := Replay(Observation{CallerContract: Yuan, APIVersion: "v2-dual", ServedUnit: Yuan, Field: "amount", Raw: oldVal})
	if oldEv.Wrong || oldEv.Factor != 1 {
		t.Fatalf("老调用方读双写旧名（元）必须正确: %+v", oldEv)
	}
	newEv := Replay(Observation{CallerContract: Fen, APIVersion: "v2-dual", ServedUnit: Fen, Field: "amount_fen", Raw: newVal})
	if newEv.Wrong || newEv.Factor != 1 {
		t.Fatalf("新调用方读双写新名（分）必须正确: %+v", newEv)
	}
}

// TestScenarioGeneratedLogMatchesCheckedIn 保证提交的 call-log.jsonl 确实由
// scenario.json 确定性生成，杜绝手改日志与规格不一致。
func TestScenarioGeneratedLogMatchesCheckedIn(t *testing.T) {
	dir := dataDir(t)
	spec, err := LoadScenario(filepath.Join(dir, "scenario.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := GenerateObservations(spec)
	got, err := LoadObservations(filepath.Join(dir, "call-log.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("日志行数 %d != 生成行数 %d（重新运行 go run ./analysis/cmd/gencalldata）", len(got), len(want))
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Fatalf("第 %d 行与生成结果不一致:\n got=%+v\nwant=%+v", i+1, got[i], want[i])
		}
	}
}

// TestReconciliationNumbers 把题面参数与三份数据端到端钉死：
// 621 行日志、72 次跨版本、四组 × 两字段的对账格、三条不一致行及其占比偏差。
func TestReconciliationNumbers(t *testing.T) {
	dir := dataDir(t)
	obs, err := LoadObservations(filepath.Join(dir, "call-log.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := LoadLedger(filepath.Join(dir, "reconciliation.json"))
	if err != nil {
		t.Fatal(err)
	}
	th := VerifyTheorem(obs)
	if !th.Equal || th.TotalObservations != 621 || th.CrossCalls != 72 || th.WrongEvents != 72 {
		t.Fatalf("命题一整体验证失败: %+v", th)
	}
	if len(ledger.Tickets) != 68 {
		t.Fatalf("台账票数应为 68，实际 %d", len(ledger.Tickets))
	}

	cells, discs := Compare(obs, ledger)
	idx := map[string]CellResult{}
	for _, c := range cells {
		idx[c.Caller+"|"+c.Field] = c
	}

	checks := []struct {
		key        string
		rows       int
		same       int
		audit      int
		distinct   int
		recon      int
		devPct     float64
		matched    bool
		dedupMatch bool
		moneyDev   float64
	}{
		{"caller-order-legacy|amount", 50, 47, 3, 2, 2, 50.0, false, true, 9900},
		{"caller-order-legacy|refund_amount", 13, 12, 1, 1, 1, 0.0, true, true, 9900},
		{"caller-pay-new|amount", 130, 120, 10, 10, 10, 0.0, true, true, -99},
		{"caller-pay-new|refund_amount", 34, 30, 4, 4, 4, 0.0, true, true, -99},
		{"caller-ops-gateway|amount", 96, 80, 16, 16, 16, 0.0, true, true, 9900},
		{"caller-ops-gateway|refund_amount", 26, 20, 6, 5, 5, 20.0, false, true, 9900},
		{"caller-dw-sync|amount", 224, 200, 24, 22, 22, 9.1, false, true, -99},
		{"caller-dw-sync|refund_amount", 48, 40, 8, 8, 8, 0.0, true, true, -99},
	}
	for _, ch := range checks {
		c, ok := idx[ch.key]
		if !ok {
			t.Fatalf("缺少对账格 %s", ch.key)
		}
		if c.LogRows != ch.rows || c.SameCalls != ch.same || c.AuditErrors != ch.audit || c.ReconErrors != ch.recon {
			t.Errorf("%s 计数不符: rows=%d same=%d E=%d R=%d， want rows=%d same=%d E=%d R=%d",
				ch.key, c.LogRows, c.SameCalls, c.AuditErrors, c.ReconErrors, ch.rows, ch.same, ch.audit, ch.recon)
		}
		if c.AuditDistinctRefs != ch.distinct {
			t.Errorf("%s 去重单数=%d want %d", ch.key, c.AuditDistinctRefs, ch.distinct)
		}
		if c.Matched != ch.matched {
			t.Errorf("%s matched=%v want %v", ch.key, c.Matched, ch.matched)
		}
		if c.DedupMatched != ch.dedupMatch {
			t.Errorf("%s dedupMatched=%v want %v", ch.key, c.DedupMatched, ch.dedupMatch)
		}
		if math.Abs(c.CountDeviationPct-ch.devPct) > 0.05 {
			t.Errorf("%s 条数占比偏差=%.1f want %.1f", ch.key, c.CountDeviationPct, ch.devPct)
		}
		if math.Abs(c.MoneyDeviationPct-ch.moneyDev) > 0.1 {
			t.Errorf("%s 钱面偏差=%.1f want %.1f", ch.key, c.MoneyDeviationPct, ch.moneyDev)
		}
	}

	if len(discs) != 3 {
		t.Fatalf("不一致行应为 3 条，实际 %d: %+v", len(discs), discs)
	}
	wantDisc := []struct {
		caller, field string
		dev           float64
	}{
		{"caller-order-legacy", "amount", 50.0},
		{"caller-ops-gateway", "refund_amount", 20.0},
		{"caller-dw-sync", "amount", 9.1},
	}
	for i, w := range wantDisc {
		if discs[i].Caller != w.caller || discs[i].Field != w.field {
			t.Errorf("差异行 %d 身份不符: %s/%s want %s/%s", i+1, discs[i].Caller, discs[i].Field, w.caller, w.field)
		}
		if math.Abs(discs[i].CountDeviationPct-w.dev) > 0.05 {
			t.Errorf("差异行 %d 偏差=%.1f want %.1f", i+1, discs[i].CountDeviationPct, w.dev)
		}
	}
}

// TestReportCoversPromptRequirements 保证主报告把题面每一项硬性要求落到字面。
func TestReportCoversPromptRequirements(t *testing.T) {
	path := filepath.Join("..", "..", "analysis", "REPORT.md")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("缺少主报告 analysis/REPORT.md: %v", err)
	}
	text := string(data)
	for _, want := range []string{
		"同名不同义",
		"跨版本调用",
		"双写",
		"amount_fen",
		"refund_amount_fen",
		"caller-order-legacy",
		"caller-pay-new",
		"caller-ops-gateway",
		"caller-dw-sync",
		"+50.0%",
		"+20.0%",
		"+9.1%",
		"占比偏差",
		"两个",
	} {
		if !contains(text, want) {
			t.Errorf("REPORT.md 缺少必需内容: %q", want)
		}
	}
}

func contains(s, sub string) bool {
	if len(sub) == 0 {
		return true
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
