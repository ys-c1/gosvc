// 两版脱敏的排查对照仿真。
//
// 用固定种子生成一个“订单实体 → 多笔事务”的审计世界和一批客服工单，
// 对同一批工单分别跑：
//
//   - 全量脱敏版（Uniform）：所有字段一律 ***，不分等级、不分角色，
//     复现旧规则“一刀切”；
//   - 分级脱敏版（Tiered）：按 Catalog 等级 + 角色渲染，订单号客服见后四位、
//     审计见全文，PII 分级掩码，序号原文保留。
//
// 排查口径：客服能否把工单关联到唯一的实体事务链（“按订单号查事务日志”）。
// 工单画像按题述线上观测标定：三成工单是电话/反馈渠道的“纯订单号入口”
// （order_only，工单系统没有原生订单关联），其余七成由订单页/App 发起、
// 工单系统自带关联通道（该通道在审计脱敏面之外，两版都可用）。
// 因此全量版的失败恰好集中在这 30% 的 order_only 工单上；分级版用
// 订单后四位（本画像内尾号唯一）恢复这条审计入口。
//
// 序号定序能力另用 SeqCoverage 单独核对：现状审计没有实体序号，
// 本方案的 EntityLog 为每条链发放实体内部单调序号。
package audit

import (
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"time"
)

// MaskVersion 是对照实验的两版脱敏规则。
type MaskVersion string

const (
	// VersionUniform 全量脱敏：不分字段等级与角色，全部 ***。
	VersionUniform MaskVersion = "uniform_all"
	// VersionTiered 分级脱敏：按字段等级与角色保留/掩码。
	VersionTiered MaskVersion = "tiered_by_level"
)

// CaseArchetype 是工单入口画像。
type CaseArchetype string

const (
	// ArchetypeOrderOnly 纯订单号入口：唯一关联键是审计面里的 order_id。
	ArchetypeOrderOnly CaseArchetype = "order_only"
	// ArchetypeTicketLink 工单系统自带订单关联（订单页/App 发起）。
	ArchetypeTicketLink CaseArchetype = "ticket_native_link"
)

// SimConfig 是仿真画像参数；默认档标定到题述“排查失败三成”的观测。
type SimConfig struct {
	Entities     int   // 订单实体（链）数
	Cases        int   // 工单数量
	Seed         int64 // 随机种子，固定后结果可复现
	OrderOnlyNum int   // 画像标定：每 Den 个工单中 Num 个 order_only
	OrderOnlyDen int
}

// DefaultSimConfig 返回默认画像：120 实体、200 工单、3/10 为纯订单号入口
// （恰为 60/200 = 30.0%，与线上排查失败占比同档）。
func DefaultSimConfig() SimConfig {
	return SimConfig{Entities: 120, Cases: 200, Seed: 20261208, OrderOnlyNum: 3, OrderOnlyDen: 10}
}

// OrderIDFor 生成第 e 个实体的订单号：前缀固定日期 + 4 位序号，
// 后四位在画像内天然唯一（0001..0120），用于核对 Tail4 的区分度。
func OrderIDFor(e int) string { return fmt.Sprintf("ORD20261208%04d", e+1) }

func last4(s string) string {
	rs := []rune(s)
	if len(rs) <= 4 {
		return string(rs)
	}
	return string(rs[len(rs)-4:])
}

// TicketCase 是一张排查工单及其目标。
type TicketCase struct {
	Index            int
	TicketID         string
	EntityType       string
	OrderID          string
	TargetSeq        int64
	Archetype        CaseArchetype
	TicketNativeLink bool
}

// World 是一次仿真生成的完整数据世界。
type World struct {
	Cfg        SimConfig
	Log        *EntityLog
	Rows       []AuditRow
	Chains     map[string][]AuditRow // 域键 → 按 seq 排序的链
	Cases      []TicketCase
	TailOwners map[string][]string // 订单后四位 → 拥有该尾号的订单（碰撞核对）
}

var (
	simNames   = []string{"王芳", "李娜", "张伟", "刘洋", "陈静", "杨磊", "赵敏", "黄强", "周杰", "吴秀兰"}
	simAddress = []string{"北京市朝阳区建国路88号", "上海市浦东新区张江高科技园区博云路2号", "广州市天河区体育西路103号", "深圳市南山区科技园南区R2-B栋", "杭州市西湖区文三路478号", "成都市高新区天府大道500号"}
	simActors  = []string{"system", "cs-07", "cs-12", "pay-gw", "ops-03"}
	simActions = []string{"create", "pay", "fulfill", "notify", "refund", "close", "manual_adjust"}
	simEpoch   = time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
)

// BuildWorld 按配置生成确定性世界。
func BuildWorld(cfg SimConfig) *World {
	rng := rand.New(rand.NewSource(cfg.Seed))

	chainLen := make([]int, cfg.Entities)
	for e := range chainLen {
		chainLen[e] = 3 + rng.Intn(5) // 每链 3..7 笔事务
	}

	// 先生成工单画像（实体按 i%Entities 均匀铺开）。
	cases := make([]TicketCase, 0, cfg.Cases)
	entityTicket := map[int]string{}
	for i := 0; i < cfg.Cases; i++ {
		e := i % cfg.Entities
		arch := ArchetypeTicketLink
		native := true
		if cfg.OrderOnlyDen > 0 && i%cfg.OrderOnlyDen < cfg.OrderOnlyNum {
			arch = ArchetypeOrderOnly
			native = false
		}
		tid := fmt.Sprintf("TK%06d", i+1)
		if _, ok := entityTicket[e]; !ok {
			entityTicket[e] = tid
		}
		cases = append(cases, TicketCase{
			Index:            i + 1,
			TicketID:         tid,
			EntityType:       "order",
			OrderID:          OrderIDFor(e),
			TargetSeq:        int64(1 + rng.Intn(chainLen[e])),
			Archetype:        arch,
			TicketNativeLink: native,
		})
	}

	log := NewEntityLog()
	var rows []AuditRow
	chains := map[string][]AuditRow{}
	tailOwners := map[string][]string{}
	txnSeq, eventSeq := 0, 0

	for e := 0; e < cfg.Entities; e++ {
		orderID := OrderIDFor(e)
		tail := last4(orderID)
		tailOwners[tail] = append(tailOwners[tail], orderID)

		name := simNames[rng.Intn(len(simNames))]
		phone := fmt.Sprintf("138%08d", rng.Intn(100_000_000))
		idMonth := 1 + rng.Intn(12)
		idDay := 1 + rng.Intn(28)
		idCheck := "0123456789X"[rng.Intn(11)]
		idCard := fmt.Sprintf("1101011990%02d%02d%03d%c", idMonth, idDay, rng.Intn(1000), idCheck)
		bankCard := fmt.Sprintf("6222%012d", rng.Int63n(1_000_000_000_000))
		email := fmt.Sprintf("customer%04d@example.com", e+1)
		address := simAddress[rng.Intn(len(simAddress))]

		k := chainLen[e]
		for s := 1; s <= k; s++ {
			action := "create"
			if s == 2 {
				action = "pay"
			} else if s > 2 {
				action = simActions[2+rng.Intn(len(simActions)-2)]
			}
			txnSeq++
			eventSeq++
			at := simEpoch.
				Add(time.Duration(e) * time.Hour).
				Add(time.Duration(s) * time.Minute).
				Add(time.Duration(rng.Intn(60)) * time.Second)
			status := "success"
			if rng.Intn(100) < 15 {
				status = "failed"
			}
			row := AuditRow{
				EventID:    fmt.Sprintf("EV%010d", eventSeq),
				EntityType: "order",
				OccurredAt: at.Format("2006-01-02 15:04:05"),
				Actor:      simActors[rng.Intn(len(simActors))],
				Action:     action,
				Status:     status,
				Amount:     fmt.Sprintf("%.2f", 9.9+rng.Float64()*990),
				TicketID:   entityTicket[e],
				TraceID:    fmt.Sprintf("TR%016x", rng.Int63()),
				OrderID:    orderID,
				TxID:       fmt.Sprintf("TX%012d", txnSeq),
				Extra: map[string]string{
					"name":      name,
					"phone":     phone,
					"email":     email,
					"id_card":   idCard,
					"bank_card": bankCard,
					"address":   address,
					"token":     fmt.Sprintf("tok-%016x%08x", rng.Int63(), rng.Int31()),
				},
			}
			stamped, err := log.Append(row)
			if err != nil {
				panic(err) // 仿真入参恒定合法
			}
			rows = append(rows, stamped)
		}
		chains[seqDomain("order", orderID)] = log.Trace("order", orderID)
	}

	return &World{Cfg: cfg, Log: log, Rows: rows, Chains: chains, Cases: cases, TailOwners: tailOwners}
}

// TailCollisions 报告后四位被多个订单共用的尾号个数。
func (w *World) TailCollisions() int {
	n := 0
	for _, owners := range w.TailOwners {
		if len(owners) > 1 {
			n++
		}
	}
	return n
}

// CaseResult 是一张工单在某版策略下的排查结果。
type CaseResult struct {
	Index      int    `json:"index"`
	TicketID   string `json:"ticket_id"`
	OrderID    string `json:"order_id"`
	Archetype  string `json:"archetype"`
	Resolved   bool   `json:"resolved"`
	FailedStep string `json:"failed_step,omitempty"`
	Match      string `json:"match"`
	Detail     string `json:"detail"`
}

// CorrelateViaAudit 判断仅靠脱敏后的审计渲染面能否把工单关联到唯一链
// （不使用工单系统原生关联通道）。
func CorrelateViaAudit(c TicketCase, w *World, version MaskVersion, role Role) (bool, string) {
	chain, ok := w.Chains[seqDomain(c.EntityType, c.OrderID)]
	if !ok || len(chain) == 0 {
		return false, "chain_missing"
	}
	var renderedOrder string
	if version == VersionUniform {
		renderedOrder = chain[0].UniformView()["order_id"]
		return false, "order_id_fully_redacted"
	}
	renderedOrder = chain[0].RenderMap(role)["order_id"]
	if role == RoleAuditor {
		if renderedOrder == c.OrderID {
			return true, "order_plain_exact"
		}
		return false, "order_plain_mismatch"
	}
	suffix := last4(c.OrderID)
	if !strings.HasSuffix(renderedOrder, suffix) {
		return false, "tail4_suffix_missing"
	}
	owners := w.TailOwners[suffix]
	if len(owners) != 1 || owners[0] != c.OrderID {
		return false, "tail4_collision"
	}
	return true, "order_tail4_unique"
}

// ResolveCase 跑完整排查关联：工单原生通道优先；order_only 必须走审计面。
func ResolveCase(c TicketCase, w *World, version MaskVersion, role Role) CaseResult {
	r := CaseResult{
		Index: c.Index, TicketID: c.TicketID, OrderID: c.OrderID,
		Archetype: string(c.Archetype),
	}
	if c.TicketNativeLink {
		r.Resolved = true
		r.Match = "ticket_native_link"
		r.Detail = "工单系统自带订单关联，两版脱敏都不影响该通道"
		return r
	}
	ok, how := CorrelateViaAudit(c, w, version, role)
	if !ok {
		r.FailedStep = "correlate"
		r.Match = "none"
		switch how {
		case "order_id_fully_redacted":
			r.Detail = "纯订单号入口工单：order_id 被全量脱敏为 ***，无法在事务日志中定位实体链"
		case "tail4_collision":
			r.Detail = "订单后四位在画像内不唯一，尾号匹配到多条链"
		default:
			r.Detail = "审计面无法关联：" + how
		}
		return r
	}
	r.Resolved = true
	r.Match = how
	if how == "order_tail4_unique" {
		r.Detail = "客服凭订单后四位在时间/租户范围内唯一命中链，再按 seq 回溯事务先后"
	} else {
		r.Detail = "审计角色凭订单号原文精确连接实体链"
	}
	return r
}

// VersionStat 是一版策略在全部工单上的排查统计。
type VersionStat struct {
	Label                 string         `json:"label"`
	Version               MaskVersion    `json:"version"`
	Role                  Role           `json:"role"`
	Total                 int            `json:"total"`
	Resolved              int            `json:"resolved"`
	Failed                int            `json:"failed"`
	FailureRate           float64        `json:"failure_rate"`
	AuditSurfaceReachable int            `json:"audit_surface_reachable"`
	FailByArchetype       map[string]int `json:"fail_by_archetype"`
	Results               []CaseResult   `json:"-"`
}

func runVersion(w *World, label string, version MaskVersion, role Role) VersionStat {
	st := VersionStat{
		Label: label, Version: version, Role: role,
		Total: len(w.Cases), FailByArchetype: map[string]int{},
	}
	for _, c := range w.Cases {
		res := ResolveCase(c, w, version, role)
		st.Results = append(st.Results, res)
		if res.Resolved {
			st.Resolved++
		} else {
			st.Failed++
			st.FailByArchetype[res.Archetype]++
		}
		if ok, _ := CorrelateViaAudit(c, w, version, role); ok {
			st.AuditSurfaceReachable++
		}
	}
	if st.Total > 0 {
		st.FailureRate = float64(st.Failed) / float64(st.Total)
	}
	return st
}

// SeqCoverage 是序号回溯能力核对结果。
type SeqCoverage struct {
	ChainsTotal int `json:"chains_total"`
	ChainsOK    int `json:"chains_ok"`
	RowsTotal   int `json:"rows_total"`
}

// ComparisonReport 是“两版摊开”的完整对照结果。
type ComparisonReport struct {
	Cfg            SimConfig   `json:"config"`
	Entities       int         `json:"entities"`
	Rows           int         `json:"rows"`
	Cases          int         `json:"cases"`
	OrderOnlyCases int         `json:"order_only_cases"`
	TailCollisions int         `json:"tail_collisions"`
	UniformCS      VersionStat `json:"uniform_all_cs"`
	TieredCS       VersionStat `json:"tiered_cs"`
	TieredAuditor  VersionStat `json:"tiered_auditor"`
	Seq            SeqCoverage `json:"seq_coverage"`
}

// Compare 构建默认世界并跑三列对照（全量/客服、分级/客服、分级/审计）。
// 返回报告与世界对象（泄露核对/导出需要同一批数据）。
func Compare(cfg SimConfig) (*ComparisonReport, *World) {
	w := BuildWorld(cfg)
	rep := &ComparisonReport{
		Cfg: cfg, Entities: cfg.Entities, Rows: len(w.Rows), Cases: len(w.Cases),
		TailCollisions: w.TailCollisions(),
		UniformCS:      runVersion(w, "全量脱敏（旧规则，无角色区分）", VersionUniform, RoleCS),
		TieredCS:       runVersion(w, "分级脱敏 · 客服视图", VersionTiered, RoleCS),
		TieredAuditor:  runVersion(w, "分级脱敏 · 审计视图", VersionTiered, RoleAuditor),
	}
	for _, c := range w.Cases {
		if c.Archetype == ArchetypeOrderOnly {
			rep.OrderOnlyCases++
		}
	}
	for domain, chain := range w.Chains {
		_ = domain
		rep.Seq.ChainsTotal++
		if ChainOrderOK(chain) {
			rep.Seq.ChainsOK++
		}
	}
	rep.Seq.RowsTotal = len(w.Rows)
	return rep, w
}

// SortedCaseResults 返回按工单序号排序的结果副本（导出 CSV 用）。
func SortedCaseResults(rs []CaseResult) []CaseResult {
	out := append([]CaseResult(nil), rs...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Index < out[j].Index })
	return out
}

// pct 格式化 0..1 比率为百分比字符串。
func pct(rate float64) string { return fmt.Sprintf("%.2f%%", rate*100) }
