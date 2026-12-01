package reconcile

import (
	"fmt"
	"runtime"
	"time"
)

// Assertion 是一条可机器核对的证明断言。
type Assertion struct {
	Name string `json:"name"`
	Want string `json:"want"`
	Got  string `json:"got"`
	Pass bool   `json:"pass"`
}

// IncidentProof 复刻题述"列表第二页 vs 导出总数差三笔"的事故。
type IncidentProof struct {
	Seed                int   `json:"seed"`
	ListCount           int64 `json:"list_count"`             // 列表（事务外读）看到的总数
	ListSnapCSN         int64 `json:"list_snap_csn"`
	CommitsBetweenReads int   `json:"commits_between_reads"`   // 两次读之间别人下单并提交的笔数
	ExportCount         int64 `json:"export_count"`            // 导出（事务内 RR，下单后才首次读）看到的总数
	ExportSnapCSN       int64 `json:"export_snap_csn"`
	ObservedGap         int64 `json:"observed_gap"` // 两个数字之差
	LedgerDelta         int64 `json:"ledger_delta"` // 对账台账：区间 CSN 提交数
	// 反事实：导出事务若在下单前就开启并钉住旧快照，下单后重读仍是旧值。
	EarlyPinnedBefore int64 `json:"early_pinned_before"`
	EarlyPinnedAfter  int64 `json:"early_pinned_after"`
	EarlyPinnedCSN    int64 `json:"early_pinned_csn"`
	CounterfactualGap int64 `json:"counterfactual_gap"`
	ReproducedThree   bool  `json:"reproduced_gap_of_three"`
}

// ContrastProof 是 RC 与 RR 快照差异的受控对照实验。
type ContrastProof struct {
	Seed int `json:"seed"`
	K    int `json:"commits_during_interval"`

	RRBefore     int64 `json:"rr_before"`
	RRSnapBefore int64 `json:"rr_snap_before_csn"`
	RRAfter      int64 `json:"rr_after"`
	RRSnapAfter  int64 `json:"rr_snap_after_csn"`
	RRDelta      int64 `json:"rr_delta"`

	RCBefore     int64 `json:"rc_before"`
	RCSnapBefore int64 `json:"rc_snap_before_csn"`
	RCAfter      int64 `json:"rc_after"`
	RCSnapAfter  int64 `json:"rc_snap_after_csn"`
	RCDelta      int64 `json:"rc_delta"`

	LatestAfter   int64 `json:"latest_count_after"`
	CrossLevelGap int64 `json:"cross_level_gap"` // RCAfter - RRAfter
	LedgerDelta   int64 `json:"ledger_delta"`    // 区间提交台账笔数
}

// SetDemoProof 展示查询集合在 RC 逐语句 vs RR 单事务下的快照散布。
type SetDemoProof struct {
	Seed             int   `json:"seed"`
	RCListCountCSN   int64 `json:"rc_list_count_csn"`
	RCListCount      int64 `json:"rc_list_count"`
	ExtraCommits     int   `json:"extra_commits_before_export"`
	RCExportCountCSN int64 `json:"rc_export_count_csn"`
	RCExportCount    int64 `json:"rc_export_count"`
	RCSpread         int64 `json:"rc_set_spread"`
	RCHeadlineDiff   int64 `json:"rc_headline_diff"`
	RRPinnedSpread   int64 `json:"rr_pinned_spread"`
	RRPinnedHeadline int64 `json:"rr_pinned_headline_diff"`
	RRPinnedCSN      int64 `json:"rr_pinned_csn"`
}

// ProofResult 是第一阶段"证明"的完整结构化结果。
type ProofResult struct {
	GoVersion  string      `json:"go_version"`
	RanAt      time.Time   `json:"ran_at"`
	Incident   IncidentProof `json:"incident_three"`
	Contrast   ContrastProof `json:"rc_vs_rr_contrast"`
	SetDemo    SetDemoProof `json:"query_set_demo"`
	Assertions []Assertion `json:"assertions"`
	Pass       bool        `json:"pass"`
}

// RunProof 执行确定性的快照证明。所有交错都由代码显式编排，
// 不依赖时序，因此 `go test` 与命令行每次得到相同结论。
func RunProof() *ProofResult {
	p := &ProofResult{GoVersion: runtime.Version(), RanAt: time.Now()}
	check := func(name, want string, pass bool, got any) {
		p.Assertions = append(p.Assertions, Assertion{
			Name: name, Want: want, Got: fmt.Sprint(got), Pass: pass,
		})
	}

	// ---------- A. 复刻题述事故：差三笔 ----------
	s := NewStore(100)

	// 反事实事务：在任何新下单之前开启 RR 事务并首次读，钉住 CSN=100。
	earlyTx := s.Begin(RepeatableRead)
	earlyBefore, earlySnap := earlyTx.Count()

	// 列表在事务外读（自动提交），与 earlyTx 看到同一刻快照。
	listSnap := s.LatestSnapshot()
	listCount := s.Count(listSnap)

	const midOrders = 3 // 中间有别人下单，3 笔提交
	for i := 0; i < midOrders; i++ {
		s.InsertAndCommit(1299 + int64(i)*100)
	}

	// 导出在事务内读：事务在 3 笔提交之后才首次读，快照推进到 CSN=103。
	exportTx := s.Begin(RepeatableRead)
	exportCount, exportSnap := exportTx.Count()
	ledgerDelta := s.CommitsBetween(listSnap.CSN, exportSnap.CSN)
	gap := exportCount - listCount

	// 反事实重读：earlyTx 仍钉在 CSN=100，看不到这 3 笔。
	earlyAfter, earlySnapAfter := earlyTx.Count()
	cfGap := earlyAfter - listCount

	p.Incident = IncidentProof{
		Seed: 100, ListCount: listCount, ListSnapCSN: listSnap.CSN,
		CommitsBetweenReads: midOrders, ExportCount: exportCount,
		ExportSnapCSN: exportSnap.CSN, ObservedGap: gap, LedgerDelta: ledgerDelta,
		EarlyPinnedBefore: earlyBefore, EarlyPinnedAfter: earlyAfter,
		EarlyPinnedCSN: earlySnapAfter.CSN, CounterfactualGap: cfGap,
		ReproducedThree: gap == 3,
	}
	check("事故复刻：列表与导出总数差为 3", "gap=3", gap == 3, fmt.Sprintf("gap=%d", gap))
	check("事故复刻：差额等于区间提交笔数", "gap=ledger=3", gap == ledgerDelta && ledgerDelta == 3,
		fmt.Sprintf("gap=%d ledger=%d", gap, ledgerDelta))
	check("反事实：提前开启的 RR 事务重读仍为 100，差值 0", "early_after=100 cf_gap=0",
		earlyAfter == 100 && earlySnapAfter.CSN == earlySnap.CSN && cfGap == 0,
		fmt.Sprintf("early=%d@%d (before %d@%d) cf_gap=%d",
			earlyAfter, earlySnapAfter.CSN, earlyBefore, earlySnap.CSN, cfGap))

	// ---------- B. RC 与 RR 快照对照：差异量 = 期间提交笔数 ----------
	s2 := NewStore(100)
	rrTx := s2.Begin(RepeatableRead)
	rcTx := s2.Begin(ReadCommitted)
	rrBefore, rrS0 := rrTx.Count()
	rcBefore, rcS0 := rcTx.Count()

	const k = 5 // 对照期间并发提交 5 笔
	for i := 0; i < k; i++ {
		s2.InsertAndCommit(2000 + int64(i))
	}

	rrAfter, rrS1 := rrTx.Count() // 同一 RR 事务内再次读
	rcAfter, rcS1 := rcTx.Count() // 同一 RC 事务内再次读（新语句新快照）
	latest := s2.Count(s2.LatestSnapshot())
	led := s2.CommitsBetween(rcS0.CSN, rcS1.CSN)
	cross := rcAfter - rrAfter

	p.Contrast = ContrastProof{
		Seed: 100, K: k,
		RRBefore: rrBefore, RRSnapBefore: rrS0.CSN,
		RRAfter: rrAfter, RRSnapAfter: rrS1.CSN, RRDelta: rrAfter - rrBefore,
		RCBefore: rcBefore, RCSnapBefore: rcS0.CSN,
		RCAfter: rcAfter, RCSnapAfter: rcS1.CSN, RCDelta: rcAfter - rcBefore,
		LatestAfter: latest, CrossLevelGap: cross, LedgerDelta: led,
	}
	check("起点一致：RC 与 RR 初始快照相同", "count=100 csn=100",
		rrBefore == 100 && rcBefore == 100 && rrS0.CSN == 100 && rcS0.CSN == 100,
		fmt.Sprintf("rr=%d@%d rc=%d@%d", rrBefore, rrS0.CSN, rcBefore, rcS0.CSN))
	check("RR：提交发生后事务内重读快照不变", "rr_delta=0 snap_csn=100",
		rrAfter == rrBefore && rrS1.CSN == rrS0.CSN,
		fmt.Sprintf("rr=%d@%d (before %d@%d)", rrAfter, rrS1.CSN, rrBefore, rrS0.CSN))
	check("RC：提交发生后重读看到全部新提交", fmt.Sprintf("rc_delta=%d", k),
		rcAfter-rcBefore == k && rcS1.CSN-rcS0.CSN == k,
		fmt.Sprintf("rc=%d@%d (before %d@%d)", rcAfter, rcS1.CSN, rcBefore, rcS0.CSN))
	check("核心命题：RC 与 RR 的快照差 = 期间提交笔数", fmt.Sprintf("cross_gap=ledger=%d", k),
		cross == int64(k) && led == int64(k) && cross == led,
		fmt.Sprintf("cross=%d ledger=%d", cross, led))
	check("RC 重读结果等于最新已提交快照", "rc_after=latest=105",
		rcAfter == latest && latest == 100+int64(k),
		fmt.Sprintf("rc_after=%d latest=%d", rcAfter, latest))

	// ---------- C. 查询集合：RC 逐语句散布 vs RR 单事务钉住 ----------
	s3 := NewStore(50)
	rcSetTx := s3.Begin(ReadCommitted)
	listRes, listSn := rcSetTx.Count() // 集合中的列表总数查询
	rcListCSN := listSn.CSN
	for i := 0; i < 2; i++ {
		s3.InsertAndCommit(3000 + int64(i)) // 集合执行期间又提交 2 笔
	}
	expRes, expSn := rcSetTx.Count() // 同一 RC 事务，但新语句取新快照
	rcSpread := expSn.CSN - rcListCSN
	rcDiff := expRes - listRes

	rrResults := RunPinnedSet(s3) // 修复姿势：整个集合一个 RR 事务
	rrSpread := SnapshotSpread(rrResults)
	rrDiff := HeadlineDiff(rrResults)
	rrCSN := rrResults[0].SnapshotCSN

	p.SetDemo = SetDemoProof{
		Seed: 50,
		RCListCountCSN: rcListCSN, RCListCount: listRes,
		ExtraCommits: 2, RCExportCountCSN: expSn.CSN, RCExportCount: expRes,
		RCSpread: rcSpread, RCHeadlineDiff: rcDiff,
		RRPinnedSpread: rrSpread, RRPinnedHeadline: rrDiff, RRPinnedCSN: rrCSN,
	}
	check("RC 集合：两条计数查询跨过 2 次提交，出现 2 笔偏差", "spread=diff=2",
		rcSpread == 2 && rcDiff == 2,
		fmt.Sprintf("spread=%d diff=%d (%d@%d -> %d@%d)",
			rcSpread, rcDiff, listRes, rcListCSN, expRes, expSn.CSN))
	check("RR 集合：四查询同一快照，散布与头条差均为 0", "spread=0 diff=0",
		rrSpread == 0 && rrDiff == 0,
		fmt.Sprintf("spread=%d diff=%d csn=%d", rrSpread, rrDiff, rrCSN))

	p.Pass = true
	for _, a := range p.Assertions {
		if !a.Pass {
			p.Pass = false
			break
		}
	}
	return p
}
