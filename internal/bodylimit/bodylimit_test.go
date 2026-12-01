package bodylimit

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestSampleBodyExactLengthAndValid(t *testing.T) {
	for _, kb := range []int64{64, 256} {
		target := kb * KiB
		body := SampleBody(7, target)
		if int64(len(body)) != target {
			t.Fatalf("目标 %d 字节，实际 %d", target, len(body))
		}
		var env Envelope
		if err := json.Unmarshal(body, &env); err != nil {
			t.Fatalf("%dKiB 示例报文整体应合法: %v", kb, err)
		}
		if env.ReqID != "BL-0007" || !env.OK {
			t.Fatalf("信封字段异常: %+v", env)
		}
	}
}

func TestFourGridSliceParseLocked(t *testing.T) {
	cells := EvaluateGrid()
	if len(cells) != 4 {
		t.Fatalf("应有四组，实际 %d", len(cells))
	}
	wantCut := map[string]bool{"G1": true, "G2": false, "G3": true, "G4": true}
	wantOK := map[string]bool{"G1": false, "G2": true, "G3": false, "G4": false}
	wantSeen := map[string]int64{
		"G1": 32 * KiB, "G2": 64 * KiB, "G3": 32 * KiB, "G4": 128 * KiB,
	}
	for _, c := range cells {
		e := c.Eval
		if e.Cut != wantCut[c.Group.ID] {
			t.Errorf("%s cut=%v 想要 %v", c.Group.ID, e.Cut, wantCut[c.Group.ID])
		}
		if e.ParseOK != wantOK[c.Group.ID] {
			t.Errorf("%s parse_ok=%v 想要 %v（err=%q）", c.Group.ID, e.ParseOK, wantOK[c.Group.ID], e.ParseErr)
		}
		if e.SeenLen != wantSeen[c.Group.ID] {
			t.Errorf("%s seen=%d 想要 %d", c.Group.ID, e.SeenLen, wantSeen[c.Group.ID])
		}
		if e.Cut && (e.ParseErr == "" || (!strings.Contains(e.ParseErr, "EOF") && !strings.Contains(e.ParseErr, "unexpected end"))) {
			t.Errorf("%s 截断后应得到 EOF/不完整类解析错误，实际 %q", c.Group.ID, e.ParseErr)
		}
		if c.Group.ID == "G4" && e.CutBytes != 128*KiB {
			t.Errorf("G4 应切掉 128KiB，实际 %d", e.CutBytes)
		}
		if c.Group.ID == "G1" && e.CutBytes != 32*KiB {
			t.Errorf("G1 应切掉 32KiB，实际 %d", e.CutBytes)
		}
	}
}

func TestSliceBoundaryConvention(t *testing.T) {
	body := SampleBody(1, 128*KiB)
	// L == M：恰好容纳，不切、解析成功。
	ok := ParseSliced(body, 128*KiB)
	if ok.Cut || !ok.ParseOK {
		t.Fatalf("L==M 应完整解析: cut=%v ok=%v err=%q", ok.Cut, ok.ParseOK, ok.ParseErr)
	}
	// L = M-1：切 1 字节，JSON 必坏。
	bad := ParseSliced(body, 128*KiB-1)
	if !bad.Cut || bad.ParseOK || bad.CutBytes != 1 {
		t.Fatalf("L=M-1 应截断且解析失败: %+v", bad)
	}
	// L=0：空切片解析失败。
	zero := ParseSliced(body, 0)
	if !zero.Cut || zero.ParseOK {
		t.Fatalf("L=0 应截断且失败: %+v", zero)
	}
	if got := SliceAtLimit(body, -1); got != nil {
		t.Fatalf("负上限应返回 nil，得到 %v", got)
	}
}

func TestPredictedTally(t *testing.T) {
	want := []int{10, 0, 10, 10}
	for i, g := range DefaultGroups() {
		if got := PredictedTrunc(g, 10); got != want[i] {
			t.Errorf("%s 预测截断=%d 想要 %d", g.ID, got, want[i])
		}
	}
}

func TestIntervalLowerBoundIsMaxLegal(t *testing.T) {
	mix := DefaultMix()
	if m := MaxLegalBytes(mix); m != 256*KiB {
		t.Fatalf("M_max=%d，想要 256KiB", m)
	}
	fi := DeriveInterval(mix, DefaultResourceBudget())
	if fi.LLow != 256*KiB || fi.Recommended != 256*KiB {
		t.Fatalf("下界/推荐应为 256KiB，实际 low=%d rec=%d", fi.LLow, fi.Recommended)
	}
	if !fi.Feasible || fi.LHigh < 256*KiB {
		t.Fatalf("默认预算下区间应可行且上界≥256KiB: %+v", fi)
	}
	pts := SweepLimits(mix, DefaultLimitGrid())
	byL := map[int64]SweepPoint{}
	for _, p := range pts {
		byL[p.LimitBytes] = p
	}
	if byL[32*KiB].TauAll != 0.25 {
		t.Errorf("τ_all@32K=%.3f 想要 0.25", byL[32*KiB].TauAll)
	}
	if byL[128*KiB].TauAll != 0.10 {
		t.Errorf("τ_all@128K=%.3f 想要 0.10", byL[128*KiB].TauAll)
	}
	if byL[256*KiB].TauLegal != 0 || byL[256*KiB].TauAll != 0.03 {
		t.Errorf("τ@256K: legal=%.4f all=%.3f 想要 0 / 0.03", byL[256*KiB].TauLegal, byL[256*KiB].TauAll)
	}
	// τ 预算反解：τ*=0 合法口径 → 256KiB；τ*=0.01 全流量 → 512KiB。
	if L, _, ok := InvertBudget(mix, DefaultLimitGrid(), 0, true); !ok || L != 256*KiB {
		t.Errorf("legal τ=0 反解 L=%d ok=%v，想要 256KiB", L, ok)
	}
	if L, _, ok := InvertBudget(mix, DefaultLimitGrid(), 0.01, false); !ok || L != 512*KiB {
		t.Errorf("all τ=0.01 反解 L=%d ok=%v，想要 512KiB", L, ok)
	}
}

func TestRandomCrossCheckConsistency(t *testing.T) {
	r := randomCrossCheck(randomSeed, randomCases)
	if !r.AllConsistent || r.Failures != 0 {
		t.Fatalf("随机交叉核对失败: %+v", r)
	}
}

func TestGatewayRunAndReconcileEndToEnd(t *testing.T) {
	dir := t.TempDir()
	paths := Paths(dir)
	gw, err := RunGateway(dir, 2)
	if err != nil {
		t.Fatalf("RunGateway: %v", err)
	}
	if gw.TotalRequests != 16 { // 2 口径 × 4 组 × 2 条
		t.Fatalf("总请求=%d 想要 16", gw.TotalRequests)
	}
	rc, err := Reconcile(paths, 2, nil)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	// 日志审计与客户端 join 必须零不一致。
	if rc.Audit.MismatchCount != 0 {
		t.Fatalf("日志审计不一致: %+v", rc.Audit.Mismatches)
	}
	if rc.ClientJoin.MismatchCount != 0 || rc.ClientJoin.Matched != 16 {
		t.Fatalf("客户端 join 异常: %+v", rc.ClientJoin)
	}
	wantTrunc := map[string]int{"G1": 2, "G2": 0, "G3": 2, "G4": 2}
	for _, t0 := range rc.Groups {
		if t0.GwTrunc != wantTrunc[t0.Group] {
			t.Errorf("%s 网关截断=%d 想要 %d", t0.Group, t0.GwTrunc, wantTrunc[t0.Group])
		}
		if t0.CheckDelta != 0 {
			t.Errorf("%s 核对偏差=%d 想要 0", t0.Group, t0.CheckDelta)
		}
		if t0.CrossSourceDelta != wantTrunc[t0.Group] {
			t.Errorf("%s 跨源偏差=%d 想要 %d", t0.Group, t0.CrossSourceDelta, wantTrunc[t0.Group])
		}
	}
	// C01..C08、C10 与占用无关，必须通过；C09 因未跑占用证据而失败。
	passByID := map[string]bool{}
	for _, c := range rc.Claims {
		passByID[c.ID] = c.Pass
	}
	for _, id := range []string{"C01", "C02", "C03", "C04", "C05", "C06", "C07", "C08", "C10"} {
		if !passByID[id] {
			t.Errorf("声明 %s 未通过", id)
		}
	}
	if passByID["C09"] {
		t.Errorf("未提供占用报告时 C09 不应通过")
	}
	// 产物落盘且可解析。
	for _, p := range []string{paths.GatewayJSONL, paths.ClientJSONL, paths.GatewayCSV,
		paths.GroupsCSV, paths.ReconcileJSON, paths.ReconcileMD, paths.IntervalJSON} {
		if fi, err := os.Stat(p); err != nil || fi.Size() == 0 {
			t.Errorf("产物缺失或为空: %s (%v)", p, err)
		}
	}
	var parsed Reconciliation
	b, _ := os.ReadFile(paths.ReconcileJSON)
	if err := json.Unmarshal(b, &parsed); err != nil {
		t.Fatalf("reconciliation.json 不可解析: %v", err)
	}
	if !strings.Contains(string(mustRead(t, paths.ReconcileMD)), "截断次数超过一次") {
		t.Errorf("reconciliation.md 缺少题面要求的明细章节")
	}
	// JSONL 行数 = 16。
	f, _ := os.Open(paths.GatewayJSONL)
	defer f.Close()
	lines := strings.Count(strings.TrimSpace(string(mustRead(t, paths.GatewayJSONL))), "\n") + 1
	if lines != 16 {
		t.Errorf("gateway JSONL 行数=%d 想要 16", lines)
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("读 %s: %v", p, err)
	}
	return b
}

func TestOccupancyPredictionLinear(t *testing.T) {
	served, ms := OccupancyPrediction(256*KiB, 128*KiB, 256*KiB)
	if served != 128*KiB {
		t.Fatalf("切点字节=%d", served)
	}
	if d := ms - 500; d > 1 || d < -1 {
		t.Fatalf("预测占用=%.1fms 想要 500ms", ms)
	}
	served2, ms2 := OccupancyPrediction(2*MiB, 1*MiB, 256*KiB)
	if served2 != 1*MiB || ms2 != 4000 {
		t.Fatalf("O8 预测 served=%d ms=%.1f", served2, ms2)
	}
}
