package bodylimit

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"strings"
)

// GroupTally 是一个网格组在两种口径下的计数汇总。
type GroupTally struct {
	Group             string   `json:"group"`
	MsgKiB            int      `json:"msg_kib"`
	LimitKiB          int      `json:"limit_kib"`
	MsgBytes          int64    `json:"msg_bytes"`
	LimitBytes        int64    `json:"limit_bytes"`
	SliceRequests     int      `json:"slice_requests"`
	GwTrunc           int      `json:"gw_trunc"`      // 网关日志 truncated=true（slice 口径）
	GwParseFail       int      `json:"gw_parse_fail"` // 切片解析失败条数（=截断必然导致）
	GwParseOK         int      `json:"gw_parse_ok"`
	GwStatus413       int      `json:"gw_status_413"`
	ModelPredTrunc    int      `json:"model_pred_trunc"` // 独立切片谓词 M>L × 请求数
	CheckDelta        int      `json:"check_delta"`      // 模型预测 − 网关日志
	CountDeviation    int      `json:"count_deviation"`  // 网关截断 − 解析报错计数（slice 管线内应为 0）
	ClientStatusMatch int      `json:"client_status_match"`
	ClientErrors      int      `json:"client_errors"`
	EdgeRequests      int      `json:"edge_requests"`
	EdgeReject        int      `json:"edge_reject"` // 边缘 413（不进解析器）
	EdgeParseOK       int      `json:"edge_parse_ok"`
	EdgeParseFail     int      `json:"edge_parse_fail"`
	EdgeAppParseSeen  int      `json:"edge_app_parse_seen"` // 边缘口径下真正调用解析器的条数
	CrossSourceDelta  int      `json:"cross_source_delta"`  // 边缘截断 − 应用解析报错可见数（对照口径）
	MultiTrunc        bool     `json:"multi_trunc"`         // 截断次数 > 1（题面点名要写明细的组）
	LogLines          string   `json:"log_lines"`           // 该组 slice 记录在 JSONL 中的行号区间
	TruncReqIDs       []string `json:"trunc_req_ids"`
}

// Claim 是一条可机检的声明。
type Claim struct {
	ID     string `json:"id"`
	Desc   string `json:"desc"`
	Pass   bool   `json:"pass"`
	Detail string `json:"detail"`
}

// AuditMismatch 记录逐条核对中发现的不一致。
type AuditMismatch struct {
	Line  int    `json:"line"`
	ReqID string `json:"req_id"`
	Issue string `json:"issue"`
}

// RecordAudit 是网关日志逐行审计结果。
type RecordAudit struct {
	TotalRecords        int             `json:"total_records"`
	SliceRecords        int             `json:"slice_records"`
	EdgeRecords         int             `json:"edge_records"`
	LinePredicateOK     int             `json:"line_predicate_ok"`
	ParseConsistencyOK  int             `json:"parse_consistency_ok"`
	StatusConsistencyOK int             `json:"status_consistency_ok"`
	Mismatches          []AuditMismatch `json:"mismatches"`
	MismatchCount       int             `json:"mismatch_count"`
}

// ClientJoin 是网关记录与客户端观测的 join 结果。
type ClientJoin struct {
	ClientRecords int             `json:"client_records"`
	Matched       int             `json:"matched"`
	Mismatches    []AuditMismatch `json:"mismatches"`
	MismatchCount int             `json:"mismatch_count"`
}

// RandomResult 是固定种子随机交叉核对结果。
type RandomResult struct {
	Seed          int64  `json:"seed"`
	Cases         int    `json:"cases"`
	Failures      int    `json:"failures"`
	AllConsistent bool   `json:"all_consistent"`
	Detail        string `json:"detail"`
}

// Reconciliation 是一次完整对账的结构化结果，落盘 reconciliation.json。
type Reconciliation struct {
	GeneratedUTC string           `json:"generated_utc"`
	PerGroup     int              `json:"requests_per_group"`
	Seed         int64            `json:"random_seed"`
	Cells        []CellEval       `json:"cells"`
	Groups       []GroupTally     `json:"groups"`
	Audit        RecordAudit      `json:"record_audit"`
	ClientJoin   ClientJoin       `json:"client_join"`
	Random       RandomResult     `json:"random_cross_check"`
	Sweep        []SweepPoint     `json:"interval_sweep"`
	Inversion    []InversionRow   `json:"budget_inversion"`
	Interval     FeasibleInterval `json:"feasible_interval"`
	Budget       ResourceBudget   `json:"resource_budget"`
	Occupancy    *OccupancyReport `json:"occupancy,omitempty"`
	Claims       []Claim          `json:"claims"`
	AllPass      bool             `json:"all_pass"`
	Paths        ArtifactPaths    `json:"paths"`
}

// InversionRow 是「截断率预算 → 反解上限」的一行。
type InversionRow struct {
	Scope      string  `json:"scope"` // all / legal
	TauMax     float64 `json:"tau_max"`
	LimitKiB   float64 `json:"limit_kib"`
	LimitBytes int64   `json:"limit_bytes"`
	TauActual  float64 `json:"tau_actual"`
	Found      bool    `json:"found"`
}

const randomSeed int64 = 20261202
const randomCases = 500

// Reconcile 回读落盘的网关/客户端日志，独立复算并生成全部对账产物。
func Reconcile(paths ArtifactPaths, perGroup int, occ *OccupancyReport) (*Reconciliation, error) {
	recs, err := ReadRecords(paths.GatewayJSONL)
	if err != nil {
		return nil, fmt.Errorf("read gateway log: %w", err)
	}
	clients, err := ReadClientRecords(paths.ClientJSONL)
	if err != nil {
		return nil, fmt.Errorf("read client log: %w", err)
	}
	lineOf := scanLineNumbers(paths.GatewayJSONL)

	rc := &Reconciliation{
		GeneratedUTC: nowUTC(), PerGroup: perGroup, Seed: randomSeed,
		Cells:     EvaluateGrid(),
		Sweep:     SweepLimits(DefaultMix(), DefaultLimitGrid()),
		Budget:    DefaultResourceBudget(),
		Interval:  DeriveInterval(DefaultMix(), DefaultResourceBudget()),
		Occupancy: occ,
		Paths:     paths,
	}

	rc.Audit = auditRecords(recs, lineOf)
	rc.ClientJoin = joinClients(recs, clients)
	rc.Groups = tallyGroups(recs, clients, perGroup, lineOf)
	rc.Random = randomCrossCheck(randomSeed, randomCases)
	rc.Inversion = buildInversions()
	rc.Claims = buildClaims(rc)
	rc.AllPass = true
	for _, c := range rc.Claims {
		if !c.Pass {
			rc.AllPass = false
		}
	}

	// 写 groups.csv
	if err := writeGroupsCSV(paths.GroupsCSV, rc.Groups); err != nil {
		return nil, err
	}
	// 写 gateway-records.csv（回读数据的扁平表）
	if err := WriteRecordsCSV(paths.GatewayCSV, recs); err != nil {
		return nil, err
	}
	// 写 reconciliation.json
	b, err := json.MarshalIndent(rc, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(paths.ReconcileJSON, b, 0o644); err != nil {
		return nil, err
	}
	// 写 reconciliation.md
	md := RenderMarkdown(rc)
	if err := os.WriteFile(paths.ReconcileMD, []byte(md), 0o644); err != nil {
		return nil, err
	}
	// 写 interval-scan.json
	ib, _ := json.MarshalIndent(struct {
		Mix       []LengthClass    `json:"mix"`
		Sweep     []SweepPoint     `json:"sweep"`
		Inversion []InversionRow   `json:"inversion"`
		Interval  FeasibleInterval `json:"interval"`
		Budget    ResourceBudget   `json:"budget"`
	}{DefaultMix(), rc.Sweep, rc.Inversion, rc.Interval, rc.Budget}, "", "  ")
	_ = os.WriteFile(paths.IntervalJSON, ib, 0o644)

	return rc, nil
}

// scanLineNumbers 返回 key(mode|req_id) -> 日志行号（1 起）。
func scanLineNumbers(path string) map[string]int {
	m := map[string]int{}
	f, err := os.Open(path)
	if err != nil {
		return m
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	line := 0
	for sc.Scan() {
		line++
		var r Record
		if json.Unmarshal(sc.Bytes(), &r) == nil {
			m[r.Mode+"|"+r.ReqID] = line
		}
	}
	return m
}

func auditRecords(recs []Record, lineOf map[string]int) RecordAudit {
	a := RecordAudit{TotalRecords: len(recs)}
	for _, r := range recs {
		line := lineOf[r.Mode+"|"+r.ReqID]
		key := r.Mode + "|" + r.ReqID
		_ = key
		predCut := r.MsgBytes > r.LimitBytes
		if r.Mode == ModeSliceParse {
			a.SliceRecords++
		} else {
			a.EdgeRecords++
		}
		// 行级谓词：日志自带的 cut/truncated 必须与 (M>L) 独立复算一致。
		if predCut == r.Cut && r.Cut == r.Truncated {
			a.LinePredicateOK++
		} else {
			a.Mismatches = append(a.Mismatches, AuditMismatch{Line: line, ReqID: r.ReqID,
				Issue: fmt.Sprintf("截断标志不一致: M=%d L=%d predCut=%v cut=%v trunc=%v",
					r.MsgBytes, r.LimitBytes, predCut, r.Cut, r.Truncated)})
		}
		// 解析一致性（仅 slice 口径）：切断必解析失败且有错误串；未切断必解析成功。
		if r.Mode == ModeSliceParse {
			ok := false
			if r.Cut {
				ok = r.ParseInvoked && !r.ParseOK && r.ParseErr != ""
			} else {
				ok = r.ParseInvoked && r.ParseOK && r.ParseErr == ""
			}
			if ok {
				a.ParseConsistencyOK++
			} else {
				a.Mismatches = append(a.Mismatches, AuditMismatch{Line: line, ReqID: r.ReqID,
					Issue: fmt.Sprintf("解析结果与截断不一致: cut=%v invoked=%v ok=%v err=%q",
						r.Cut, r.ParseInvoked, r.ParseOK, r.ParseErr)})
			}
			// 状态码一致性：切断 413，完整 200。
			wantStatus := 200
			if r.Cut {
				wantStatus = 413
			}
			if r.HTTPStatus == wantStatus {
				a.StatusConsistencyOK++
			} else {
				a.Mismatches = append(a.Mismatches, AuditMismatch{Line: line, ReqID: r.ReqID,
					Issue: fmt.Sprintf("HTTP 状态 %d 与预期 %d 不一致", r.HTTPStatus, wantStatus)})
			}
		}
	}
	a.MismatchCount = len(a.Mismatches)
	return a
}

func joinClients(recs []Record, clients []ClientRecord) ClientJoin {
	cj := ClientJoin{ClientRecords: len(clients)}
	cm := map[string]ClientRecord{}
	for _, c := range clients {
		cm[c.Mode+"|"+c.ReqID] = c
	}
	for _, r := range recs {
		c, ok := cm[r.Mode+"|"+r.ReqID]
		if !ok {
			cj.Mismatches = append(cj.Mismatches, AuditMismatch{ReqID: r.ReqID, Issue: "客户端日志缺失该请求"})
			continue
		}
		if c.Err == "" && c.Status == r.HTTPStatus {
			cj.Matched++
		} else {
			cj.Mismatches = append(cj.Mismatches, AuditMismatch{ReqID: r.ReqID,
				Issue: fmt.Sprintf("网关状态=%d 客户端状态=%d 客户端错误=%q", r.HTTPStatus, c.Status, c.Err)})
		}
	}
	cj.MismatchCount = len(cj.Mismatches)
	return cj
}

func tallyGroups(recs []Record, clients []ClientRecord, perGroup int, lineOf map[string]int) []GroupTally {
	groups := DefaultGroups()
	out := make([]GroupTally, 0, len(groups))
	clientByKey := map[string]ClientRecord{}
	for _, c := range clients {
		clientByKey[c.Mode+"|"+c.ReqID] = c
	}
	for _, g := range groups {
		t := GroupTally{
			Group: g.ID, MsgKiB: g.MsgKiB, LimitKiB: g.LimitKiB,
			MsgBytes: g.MsgBytes, LimitBytes: g.LimitBytes,
			ModelPredTrunc: PredictedTrunc(g, perGroup),
			MultiTrunc:     PredictedTrunc(g, perGroup) > 1,
		}
		var sliceLines, edgeLines []int
		for _, r := range recs {
			if r.Group != g.ID {
				continue
			}
			line := lineOf[r.Mode+"|"+r.ReqID]
			if r.Mode == ModeSliceParse {
				t.SliceRequests++
				sliceLines = append(sliceLines, line)
				if r.Truncated {
					t.GwTrunc++
					t.TruncReqIDs = append(t.TruncReqIDs, r.ReqID)
				}
				if r.ParseOK {
					t.GwParseOK++
				} else {
					t.GwParseFail++
				}
				if r.HTTPStatus == 413 {
					t.GwStatus413++
				}
				if c, ok := clientByKey[r.Mode+"|"+r.ReqID]; ok {
					if c.Err == "" && c.Status == r.HTTPStatus {
						t.ClientStatusMatch++
					} else if c.Err != "" {
						t.ClientErrors++
					}
				}
			} else {
				t.EdgeRequests++
				edgeLines = append(edgeLines, line)
				if r.Truncated && r.HTTPStatus == 413 {
					t.EdgeReject++
				}
				if r.ParseInvoked {
					t.EdgeAppParseSeen++
					if r.ParseOK {
						t.EdgeParseOK++
					} else {
						t.EdgeParseFail++
					}
				}
			}
		}
		sort.Ints(sliceLines)
		sort.Ints(edgeLines)
		t.LogLines = lineRange(sliceLines)
		t.CheckDelta = t.ModelPredTrunc - t.GwTrunc
		t.CountDeviation = t.GwTrunc - t.GwParseFail // slice 管线：截断与解析报错一一对应
		// 跨日志源口径：边缘 413 不进解析器，应用解析报错台账看不到这些截断；
		// 偏差 = 边缘网关截断数 − 边缘口径下应用侧解析失败数（被拒请求不产生解析记录）。
		t.CrossSourceDelta = t.EdgeReject - t.EdgeParseFail
		out = append(out, t)
	}
	return out
}

func lineRange(lines []int) string {
	if len(lines) == 0 {
		return "-"
	}
	return fmt.Sprintf("%d-%d", lines[0], lines[len(lines)-1])
}

// RandomResult 用固定种子做 500 组 (M,L) 随机交叉核对：
// 独立谓词 Cut=(M>L) 必须与「生成合法报文→切片→真实 json 解析」的成败完全一致。
func randomCrossCheck(seed int64, n int) RandomResult {
	rnd := rand.New(rand.NewSource(seed))
	failures := 0
	for i := 0; i < n; i++ {
		m := int64(200 + rnd.Intn(300*int(KiB))) // 200B .. ~300KiB
		l := int64(1 + rnd.Intn(400*int(KiB)))   // 1B .. ~400KiB
		body := SampleBody(i+1, m)
		pr := ParseSliced(body, l)
		expectOK := m <= l
		if pr.Cut != (m > l) || pr.ParseOK != expectOK {
			failures++
		}
	}
	return RandomResult{
		Seed: seed, Cases: n, Failures: failures, AllConsistent: failures == 0,
		Detail: fmt.Sprintf("固定种子 %d，%d 组随机 (报文长度, 上限)：切片谓词与 json 解析成败不一致 %d 组", seed, n, failures),
	}
}

func buildInversions() []InversionRow {
	mix := DefaultMix()
	grid := DefaultLimitGrid()
	rows := []InversionRow{}
	for _, scope := range []string{"all", "legal"} {
		legalOnly := scope == "legal"
		for _, tau := range []float64{0.0, 0.01, 0.05, 0.10} {
			L, p, ok := InvertBudget(mix, grid, tau, legalOnly)
			actual := p.TauAll
			if legalOnly {
				actual = p.TauLegal
			}
			rows = append(rows, InversionRow{
				Scope: scope, TauMax: tau, LimitBytes: L,
				LimitKiB: float64(L) / float64(KiB), TauActual: actual, Found: ok,
			})
		}
	}
	return rows
}

func buildClaims(rc *Reconciliation) []Claim {
	cs := []Claim{}
	add := func(id, desc string, pass bool, detail string) {
		cs = append(cs, Claim{ID: id, Desc: desc, Pass: pass, Detail: detail})
	}

	// C01 网格参数
	want := DefaultGroups()
	gridOK := len(rc.Groups) == len(want)
	detail := []string{}
	for i, t := range rc.Groups {
		if i < len(want) {
			if t.MsgBytes != want[i].MsgBytes || t.LimitBytes != want[i].LimitBytes || t.Group != want[i].ID {
				gridOK = false
			}
			detail = append(detail, fmt.Sprintf("%s=M%dKiB/L%dKiB", t.Group, t.MsgKiB, t.LimitKiB))
		}
	}
	add("C01", "四组网格 = 报文{64,256}KiB × 上限{32,128}KiB，顺序 G1..G4", gridOK, strings.Join(detail, "；"))

	// C02 四格切片解析锁定
	wantCut := []bool{true, false, true, true}
	wantOK := []bool{false, true, false, false}
	cellOK := true
	cdet := []string{}
	for i, c := range rc.Cells {
		if c.Eval.Cut != wantCut[i] || c.Eval.ParseOK != wantOK[i] {
			cellOK = false
		}
		errS := c.Eval.ParseErr
		if len(errS) > 48 {
			errS = errS[:48] + "…"
		}
		cdet = append(cdet, fmt.Sprintf("%s cut=%v parse_ok=%v err=%q", c.Group.ID, c.Eval.Cut, c.Eval.ParseOK, errS))
	}
	add("C02", "切片模型四格结果锁定：G1/G3/G4 切断且解析失败，G2 整包解析成功", cellOK, strings.Join(cdet, "；"))

	// C03 网关截断计数
	wantTrunc := []int{rc.PerGroup, 0, rc.PerGroup, rc.PerGroup}
	countOK := true
	cdet = []string{}
	for i, t := range rc.Groups {
		if t.GwTrunc != wantTrunc[i] {
			countOK = false
		}
		cdet = append(cdet, fmt.Sprintf("%s 网关截断=%d 模型预测=%d", t.Group, t.GwTrunc, t.ModelPredTrunc))
	}
	add("C03", fmt.Sprintf("真实网关四组截断次数 = [%d,0,%d,%d]（每组 %d 条）", rc.PerGroup, rc.PerGroup, rc.PerGroup, rc.PerGroup),
		countOK, strings.Join(cdet, "；"))

	// C04 逐行审计
	add("C04", "网关日志逐行复算：截断标志、解析一致性、状态码全部一致",
		rc.Audit.MismatchCount == 0 && rc.Audit.TotalRecords == 8*rc.PerGroup,
		fmt.Sprintf("记录 %d 条（slice %d / edge %d），谓词一致 %d，解析一致 %d，状态一致 %d，不一致 %d",
			rc.Audit.TotalRecords, rc.Audit.SliceRecords, rc.Audit.EdgeRecords,
			rc.Audit.LinePredicateOK, rc.Audit.ParseConsistencyOK, rc.Audit.StatusConsistencyOK, rc.Audit.MismatchCount))

	// C05 模型↔日志偏差
	deltaOK := true
	for _, t := range rc.Groups {
		if t.CheckDelta != 0 {
			deltaOK = false
		}
	}
	add("C05", "模型预测截断数与网关日志计数逐组偏差 Δ_check 全为 0", deltaOK,
		fmt.Sprintf("check_delta=[%s]", joinInts(rc.Groups, func(t GroupTally) int { return t.CheckDelta })))

	// C06 客户端 join
	add("C06", "客户端独立观测与网关日志按 ReqID 逐条 join，状态全部一致",
		rc.ClientJoin.MismatchCount == 0 && rc.ClientJoin.Matched == rc.Audit.TotalRecords,
		fmt.Sprintf("客户端记录 %d，匹配 %d，不一致 %d", rc.ClientJoin.ClientRecords, rc.ClientJoin.Matched, rc.ClientJoin.MismatchCount))

	// C07 边缘对照
	edgeOK := true
	edet := []string{}
	for i, t := range rc.Groups {
		wantEdge := wantTrunc[i]
		if t.EdgeReject != wantEdge {
			edgeOK = false
		}
		edet = append(edet, fmt.Sprintf("%s edge413=%d edge解析成功=%d 跨源偏差=%d",
			t.Group, t.EdgeReject, t.EdgeParseOK, t.CrossSourceDelta))
	}
	add("C07", "边缘 413 对照计数同网格；被拒请求不进解析器，跨日志源偏差 = 截断数",
		edgeOK, strings.Join(edet, "；"))

	// C08 区间下界
	p256 := sweepPoint(rc.Sweep, 256*KiB)
	p128 := sweepPoint(rc.Sweep, 128*KiB)
	p32 := sweepPoint(rc.Sweep, 32*KiB)
	lowerOK := rc.Interval.LLow == 256*KiB && p256.TauLegal == 0 &&
		absF(p128.TauAll-0.10) < 1e-9 && absF(p32.TauAll-0.25) < 1e-9
	add("C08", "搭配区间下界 = 最大合法报文 M_max = 256KiB；τ_legal(256K)=0，τ(128K)=10%，τ(32K)=25%",
		lowerOK, fmt.Sprintf("L_low=%dKiB L_high=%dKiB；τ_all@32K=%.3f @128K=%.3f @256K=%.3f（τ_legal@256K=%.3f）",
			rc.Interval.LLow/KiB, rc.Interval.LHigh/KiB, p32.TauAll, p128.TauAll, p256.TauAll, p256.TauLegal))

	// C09 占用实测
	if rc.Occupancy != nil {
		add("C09", "真实套接字定速占用 8 场景全部符合 min(M,L)/b 线性模型，O6≈O5、O8≈4×O7",
			rc.Occupancy.AllPass, fmt.Sprintf("场景 %d 个，全部通过=%v；O5=%.0fms O6=%.0fms O7=%.0fms O8=%.0fms",
				len(rc.Occupancy.Scenarios), rc.Occupancy.AllPass,
				occMS(rc.Occupancy, "O5"), occMS(rc.Occupancy, "O6"), occMS(rc.Occupancy, "O7"), occMS(rc.Occupancy, "O8")))
	} else {
		add("C09", "真实套接字定速占用证据", false, "未运行占用实验")
	}

	// C10 随机交叉核对
	add("C10", "固定种子 500 组随机 (M,L)：切片谓词与真实 json 解析成败完全一致",
		rc.Random.AllConsistent, rc.Random.Detail)

	return cs
}

func sweepPoint(pts []SweepPoint, L int64) SweepPoint {
	for _, p := range pts {
		if p.LimitBytes == L {
			return p
		}
	}
	return SweepPoint{}
}

func occMS(o *OccupancyReport, id string) float64 {
	for _, s := range o.Scenarios {
		if s.ID == id {
			return s.MeasuredMS
		}
	}
	return 0
}

func joinInts(ts []GroupTally, f func(GroupTally) int) string {
	xs := make([]string, len(ts))
	for i, t := range ts {
		xs[i] = fmt.Sprintf("%d", f(t))
	}
	return strings.Join(xs, ",")
}

func absF(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}
