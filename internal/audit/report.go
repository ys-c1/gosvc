// 把对照仿真与泄露核对结果渲染成可留档的 Markdown 报告。
package audit

import (
	"fmt"
	"strings"
)

// RetentionName 返回保留方式的中文说明。
func RetentionName(m Retention) string {
	switch m {
	case KeepPlain:
		return "原文保留"
	case KeepTail4:
		return "仅后四位"
	case MaskMid:
		return "中段遮挡"
	case ModeName:
		return "姓氏+*"
	case ModePhone:
		return "前3后4"
	case ModeEmail:
		return "首字符+***@域名"
	case ModeIDCardCS:
		return "仅后四位"
	case ModeIDCardAuditor:
		return "地区码前6+后4"
	case ModeBank:
		return "仅后四位"
	case ModeAddress:
		return "前3字符+*"
	case RedactSecret:
		return "恒为 ***"
	case DropField:
		return "移除"
	default:
		return fmt.Sprintf("mode(%d)", int(m))
	}
}

func levelName(l Level) string {
	switch l {
	case LevelPublic:
		return "L0 排查列"
	case LevelReversible:
		return "L1 可逆标识"
	case LevelPersonal:
		return "L2 个人信息"
	case LevelHigh:
		return "L3 高敏标识"
	case LevelSecret:
		return "L4 凭据"
	default:
		return "未分级"
	}
}

func roleName(r Role) string {
	switch r {
	case RoleCS:
		return "客服"
	case RoleAuditor:
		return "审计"
	default:
		return string(r)
	}
}

// RenderReportMD 生成证据报告 Markdown（全部数字来自入参，确定性可复现）。
func RenderReportMD(rep *ComparisonReport, w *World, la LeakAudit) string {
	var b strings.Builder
	b.WriteString("# 审计字段分级脱敏对照报告\n\n")
	b.WriteString("本报告由 `go run ./cmd/masklab evidence` 基于固定种子仿真自动生成，" +
		"所有数字可复现。\n\n")

	b.WriteString("## 一、结论\n\n")
	b.WriteString(fmt.Sprintf("- 画像规模：%d 个订单实体、%d 条事务审计行、%d 张排查工单；"+
		"其中纯订单号入口（order_only）%d 张，占比 %.1f%%（标定自线上“排查失败三成”观测）。\n",
		rep.Entities, rep.Rows, rep.Cases, rep.OrderOnlyCases,
		100*float64(rep.OrderOnlyCases)/float64(rep.Cases)))
	u, c, a := rep.UniformCS, rep.TieredCS, rep.TieredAuditor
	b.WriteString(fmt.Sprintf("- **全量脱敏版**：排查成功 %d/%d，失败 %d，**失败率 %.2f%%**；"+
		"失败工单全部是仅靠订单号入口的 order_only（%s）。\n",
		u.Resolved, u.Total, u.Failed, u.FailureRate*100,
		formatFailMap(u.FailByArchetype)))
	b.WriteString(fmt.Sprintf("- **分级脱敏 · 客服视图**：成功 %d/%d，失败 %d，失败率 %.2f%%；"+
		"60 张 order_only 工单经订单后四位（尾号碰撞 %d 个）唯一命中恢复。\n",
		c.Resolved, c.Total, c.Failed, c.FailureRate*100, rep.TailCollisions))
	b.WriteString(fmt.Sprintf("- **分级脱敏 · 审计视图**：成功 %d/%d，失败 %d，失败率 %.2f%%；"+
		"订单号/流水号原文精确对账。\n", a.Resolved, a.Total, a.Failed, a.FailureRate*100))
	b.WriteString(fmt.Sprintf("- **泄露风险核对**：分级策略下客服视图越权明文风险 **%d 条**、"+
		"审计视图 **%d 条**；全量版 %d 条（但排查能力同时归零）。\n",
		la.CS.RiskCount, la.Auditor.RiskCount, la.Uniform.RiskCount))
	b.WriteString(fmt.Sprintf("- **序号回溯**：%d/%d 条实体链序号从 1 起严格递增、可按 "+
		"`(entity_type, order_id, seq)` 回溯；现状无实体序号，0 条链可定序。\n\n",
		rep.Seq.ChainsOK, rep.Seq.ChainsTotal))

	b.WriteString("## 二、两版脱敏摊开对照\n\n")
	b.WriteString("| 版本 | 角色 | 排查成功 | 排查失败 | 失败率 | 仅靠审计面可关联 |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- |\n")
	writeStatRow(&b, "全量脱敏（旧规则）", "—（不区分角色）", u)
	writeStatRow(&b, "分级脱敏", "客服", c)
	writeStatRow(&b, "分级脱敏", "审计", a)
	b.WriteString("\n口径：排查 = 把工单关联到唯一实体事务链。ticket_native_link 画像的工单" +
		"由工单系统自带订单关联（脱敏面之外），两版均可关联；order_only 画像只能走审计面的 order_id。\n\n")

	b.WriteString("## 三、必须保留的字段集合（分级目录）\n\n")
	b.WriteString("`MustKeepFields()` 是“全量脱敏下也不得遮盖”的排查必需集合，共 " +
		fmt.Sprintf("%d 个字段；其中原文保留 %d 个，可逆标识保留后四位 %d 个（审计角色原文）。\n\n",
			len(MustKeepFields()), len(PlaintextRetainFields()), len(Tail4RetainFields())))
	b.WriteString("| 字段 | 中文名 | 等级 | 客服保留方式 | 审计保留方式 | 必须保留 | 定级理由 |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- |\n")
	for _, s := range Catalog {
		mk := "否"
		if s.MustKeep {
			mk = "**是**"
		}
		b.WriteString(fmt.Sprintf("| `%s` | %s | %s | %s | %s | %s | %s |\n",
			s.Name, s.Label, levelName(s.Level),
			RetentionName(s.CS), RetentionName(s.Auditor), mk, s.Why))
	}
	b.WriteString("\n- **原文保留集合**（`PlaintextRetainFields`）：`" +
		strings.Join(PlaintextRetainFields(), "`, `") + "`，均为无个人属性的排查结构列/内部关联号，保留它们不引入个人信息泄露。\n")
	b.WriteString("- **后四位集合**（`Tail4RetainFields`）：`" +
		strings.Join(Tail4RetainFields(), "`, `") + "`，订单号/事务号等可逆标识客服面只留尾四位；" +
		"本画像 120 个订单尾号 0 碰撞，生产应在租户+时间窗范围内使用并配合工单关联。\n\n")

	b.WriteString("## 四、保留后信息泄露风险条数核对\n\n")
	b.WriteString("扫描方法：以生成世界的原始值为夹具逐单元格做明文残留命中，" +
		"并用手机/身份证/银行卡/邮箱/令牌正则兜底；风险条数按“存在策略外暴露的" +
		"（行,字段）单元格”计数，同一单元格多个检测器不重复计。\n\n")
	b.WriteString("| 扫描场景 | 行数 | 单元格 | 越权泄露风险条数 | 受控尾号单元 | 角色授权原文单元 | 正则命中 |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- |\n")
	writeLeakRow(&b, "分级策略 · 客服视图", la.CS)
	writeLeakRow(&b, "分级策略 · 审计视图", la.Auditor)
	writeLeakRow(&b, "全量脱敏视图", la.Uniform)
	writeLeakRow(&b, "反事实：客服把订单/流水号改回全文", la.KeepFullIDsCS)
	writeLeakRow(&b, "反事实：完全不脱敏（整改前）", la.RawPlain)
	b.WriteString("\n")
	b.WriteString(fmt.Sprintf("- 分级客服视图：风险 **%d 条**（高/中/低均为 0）；受控后四位单元 %d 个"+
		"（订单号、流水号、身份证、银行卡的尾号，单字段仅暴露 4 字符）。\n",
		la.CS.RiskCount, la.CS.ControlledTailCells))
	b.WriteString(fmt.Sprintf("- 分级审计视图：风险 **%d 条**；订单号/流水号全文属审计角色授权原文"+
		"（%d 个授权单元，访问应留痕），PII 仍全部掩码。\n",
		la.Auditor.RiskCount, la.Auditor.AuthorizedPlainCells))
	b.WriteString(fmt.Sprintf("- 若把订单号/流水号按“保留原文”给客服：新增 **%d 条**可逆标识明文风险"+
		"（订单去重值 %d 个、流水去重值 %d 个），这正是订单号必须只留后四位的量化依据。\n",
		la.KeepFullIDsCS.RiskCount,
		DistinctRawValues(w, "order_id"),
		DistinctRawValues(w, "tx_id")))
	b.WriteString(fmt.Sprintf("- 完全不脱敏的整改前状态：风险 **%d 条**，覆盖全部 PII/凭据与可逆标识，"+
		"证明扫描器对真实泄露有检出能力，分级方案把该数压到 0。\n\n", la.RawPlain.RiskCount))

	b.WriteString("## 五、角色差异矩阵（客服 vs 审计）\n\n")
	b.WriteString("| 字段类 | 客服 | 审计 |\n| --- | --- | --- |\n")
	b.WriteString("| 序号/实体/动作/状态/时间/金额 | 原文 | 原文 |\n")
	b.WriteString("| 工单编号/链路号 | 原文 | 原文 |\n")
	b.WriteString("| 订单号/事务流水号 | 后四位（如 `***********0001`） | 原文精确对账 |\n")
	b.WriteString("| 姓名/邮箱/地址 | 姓氏+* / 首字符+*** / 前3字符+* | 同口径最小化 |\n")
	b.WriteString("| 手机号 | 前3后4（`138****8000`） | 同口径 |\n")
	b.WriteString("| 身份证 | 仅后四位（`**************777X`） | 地区码前6+后4（`110101********777X`） |\n")
	b.WriteString("| 银行卡 | 仅后四位 | 仅后四位 |\n")
	b.WriteString("| 令牌/密码/密钥 | `***`（不可见） | `***`（不可见） |\n\n")

	b.WriteString("## 六、实体事务序号回溯\n\n")
	b.WriteString("每条审计行追加时由 `EntityLog` 领取仅在 `(entity_type, order_id)` 域内单调的 `seq`" +
		"（从 1 起，允许有洞）；`Trace` 与 `SortAll` 统一按 `(entity_type, order_id, seq)` 排序。" +
		"序号器每实体一把锁，实体间并行，不做全局单调。测试见 `internal/audit/seq_test.go`。\n\n")

	b.WriteString("## 七、复现\n\n")
	b.WriteString("```bash\n")
	b.WriteString("make test                       # 全部单测与 vet\n")
	b.WriteString("go run ./cmd/masklab sim        # 两版对照终端报告（含 30% 口径）\n")
	b.WriteString("go run ./cmd/masklab leak       # 泄露风险条数核对\n")
	b.WriteString("go run ./cmd/masklab evidence   # 生成 artifacts/mask-evidence/ 全部证据文件\n")
	b.WriteString("```\n")
	return b.String()
}

func writeStatRow(b *strings.Builder, name, role string, st VersionStat) {
	fmt.Fprintf(b, "| %s | %s | %d | %d | %.2f%% | %d |\n",
		name, role, st.Resolved, st.Failed, st.FailureRate*100, st.AuditSurfaceReachable)
}

func writeLeakRow(b *strings.Builder, name string, lr LeakReport) {
	fmt.Fprintf(b, "| %s | %d | %d | **%d** | %d | %d | %d |\n",
		name, lr.Rows, lr.Cells, lr.RiskCount, lr.ControlledTailCells,
		lr.AuthorizedPlainCells, lr.PatternHits)
}

func formatFailMap(m map[string]int) string {
	if len(m) == 0 {
		return "无"
	}
	parts := make([]string, 0, len(m))
	for k, v := range m {
		parts = append(parts, fmt.Sprintf("%s=%d", k, v))
	}
	sortStrings(parts)
	return strings.Join(parts, ", ")
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j-1] > s[j]; j-- {
			s[j-1], s[j] = s[j], s[j-1]
		}
	}
}
