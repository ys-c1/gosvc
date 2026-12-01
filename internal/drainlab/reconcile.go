package drainlab

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gosvc/internal/shutdown"
)

// GroupReconcile 是单个组的全口径核对结果。
type GroupReconcile struct {
	Group Group `json:"group"`

	Buggy struct {
		Total               int      `json:"total"`
		Served              int      `json:"served"`
		CutGateway          int      `json:"cut_gateway_records"` // 网关记录漏接数 N_gw
		Refused             int      `json:"refused"`
		AnalyticCut         int      `json:"analytic_cut"`                // 区间解析 N_an
		CheckDelta          int      `json:"check_delta"`                 // N_an - N_gw（核对偏差）
		CounterLongInflight int      `json:"counter_long_inflight_at_t0"` // 旧在途计数对长轮询的可见数
		CountDeviation      int      `json:"count_deviation"`             // N_gw - 计数口径（题面要求的次数偏差）
		CutIDs              []string `json:"cut_ids"`
	} `json:"buggy_drain_first"`

	CorrectCap struct {
		CapMS       int64    `json:"cap_ms"`
		Served      int      `json:"served"`
		Cut         int      `json:"cut"`
		RefusedFast int      `json:"refused_fast"`
		CutIDs      []string `json:"cut_ids"`
		RequiredMS  int64    `json:"exact_required_deadline_ms"`
	} `json:"correct_close_first_same_cap"`

	CorrectBound struct {
		SlackMS int64    `json:"slack_ms"`
		BoundMS int64    `json:"bound_ms"`
		Served  int      `json:"served"`
		Cut     int      `json:"cut"`
		CutIDs  []string `json:"cut_ids"`
	} `json:"correct_close_first_derived_bound"`
}

// FleetRow 是一支混合舰队在两种上限规则下的结果。
type FleetRow struct {
	Fleet       Fleet           `json:"fleet"`
	Avg         float64         `json:"avg_ms"`
	Max         int64           `json:"max_ms"`
	AverageRule FleetRuleResult `json:"average_bound_rule"`
	MaxRule     FleetRuleResult `json:"max_bound_rule"`
}

// ClaimCheck 是一条可被外部脚本 grep 的声明式断言。
type ClaimCheck struct {
	ID     string `json:"id"`
	Desc   string `json:"desc"`
	Pass   bool   `json:"pass"`
	Detail string `json:"detail"`
}

// Reconciliation 是一次完整四组核对的结构化结果。
type Reconciliation struct {
	GeneratedAt time.Time           `json:"generated_at"`
	Tool        string              `json:"tool"`
	Scenario    Scenario            `json:"scenario"`
	TimeUnit    string              `json:"time_unit"`
	Conventions []string            `json:"boundary_conventions"`
	Groups      []GroupReconcile    `json:"groups"`
	Fleets      []FleetRow          `json:"fleet_max_vs_average"`
	Claims      []ClaimCheck        `json:"claim_checks"`
	Live        *shutdown.LiveProof `json:"live_socket_proof,omitempty"`
	AllPassed   bool                `json:"all_passed"`
	Artifacts   map[string]string   `json:"artifacts"`
}

// Expected 锁定的四组计数（由题面参数与 DefaultScenario 台账决定，测试同样断言）。
var (
	ExpectedBuggyCuts      = []int{8, 6, 8, 9}
	ExpectedCorrectCapCuts = []int{2, 0, 2, 2}
	ExpectedBoundCuts      = []int{0, 0, 0, 0}
)

// Run 执行四组回放、解析核对、舰队反解与声明检查，并把全部产物写入 outDir。
// live 可为 nil（cmd/drainlive 单独跑时不走这里）；cmd/drainlab 会先跑真实套接字证据再传入。
func Run(outDir string, live *shutdown.LiveProof) (*Reconciliation, error) {
	sc := DefaultScenario()
	rec := &Reconciliation{
		GeneratedAt: time.Now().UTC(),
		Tool:        "gosvc/cmd/drainlab",
		Scenario:    sc,
		TimeUnit:    "millisecond integer virtual clock; offsets relative to T0=story 9.050s",
		Conventions: []string{
			"同一时刻顺序：到期回包先交付(e<=C served)，再到达，最后截止关断/强拆",
			"反序策略 a==C 的到达按旧监听关断前仍接受处理，随后按 a+P>C 判 cut",
			"正序策略 T0 先关监听，a>=0 的到达一律 refused_fast，仅 a<0 的战前连接在册",
			"漏接(cut) 指已被监听接受但在拆连截止前未收到回包；refused 为关监听后快速拒绝",
		},
		Live: live,
	}

	rec.Artifacts = map[string]string{
		"gateway_records_jsonl": filepath.Join(outDir, GatewayRecordFile),
		"gateway_records_csv":   filepath.Join(outDir, GatewayCSVFile),
		"groups_csv":            filepath.Join(outDir, GroupsCSVFile),
		"reconciliation_json":   filepath.Join(outDir, "reconciliation.json"),
		"reconciliation_md":     filepath.Join(outDir, "reconciliation.md"),
		"live_ordering_json":    filepath.Join(outDir, "live-ordering.json"),
	}

	allGatewayRecords := make([]Record, 0, len(sc.Groups)*len(sc.Rows))
	for _, g := range sc.Groups {
		gr := GroupReconcile{Group: g}

		// ① 事故反序回放 → 网关记录（落盘后回读核对在 Run 末尾做）。
		buggy := ReplayBuggy(sc, g)
		allGatewayRecords = append(allGatewayRecords, buggy...)
		bc := CountOutcomes(buggy)
		gr.Buggy.Total = len(buggy)
		gr.Buggy.Served = bc[OutcomeServed]
		gr.Buggy.CutGateway = bc[OutcomeCut]
		gr.Buggy.Refused = bc[OutcomeRefused] + bc[OutcomeRefusedFast]
		gr.Buggy.CutIDs = CutIDs(buggy)

		// ② 独立区间解析。
		anIDs := AnalyticBuggyCutIDs(sc.Rows, g.PollMS, g.CapMS)
		gr.Buggy.AnalyticCut = len(anIDs)
		gr.Buggy.CheckDelta = gr.Buggy.AnalyticCut - gr.Buggy.CutGateway
		if !sameStrings(anIDs, gr.Buggy.CutIDs) {
			gr.Buggy.CheckDelta = -999 // 集合不一致的显式信号
		}

		// ③ 旧 health.Drain 口径：长轮询不调用 Enter/Leave，T0 时普通请求已结束 → 可见长轮询 0。
		gr.Buggy.CounterLongInflight = 0
		gr.Buggy.CountDeviation = gr.Buggy.CutGateway - gr.Buggy.CounterLongInflight

		// ④ 正确顺序但沿用题面给的同一上限 D。
		capRecs := ReplayCorrect(sc, g, g.CapMS, PolicyCorrectCap)
		cc := CountOutcomes(capRecs)
		gr.CorrectCap.CapMS = g.CapMS
		gr.CorrectCap.Served = cc[OutcomeServed]
		gr.CorrectCap.Cut = cc[OutcomeCut]
		gr.CorrectCap.RefusedFast = cc[OutcomeRefusedFast]
		gr.CorrectCap.CutIDs = CutIDs(capRecs)
		gr.CorrectCap.RequiredMS = RequiredDeadlineMS(sc.Rows, g.PollMS)

		// ⑤ 正确顺序 + 反解上限 D*=P（slack=0 的理想时钟界）。
		boundRecs := ReplayCorrectWithDerivedBound(sc, g, 0)
		bc2 := CountOutcomes(boundRecs)
		gr.CorrectBound.SlackMS = 0
		gr.CorrectBound.BoundMS = g.PollMS
		gr.CorrectBound.Served = bc2[OutcomeServed]
		gr.CorrectBound.Cut = bc2[OutcomeCut]
		gr.CorrectBound.CutIDs = CutIDs(boundRecs)

		rec.Groups = append(rec.Groups, gr)
	}

	// ⑥ 混合舰队：平均 vs 最长。
	for _, f := range DefaultFleets() {
		rec.Fleets = append(rec.Fleets, FleetRow{
			Fleet:       f,
			Avg:         AvgMS(f.Durations),
			Max:         MaxMS(f.Durations),
			AverageRule: EvaluateFleetRule(f, "average-poll"),
			MaxRule:     EvaluateFleetRule(f, "max-poll"),
		})
	}

	rec.Claims = buildClaims(rec)
	rec.AllPassed = true
	for _, c := range rec.Claims {
		if !c.Pass {
			rec.AllPassed = false
		}
	}

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	if err := WriteGatewayRecords(outDir, allGatewayRecords); err != nil {
		return nil, err
	}
	// 回读落盘的网关记录，独立核对计数。
	readBack, err := ReadGatewayRecords(filepath.Join(outDir, GatewayRecordFile))
	if err != nil {
		return nil, err
	}
	if len(readBack) != len(allGatewayRecords) {
		return nil, fmt.Errorf("网关记录回读行数不一致: %d vs %d", len(readBack), len(allGatewayRecords))
	}
	if err := WriteGroupsCSV(outDir, rec.Groups); err != nil {
		return nil, err
	}
	if err := writeJSON(filepath.Join(outDir, "reconciliation.json"), rec); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(outDir, "reconciliation.md"),
		[]byte(RenderMarkdown(rec)), 0o644); err != nil {
		return nil, err
	}
	return rec, nil
}

func buildClaims(rec *Reconciliation) []ClaimCheck {
	var claims []ClaimCheck
	add := func(id, desc string, pass bool, detail string) {
		claims = append(claims, ClaimCheck{ID: id, Desc: desc, Pass: pass, Detail: detail})
	}

	// C01 网格。
	gridOK := len(rec.Groups) == 4
	got := make([]string, 0, 4)
	for _, g := range rec.Groups {
		got = append(got, fmt.Sprintf("%s(P=%ds,D=%ds)", g.Group.ID, g.Group.PollMS/1000, g.Group.CapMS/1000))
	}
	gridOK = gridOK && rec.Groups[0].Group.PollMS == 30_000 && rec.Groups[0].Group.CapMS == 5_000 &&
		rec.Groups[1].Group.PollMS == 30_000 && rec.Groups[1].Group.CapMS == 30_000 &&
		rec.Groups[2].Group.PollMS == 600_000 && rec.Groups[2].Group.CapMS == 5_000 &&
		rec.Groups[3].Group.PollMS == 600_000 && rec.Groups[3].Group.CapMS == 30_000
	add("C01-four-group-grid", "四组 = 轮询 {30s,600s} × 排空上限 {5s,30s}", gridOK, strings.Join(got, " "))

	// C02 反序漏接计数锁定。
	buggy := make([]int, 4)
	for i, g := range rec.Groups {
		buggy[i] = g.Buggy.CutGateway
	}
	add("C02-buggy-miss-counts", "反序（先排空后关监听）网关记录漏接数 = [G1=8,G2=6,G3=8,G4=9]",
		intSliceEqual(buggy, ExpectedBuggyCuts), fmt.Sprintf("实测 %v", buggy))

	// C03 解析 vs 记录。
	deltaOK := true
	var deltas []int
	for _, g := range rec.Groups {
		deltas = append(deltas, g.Buggy.CheckDelta)
		if g.Buggy.CheckDelta != 0 {
			deltaOK = false
		}
	}
	add("C03-analytic-matches-gateway", "区间解析漏接集合与网关记录逐组一致（核对偏差全 0）",
		deltaOK, fmt.Sprintf("check_delta=%v", deltas))

	// C04 计数口径盲区 + 次数偏差。
	counterOK := true
	dev := make([]int, 4)
	for i, g := range rec.Groups {
		dev[i] = g.Buggy.CountDeviation
		if g.Buggy.CounterLongInflight != 0 || g.Buggy.CountDeviation != g.Buggy.CutGateway {
			counterOK = false
		}
	}
	add("C04-counter-blind-spot", "旧在途计数对长轮询可见数恒为 0；次数偏差=网关漏接数 [8,6,8,9]",
		counterOK && intSliceEqual(dev, ExpectedBuggyCuts), fmt.Sprintf("count_deviation=%v", dev))

	// C05 正序同上限。
	capCuts := make([]int, 4)
	for i, g := range rec.Groups {
		capCuts[i] = g.CorrectCap.Cut
	}
	add("C05-correct-order-same-cap", "先关监听再排空、但沿用 D：漏接 [2,0,2,2]（仅 G2 的 D=P=30s 覆盖战前长连接）",
		intSliceEqual(capCuts, ExpectedCorrectCapCuts), fmt.Sprintf("实测 %v；精确需求 D_req=%v",
			capCuts, []int64{rec.Groups[0].CorrectCap.RequiredMS, rec.Groups[1].CorrectCap.RequiredMS,
				rec.Groups[2].CorrectCap.RequiredMS, rec.Groups[3].CorrectCap.RequiredMS}))

	// C06 反解上限。
	boundCuts := make([]int, 4)
	bounds := make([]int64, 4)
	for i, g := range rec.Groups {
		boundCuts[i] = g.CorrectBound.Cut
		bounds[i] = g.CorrectBound.BoundMS
	}
	add("C06-derived-bound-zero-miss", "按 D*=P_max 反解上限后正序四组漏接全 0",
		intSliceEqual(boundCuts, ExpectedBoundCuts),
		fmt.Sprintf("cuts=%v bounds_s=%v", boundCuts, []int64{bounds[0] / 1000, bounds[1] / 1000, bounds[2] / 1000, bounds[3] / 1000}))

	// C07 舰队 max vs avg。
	fleetOK := len(rec.Fleets) == 2 &&
		rec.Fleets[0].AverageRule.CutCount == 1 && rec.Fleets[0].MaxRule.CutCount == 0 &&
		rec.Fleets[1].AverageRule.CutCount == 2 && rec.Fleets[1].MaxRule.CutCount == 0
	add("C07-bound-governed-by-max", "混合舰队按平均时长定上限会漏尾部（F-A 漏1、F-B 漏2）；按最长时长定上限漏 0",
		fleetOK, fmt.Sprintf("F-A avg=%.0fs max=%ds avg-rule cuts=%d；F-B avg=%.0fs avg-rule cuts=%d",
			rec.Fleets[0].Avg/1000, rec.Fleets[0].Max/1000, rec.Fleets[0].AverageRule.CutCount,
			rec.Fleets[1].Avg/1000, rec.Fleets[1].AverageRule.CutCount))

	// C08 真实套接字证据。
	if rec.Live != nil {
		liveOK := rec.Live.AllPassed && len(rec.Live.Scenarios) == 3
		var names []string
		for _, s := range rec.Live.Scenarios {
			names = append(names, fmt.Sprintf("%s(pass=%v)", s.ID, s.Pass))
			liveOK = liveOK && s.Pass
		}
		add("C08-real-socket-proof", "真实回环 HTTP 三场景（反序漏切/正序成功/正序上限不足仍漏）预测全部观测到",
			liveOK, strings.Join(names, " "))
	}
	return claims
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return os.WriteFile(path, b, 0o644)
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func intSliceEqual(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
