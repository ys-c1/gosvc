// 保留字段后的信息泄露风险核对。
//
// 核对方式与既有日志抽样一致：手里有生成世界的原始明文夹具，逐单元格做
// “原始值是否残留在渲染结果里”的命中检查，再用敏感格式正则兜底
// （手机号/身份证/银行卡/邮箱/令牌）。输出把结果分成三类：
//
//   - Findings / RiskCount：策略之外的明文泄露风险条数（分级版两角色都应为 0）；
//   - ControlledTailCells：策略允许的“后四位”受控暴露单元数（低风险，可枚举核对）；
//   - AuthorizedPlainCells：该角色策略明确授权的原文单元数
//     （如审计视图里的订单号/流水号与所有 L0 排查列）。
//
// 另给两个反事实扫描，用来证明“为什么可逆标识只能留后四位”以及
// “不脱敏”的风险体量：
//   - ScanKeepFullIDsForCS：客服视图把 order_id/tx_id 改回全文；
//   - ScanRawPlain：完全不脱敏的整改前状态。
package audit

import (
	"regexp"
	"sort"
	"strings"
)

// 风险严重度。
const (
	SevCritical = "critical" // L4 凭据
	SevHigh     = "high"     // L3 高敏标识
	SevMedium   = "medium"   // L2 个人信息
	SevLow      = "low"      // L1 可逆标识
)

// LeakFinding 是一条泄露风险条目。
type LeakFinding struct {
	RowIndex int    `json:"row_index"`
	Ref      string `json:"ref"`
	Field    string `json:"field"`
	Level    Level  `json:"level"`
	Severity string `json:"severity"`
	Kind     string `json:"kind"` // raw_value=夹具明文命中；pattern=正则格式命中
	Detail   string `json:"detail"`
}

// LeakReport 是一次扫描的结果。
type LeakReport struct {
	Scenario             string         `json:"scenario"`
	Role                 string         `json:"role,omitempty"`
	Rows                 int            `json:"rows"`
	Cells                int            `json:"cells"`
	RiskCount            int            `json:"risk_count"`
	Findings             []LeakFinding  `json:"findings"`
	ControlledTailCells  int            `json:"controlled_tail_cells"`
	AuthorizedPlainCells int            `json:"authorized_plain_cells"`
	PatternHits          int            `json:"pattern_hits"`
	RiskByField          map[string]int `json:"risk_by_field"`
}

func severityOf(l Level) string {
	switch l {
	case LevelSecret:
		return SevCritical
	case LevelHigh:
		return SevHigh
	case LevelPersonal:
		return SevMedium
	case LevelReversible:
		return SevLow
	default:
		return "info"
	}
}

var (
	rePhone  = regexp.MustCompile(`1[3-9][0-9]{9}`)
	reIDCard = regexp.MustCompile(`[1-9][0-9]{16}[0-9Xx]`)
	reBank   = regexp.MustCompile(`[0-9]{16,19}`)
	reEmail  = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	reToken  = regexp.MustCompile(`tok-[0-9a-f]{16,}`)
)

// PatternHit 是正则在文本中发现的敏感格式片段。
type PatternHit struct {
	Kind  string
	Match string
}

// DetectPatterns 用敏感格式正则扫描文本，带边界校验避免把长数字串
// （如审计行里的订单号数字段）误判为手机号/银行卡。
func DetectPatterns(text string) []PatternHit {
	var hits []PatternHit
	check := func(kind string, re *regexp.Regexp) {
		for _, loc := range re.FindAllStringIndex(text, -1) {
			s, e := loc[0], loc[1]
			if s > 0 && isAlnum(rune(text[s-1])) {
				continue
			}
			if e < len(text) && isAlnum(rune(text[e])) {
				continue
			}
			hits = append(hits, PatternHit{Kind: kind, Match: text[s:e]})
		}
	}
	check("phone", rePhone)
	check("id_card", reIDCard)
	check("bank_card", reBank)
	check("email", reEmail)
	check("token", reToken)
	return hits
}

func isAlnum(r rune) bool {
	return r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}

func isTailMode(m Retention) bool {
	switch m {
	case KeepTail4, ModeIDCardCS, ModeIDCardAuditor, ModeBank:
		return true
	default:
		return false
	}
}

// scanOpts 是一次扫描的参数。
type scanOpts struct {
	scenario   string
	role       Role
	w          *World
	views      []map[string]string
	tailFields map[string]bool // 本场景中按“后四位”形态保留的字段
}

// scanViews 对一组逐行渲染视图做泄露核对。RiskCount 按“存在策略外暴露的
// （行,字段）单元格”计数：同一单元格即使被多个正则命中也只算一条风险；
// PatternHits 单独统计检测器命中次数。
func scanViews(o scanOpts) LeakReport {
	rep := LeakReport{
		Scenario: o.scenario, Role: string(o.role), Rows: len(o.w.Rows),
		Findings: []LeakFinding{}, RiskByField: map[string]int{},
	}
	for i, row := range o.w.Rows {
		view := o.views[i]
		raw := row.RawMap()
		for k, v := range view {
			rep.Cells++
			spec, known := Spec(k)
			mode := Retention(-1)
			if known {
				mode = spec.RetentionFor(o.role)
			}
			// 1) 原始明文夹具残留命中。
			rawExposed := false
			if rv := raw[k]; rv != "" && strings.Contains(v, rv) {
				authorized := known && mode == KeepPlain
				if authorized {
					rep.AuthorizedPlainCells++
				} else {
					lvl := LevelPublic
					if known {
						lvl = spec.Level
					}
					rep.Findings = append(rep.Findings, LeakFinding{
						RowIndex: i + 1, Ref: row.EventID, Field: k, Level: lvl,
						Severity: severityOf(lvl), Kind: "raw_value",
						Detail: "渲染结果仍包含字段原始值",
					})
					rep.RiskByField[k]++
					rawExposed = true
				}
			}
			// 2) 受控尾号暴露单元计数（仅统计本场景确实以尾四位形态渲染的字段）。
			if o.tailFields[k] && strings.Contains(v, "*") {
				rep.ControlledTailCells++
			}
			// 3) 敏感格式正则兜底（只扫个人信息/凭据类字段；L0/L1 结构列
			//    由夹具命中覆盖，避免编号误报）。
			var hits []PatternHit
			if (!known) || spec.Level >= LevelPersonal {
				hits = DetectPatterns(v)
			}
			rep.PatternHits += len(hits)
			// 同一单元格已有明文夹具发现时不再重复出条；纯格式命中才补一条。
			if !rawExposed && len(hits) > 0 {
				kinds := make([]string, 0, len(hits))
				for _, h := range hits {
					kinds = append(kinds, h.Kind+":"+h.Match)
				}
				lvl := LevelHigh
				if hits[0].Kind == "email" {
					lvl = LevelPersonal
				}
				if hits[0].Kind == "token" {
					lvl = LevelSecret
				}
				rep.Findings = append(rep.Findings, LeakFinding{
					RowIndex: i + 1, Ref: row.EventID, Field: k, Level: lvl,
					Severity: severityOf(lvl), Kind: "pattern",
					Detail: "命中敏感格式：" + strings.Join(kinds, "; "),
				})
				rep.RiskByField[k]++
			}
		}
	}
	sort.SliceStable(rep.Findings, func(i, j int) bool {
		a, b := rep.Findings[i], rep.Findings[j]
		if a.RowIndex != b.RowIndex {
			return a.RowIndex < b.RowIndex
		}
		if a.Field != b.Field {
			return a.Field < b.Field
		}
		return a.Kind < b.Kind
	})
	rep.RiskCount = len(rep.Findings)
	return rep
}

// csTailFields 是客服分级视图里以后四位形态暴露的字段。
var csTailFields = map[string]bool{
	"order_id": true, "tx_id": true, "id_card": true, "bank_card": true,
}

// auditorTailFields 是审计分级视图里以后四位/地区码+尾四位形态暴露的字段。
var auditorTailFields = map[string]bool{
	"id_card": true, "bank_card": true,
}

func tieredViews(w *World, role Role) []map[string]string {
	vs := make([]map[string]string, len(w.Rows))
	for i, r := range w.Rows {
		vs[i] = r.RenderMap(role)
	}
	return vs
}

// ScanTiered 核对分级策略下某角色视图的泄露风险。
func ScanTiered(w *World, role Role) LeakReport {
	tail := csTailFields
	if role == RoleAuditor {
		tail = auditorTailFields
	}
	return scanViews(scanOpts{
		scenario: "tiered_" + string(role), role: role, w: w,
		views: tieredViews(w, role), tailFields: tail,
	})
}

// ScanUniform 核对全量脱敏视图（应当零明文，但排查能力也为零）。
func ScanUniform(w *World) LeakReport {
	vs := make([]map[string]string, len(w.Rows))
	for i, r := range w.Rows {
		vs[i] = r.UniformView()
	}
	return scanViews(scanOpts{scenario: "uniform_all", w: w, views: vs})
}

// ScanKeepFullIDsForCS 反事实：客服视图里把 order_id/tx_id 等
// 可逆标识按“保留原文”处理，其余仍分级掩码。用于量化尾四位决策的风险增量。
func ScanKeepFullIDsForCS(w *World) LeakReport {
	vs := make([]map[string]string, len(w.Rows))
	for i, r := range w.Rows {
		v := r.RenderMap(RoleCS)
		v["order_id"] = r.OrderID
		v["tx_id"] = r.TxID
		vs[i] = v
	}
	return scanViews(scanOpts{
		scenario: "cs_keep_full_ids", role: RoleCS, w: w, views: vs,
		tailFields: map[string]bool{"id_card": true, "bank_card": true},
	})
}

// ScanRawPlain 反事实：完全不脱敏（整改前），所有原始字段直接可见。
func ScanRawPlain(w *World) LeakReport {
	vs := make([]map[string]string, len(w.Rows))
	for i, r := range w.Rows {
		vs[i] = r.RawMap()
	}
	return scanViews(scanOpts{scenario: "raw_plain_before_remediation", w: w, views: vs})
}

// LeakAudit 汇总一次完整泄露核对的五个场景。
type LeakAudit struct {
	CS            LeakReport `json:"cs_tiered"`
	Auditor       LeakReport `json:"auditor_tiered"`
	Uniform       LeakReport `json:"uniform"`
	KeepFullIDsCS LeakReport `json:"cs_keep_full_ids_counterfactual"`
	RawPlain      LeakReport `json:"raw_plain_counterfactual"`
}

// RunLeakAudit 跑全部泄露核对场景。
func RunLeakAudit(w *World) LeakAudit {
	return LeakAudit{
		CS:            ScanTiered(w, RoleCS),
		Auditor:       ScanTiered(w, RoleAuditor),
		Uniform:       ScanUniform(w),
		KeepFullIDsCS: ScanKeepFullIDsForCS(w),
		RawPlain:      ScanRawPlain(w),
	}
}

// DistinctRawValues 统计某字段在世界中的不同原始值数量（风险面去重口径）。
func DistinctRawValues(w *World, field string) int {
	set := map[string]struct{}{}
	for _, r := range w.Rows {
		if v, ok := r.RawMap()[field]; ok && v != "" {
			set[v] = struct{}{}
		}
	}
	return len(set)
}
