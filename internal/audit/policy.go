package audit

import (
	"fmt"
	"time"
)

// Kind 是审计记录的类型分级。保留期按 Kind 分别配置，
// 对应“普通操作日志不必留两年”的分级要求。
type Kind string

const (
	// KindSecurity 安全合规类：登录/鉴权、令牌、权限与角色变更、审计配置变更。
	KindSecurity Kind = "security"
	// KindFinancial 资金类：支付、退款、账务、结算等资金动作。
	KindFinancial Kind = "financial"
	// KindOperation 普通操作类：常规业务 CRUD、页面访问、普通任务等。
	KindOperation Kind = "operation"
)

// Day 是一天的时长，策略配置统一按天书写。
const Day = 24 * time.Hour

// ComplianceWindow 是合规查询范围：连续两年（730 天）。
// 保留期下限必须由它反推，而不是由存储成本反推。
const ComplianceWindow = 2 * 365 * Day

// 推荐保留区间（详见 docs/audit-retention.md）。
const (
	// CoreRetentionMin 受管类别（安全/资金）的合规硬下限：730 天。
	CoreRetentionMin = ComplianceWindow
	// CoreRetentionMax 受管类别推荐区间上沿：36 个月。
	CoreRetentionMax = 3 * 365 * Day
	// OpRetentionMin 普通操作日志推荐下沿：90 天（与现状在线窗口持平）。
	OpRetentionMin = 90 * Day
	// OpRetentionMax 普通操作日志推荐上沿：12 个月。
	OpRetentionMax = 365 * Day
	// OpRetentionDefault 普通操作日志默认总保留：6 个月。
	OpRetentionDefault = 180 * Day
)

// Tier 是单类记录的生命周期策略。时长均自记录的事件时间起算。
type Tier struct {
	Kind Kind
	// HotTTL 在线热存窗口：超过后由清扫任务迁入冷存储段，仍可时间范围检索。
	HotTTL time.Duration
	// Retention 可查总保留期（热存+冷存）。受管类别必须 >= ComplianceWindow。
	Retention time.Duration
	// ExportLead 到期前提前多久触发归档导出，保证“到期前能导出归档”。
	ExportLead time.Duration
	// Export 为 true 时，记录到期删除前必须成功导出归档；导出失败则禁止删除。
	Export bool
	// ArchiveKeep 导出归档包在记录到期之后的稳态保留时长；0 表示交给归档/法务策略长期保留。
	ArchiveKeep time.Duration
}

// Validate 校验单级策略。
func (t Tier) Validate() error {
	if t.Kind == "" {
		return fmt.Errorf("audit: tier 缺少 Kind")
	}
	if t.HotTTL <= 0 {
		return fmt.Errorf("audit: %s HotTTL 必须为正数，got %s", t.Kind, t.HotTTL)
	}
	if t.Retention < t.HotTTL {
		return fmt.Errorf("audit: %s Retention(%s) 小于 HotTTL(%s)", t.Kind, t.Retention, t.HotTTL)
	}
	if t.Export {
		if t.ExportLead <= 0 {
			return fmt.Errorf("audit: %s 开启导出时 ExportLead 必须为正", t.Kind)
		}
		if t.ExportLead > t.Retention {
			return fmt.Errorf("audit: %s ExportLead(%s) 大于 Retention(%s)", t.Kind, t.ExportLead, t.Retention)
		}
	}
	return nil
}

// PolicySet 是一组分级保留策略，Name 用于归档清单与核算表标识版本。
type PolicySet struct {
	Name  string
	Tiers map[Kind]Tier
}

// Validate 校验整套策略：三类记录都必须有配置且各自合法。
func (p PolicySet) Validate() error {
	if p.Name == "" {
		return fmt.Errorf("audit: PolicySet.Name 为空")
	}
	for _, k := range []Kind{KindSecurity, KindFinancial, KindOperation} {
		t, ok := p.Tiers[k]
		if !ok {
			return fmt.Errorf("audit: 策略缺少记录类型 %s", k)
		}
		if err := t.Validate(); err != nil {
			return err
		}
	}
	for k, t := range p.Tiers {
		if t.Kind != k {
			return fmt.Errorf("audit: tier 的 Kind=%s 与键 %s 不一致", t.Kind, k)
		}
	}
	return nil
}

// TierFor 取某类记录的策略；未知类型返回错误（不允许静默套用）。
func (p PolicySet) TierFor(k Kind) (Tier, error) {
	t, ok := p.Tiers[k]
	if !ok {
		return Tier{}, fmt.Errorf("audit: 未配置的记录类型 %q", k)
	}
	return t, nil
}

// CostDrivenPolicy 复刻事故现状（按存储成本定保留期）：
// 所有类型统一 90 天在线保留，到期硬删，不导出归档、无冷存。
func CostDrivenPolicy() PolicySet {
	hot := 90 * Day
	mk := func(k Kind) Tier {
		return Tier{Kind: k, HotTTL: hot, Retention: hot}
	}
	return PolicySet{
		Name: "cost-driven-90d-delete",
		Tiers: map[Kind]Tier{
			KindSecurity:  mk(KindSecurity),
			KindFinancial: mk(KindFinancial),
			KindOperation: mk(KindOperation),
		},
	}
}

// ComplianceTieredPolicy 是推荐的“按合规查询范围反推 + 按类型分级”版本：
//   - 安全/资金类（合规历史查询的主体）：热存 90 天，冷存可查到 36 个月，
//     到期前 7 天导出归档，归档包再保留 12 个月；
//   - 普通操作日志：热存 90 天，冷存/总保留 6 个月（区间 90~365 天可调），
//     同样到期前导出，归档包保留 12 个月兜底。
func ComplianceTieredPolicy() PolicySet {
	core := 3 * 365 * Day // 36 个月，落在 CoreRetentionMin..CoreRetentionMax 区间上沿
	recentHot := 90 * Day
	lead := 7 * Day
	archiveKeep := 365 * Day
	return PolicySet{
		Name: "compliance-tiered-v1",
		Tiers: map[Kind]Tier{
			KindSecurity: {
				Kind: KindSecurity, HotTTL: recentHot, Retention: core,
				Export: true, ExportLead: lead, ArchiveKeep: archiveKeep,
			},
			KindFinancial: {
				Kind: KindFinancial, HotTTL: recentHot, Retention: core,
				Export: true, ExportLead: lead, ArchiveKeep: archiveKeep,
			},
			KindOperation: {
				Kind: KindOperation, HotTTL: recentHot, Retention: OpRetentionDefault,
				Export: true, ExportLead: lead, ArchiveKeep: archiveKeep,
			},
		},
	}
}

// UniformCompliancePolicy 是对照版“一刀切按合规”：所有类型都保留满两年，
// 用于量化分级策略省下的存储成本。
func UniformCompliancePolicy() PolicySet {
	recentHot := 90 * Day
	lead := 7 * Day
	archiveKeep := 365 * Day
	mk := func(k Kind) Tier {
		return Tier{
			Kind: k, HotTTL: recentHot, Retention: ComplianceWindow,
			Export: true, ExportLead: lead, ArchiveKeep: archiveKeep,
		}
	}
	return PolicySet{
		Name: "uniform-compliance-24m",
		Tiers: map[Kind]Tier{
			KindSecurity:  mk(KindSecurity),
			KindFinancial: mk(KindFinancial),
			KindOperation: mk(KindOperation),
		},
	}
}
