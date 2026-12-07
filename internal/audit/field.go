// 字段分级脱敏：敏感等级、保留方式与角色视图。
//
// 旧规则对审计字段“一刀切全量打星”，排查时连订单号、事务流水号都看不到，
// 工单只能猜。本文件把每个审计字段显式登记到分级目录 Catalog：
//
//   - L0 排查列：无个人属性（序号、动作、状态、时间、金额），原文保留；
//   - L1 可逆业务标识：订单号、事务号、链路号、工单号等，排查必需，
//     客服面只保留后四位，审计面可原文用于精确对账；
//   - L2 一般个人信息：姓名、邮箱、地址，按类型做分段掩码，不留原文；
//   - L3 高敏个人标识：手机号、身份证、银行卡，强掩码，身份证按角色
//     保留不同粒度（客服仅尾四位，审计保留地区码+尾四位）；
//   - L4 凭据密钥：token/password/secret，任何角色都只落 ***，不参与展示。
//
// 未登记字段在角色视图里按通用中段掩码兜底（fail-closed），
// 新字段必须先在 Catalog 登记等级与保留方式，不允许裸奔。
package audit

import (
	"strings"
)

// Level 是字段的敏感等级，数字越大越敏感。
type Level int

const (
	LevelPublic     Level = 0 // L0 非个人属性、排查必需的结构列
	LevelReversible Level = 1 // L1 可逆业务标识（订单号/流水号等）
	LevelPersonal   Level = 2 // L2 一般个人信息（姓名/邮箱/地址）
	LevelHigh       Level = 3 // L3 高敏个人标识（手机/身份证/银行卡）
	LevelSecret     Level = 4 // L4 凭据与密钥
)

// Role 是审计数据的查看角色。客服与审计的可见集不同。
type Role string

const (
	// RoleCS 客服：面向工单排查的最小化视图，可逆标识只给后四位。
	RoleCS Role = "customer_service"
	// RoleAuditor 审计：面向对账/取证的视图，L1 业务标识给原文，
	// L3 身份证给地区码+尾四位；访问本身应留审计痕。
	RoleAuditor Role = "auditor"
)

// ValidRole 报告角色是否在目录内。
func ValidRole(r Role) bool { return r == RoleCS || r == RoleAuditor }

// Retention 是单字段的保留/掩码方式。
type Retention int

const (
	KeepPlain         Retention = iota // 原文保留
	KeepTail4                          // 仅保留后四位，其余以星号等长替换
	MaskMid                            // 通用中段遮挡（沿用 Mask：首尾各留 2 位）
	ModeName                           // 姓名：保留首字符（姓），其余打星
	ModePhone                          // 手机号：前 3 + **** + 后 4
	ModeEmail                          // 邮箱：本地段首字符 + *** + 域名
	ModeIDCardCS                       // 身份证（客服）：仅保留后四位
	ModeIDCardAuditor                  // 身份证（审计）：前 6 位地区码 + 星号 + 后 4 位
	ModeBank                           // 银行卡：仅保留后四位（PCI 常用口径）
	ModeAddress                        // 地址：保留前 3 个字符（约到市），其余打星
	RedactSecret                       // 凭据：恒为 ***
	DropField                          // 直接从视图移除
)

// FieldSpec 是一个审计字段的分级登记项。
type FieldSpec struct {
	Name     string    // 字段名（与审计行/JSON 键一致）
	Label    string    // 中文名
	Level    Level     // 敏感等级
	CS       Retention // 客服视图保留方式
	Auditor  Retention // 审计视图保留方式
	MustKeep bool      // 是否属于“全量脱敏下也不得遮盖”的排查必需集合
	Why      string    // 定级与保留理由
}

// RetentionFor 返回某角色下该字段的保留方式；未知角色按最严格的客服口径。
func (s FieldSpec) RetentionFor(r Role) Retention {
	if r == RoleAuditor {
		return s.Auditor
	}
	return s.CS
}

// Catalog 是审计字段的分级目录，也是字段集合的唯一事实来源。
var Catalog = []FieldSpec{
	// ---- L0 排查结构列：原文保留，构成回溯骨架 ----
	{Name: "event_id", Label: "事件号", Level: LevelPublic, CS: KeepPlain, Auditor: KeepPlain, MustKeep: true,
		Why: "全局唯一事件号，幂等去重与对账，不含个人属性"},
	{Name: "entity_type", Label: "实体类型", Level: LevelPublic, CS: KeepPlain, Auditor: KeepPlain, MustKeep: true,
		Why: "序号单调域的一部分（order/...），定序必备"},
	{Name: "seq", Label: "实体序号", Level: LevelPublic, CS: KeepPlain, Auditor: KeepPlain, MustKeep: true,
		Why: "同一实体内严格单调的主排序键，回溯先后全靠它"},
	{Name: "occurred_at", Label: "发生时间", Level: LevelPublic, CS: KeepPlain, Auditor: KeepPlain, MustKeep: true,
		Why: "辅助时间线；同分辨率打平时不能单独定序"},
	{Name: "actor", Label: "操作人", Level: LevelPublic, CS: KeepPlain, Auditor: KeepPlain, MustKeep: true,
		Why: "员工/系统账号标识，排查“谁操作的”必需"},
	{Name: "action", Label: "动作", Level: LevelPublic, CS: KeepPlain, Auditor: KeepPlain, MustKeep: true,
		Why: "create/pay/refund 等动作类型，排查主线"},
	{Name: "status", Label: "状态", Level: LevelPublic, CS: KeepPlain, Auditor: KeepPlain, MustKeep: true,
		Why: "success/failed，定位失败事务的直接依据"},
	{Name: "amount", Label: "金额", Level: LevelPublic, CS: KeepPlain, Auditor: KeepPlain, MustKeep: true,
		Why: "纠纷核对的业务度量，非个人敏感属性"},

	// ---- L1 可逆业务标识：排查入口，按角色决定全文/后四位 ----
	{Name: "ticket_id", Label: "工单编号", Level: LevelReversible, CS: KeepPlain, Auditor: KeepPlain, MustKeep: true,
		Why: "工单系统主键，客服排查的直接入口，与客户无关的内部编号"},
	{Name: "trace_id", Label: "链路号", Level: LevelReversible, CS: KeepPlain, Auditor: KeepPlain, MustKeep: true,
		Why: "跨服务事务日志关联键，查日志必备"},
	{Name: "order_id", Label: "订单号", Level: LevelReversible, CS: KeepTail4, Auditor: KeepPlain, MustKeep: true,
		Why: "可逆标识：客服只需尾四位与客户核对；审计对账需全文精确连接"},
	{Name: "tx_id", Label: "事务流水号", Level: LevelReversible, CS: KeepTail4, Auditor: KeepPlain, MustKeep: true,
		Why: "事务日志主键，与订单号同级的可逆标识，客服面保留后四位"},
	{Name: "target", Label: "审计目标", Level: LevelReversible, CS: KeepTail4, Auditor: KeepPlain, MustKeep: true,
		Why: "旧 Event.Target 字段，通常承载订单/对象标识，按可逆标识处理"},

	// ---- L2 一般个人信息：分段掩码，不留原文 ----
	{Name: "name", Label: "姓名", Level: LevelPersonal, CS: ModeName, Auditor: ModeName, MustKeep: false,
		Why: "个人属性但排查价值低，保留姓氏即可核对身份"},
	{Name: "email", Label: "邮箱", Level: LevelPersonal, CS: ModeEmail, Auditor: ModeEmail, MustKeep: false,
		Why: "个人联系方式，掩码后仍可识别域名与首字符"},
	{Name: "address", Label: "地址", Level: LevelPersonal, CS: ModeAddress, Auditor: ModeAddress, MustKeep: false,
		Why: "详细住址高敏，保留到市级粗粒度即可"},

	// ---- L3 高敏个人标识：强掩码 ----
	{Name: "phone", Label: "手机号", Level: LevelHigh, CS: ModePhone, Auditor: ModePhone, MustKeep: false,
		Why: "直接联系方式，前3后4掩码可核对又不全露"},
	{Name: "id_card", Label: "身份证号", Level: LevelHigh, CS: ModeIDCardCS, Auditor: ModeIDCardAuditor, MustKeep: false,
		Why: "最高敏个人标识；客服仅见尾四位，审计保留地区码+尾四位用于跨表对账"},
	{Name: "bank_card", Label: "银行卡号", Level: LevelHigh, CS: ModeBank, Auditor: ModeBank, MustKeep: false,
		Why: "支付凭据类标识，统一仅保留后四位（PCI 口径）"},

	// ---- L4 凭据：任何角色都不留 ----
	{Name: "token", Label: "令牌", Level: LevelSecret, CS: RedactSecret, Auditor: RedactSecret, MustKeep: false,
		Why: "会话/访问令牌，泄露即账户失守，必须恒遮"},
	{Name: "password", Label: "密码", Level: LevelSecret, CS: RedactSecret, Auditor: RedactSecret, MustKeep: false,
		Why: "口令任何情况下不得出现在审计视图"},
	{Name: "secret", Label: "密钥", Level: LevelSecret, CS: RedactSecret, Auditor: RedactSecret, MustKeep: false,
		Why: "签名/加密密钥，禁止落审计明文"},
}

// catalogIndex 是字段名 → 登记项的索引。
var catalogIndex = func() map[string]FieldSpec {
	m := make(map[string]FieldSpec, len(Catalog))
	for _, s := range Catalog {
		m[s.Name] = s
	}
	return m
}()

// Spec 返回字段登记项；未登记返回 (零值, false)。
func Spec(name string) (FieldSpec, bool) { s, ok := catalogIndex[name]; return s, ok }

// MustKeepFields 返回“分级脱敏下必须保留（不得被全量遮盖）”的字段名集合，
// 顺序与 Catalog 一致。这是任务要求的保留字段集合的权威声明。
func MustKeepFields() []string {
	var out []string
	for _, s := range Catalog {
		if s.MustKeep {
			out = append(out, s.Name)
		}
	}
	return out
}

// PlaintextRetainFields 返回对客服也必须原文保留的字段（L0 排查列 + 内部关联号）。
func PlaintextRetainFields() []string {
	var out []string
	for _, s := range Catalog {
		if s.MustKeep && s.CS == KeepPlain {
			out = append(out, s.Name)
		}
	}
	return out
}

// Tail4RetainFields 返回“可逆标识”字段：客服面只保留后四位
// （审计面在 Catalog 中另给 KeepPlain）。
func Tail4RetainFields() []string {
	var out []string
	for _, s := range Catalog {
		if s.CS == KeepTail4 {
			out = append(out, s.Name)
		}
	}
	return out
}

// Tail4 保留字符串最后 4 个字符（按 rune 计数），前面的字符以等长星号替换；
// 长度不足 4 时整体打星。订单号、流水号等可逆标识统一走这里。
func Tail4(v string) string {
	rs := []rune(v)
	n := len(rs)
	if n == 0 {
		return ""
	}
	if n <= 4 {
		return strings.Repeat("*", n)
	}
	return strings.Repeat("*", n-4) + string(rs[n-4:])
}

// MaskName 姓名掩码：保留首字符（通常是姓），其余替换为星号。
func MaskName(v string) string {
	rs := []rune(v)
	if len(rs) == 0 {
		return ""
	}
	if len(rs) == 1 {
		return string(rs[0]) + "*"
	}
	return string(rs[0]) + strings.Repeat("*", len(rs)-1)
}

// MaskPhone 手机号掩码：保留前 3 位与后 4 位，中间 4 位固定星号；
// 非 11 位的异常值回退到通用 Mask。
func MaskPhone(v string) string {
	rs := []rune(v)
	if len(rs) == 11 {
		return string(rs[:3]) + "****" + string(rs[7:])
	}
	return Mask(v)
}

// MaskEmail 邮箱掩码：本地段保留首字符，其余以 *** 替代，域名原样保留。
func MaskEmail(v string) string {
	at := strings.IndexByte(v, '@')
	if at <= 0 {
		return Mask(v)
	}
	local, domain := v[:at], v[at:]
	lr := []rune(local)
	head := string(lr[0])
	if len(lr) > 1 {
		return head + "***" + domain
	}
	return head + "***" + domain
}

// MaskIDCardCS 身份证客服视图：仅保留后 4 位，其余全部打星。
func MaskIDCardCS(v string) string {
	rs := []rune(v)
	if len(rs) <= 4 {
		return strings.Repeat("*", len(rs))
	}
	return strings.Repeat("*", len(rs)-4) + string(rs[len(rs)-4:])
}

// MaskIDCardAuditor 身份证审计视图：保留前 6 位地区码与后 4 位，
// 中间 8 位（出生日期+顺序段前部）打星，保持 18 位外形。
func MaskIDCardAuditor(v string) string {
	rs := []rune(v)
	if len(rs) != 18 {
		return Mask(v)
	}
	return string(rs[:6]) + strings.Repeat("*", 8) + string(rs[14:])
}

// MaskBankCard 银行卡掩码：仅保留后 4 位。
func MaskBankCard(v string) string { return MaskIDCardCS(v) }

// MaskAddress 地址掩码：保留前 3 个字符（约到省/市），其余打星。
func MaskAddress(v string) string {
	rs := []rune(v)
	if len(rs) <= 3 {
		return strings.Repeat("*", len(rs))
	}
	return string(rs[:3]) + strings.Repeat("*", len(rs)-3)
}

// ApplyRetention 按保留方式变换单个值。
func ApplyRetention(v string, mode Retention) string {
	switch mode {
	case KeepPlain:
		return v
	case KeepTail4:
		return Tail4(v)
	case MaskMid:
		return Mask(v)
	case ModeName:
		return MaskName(v)
	case ModePhone:
		return MaskPhone(v)
	case ModeEmail:
		return MaskEmail(v)
	case ModeIDCardCS:
		return MaskIDCardCS(v)
	case ModeIDCardAuditor:
		return MaskIDCardAuditor(v)
	case ModeBank:
		return MaskBankCard(v)
	case ModeAddress:
		return MaskAddress(v)
	case RedactSecret:
		return "***"
	case DropField:
		return ""
	default:
		return Mask(v)
	}
}

// RedactMap 对一张字段表按角色做分级脱敏，返回新 map（不改输入）。
// 已登记字段按 Catalog 的角色策略处理；未登记字段 fail-closed 走通用 Mask；
// DropField 的键直接删除。
func RedactMap(in map[string]string, role Role) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		spec, ok := catalogIndex[k]
		if !ok {
			out[k] = Mask(v)
			continue
		}
		mode := spec.RetentionFor(role)
		if mode == DropField {
			continue
		}
		out[k] = ApplyRetention(v, mode)
	}
	return out
}

// UniformRedact 是“全量脱敏版”的规则：不管字段等级与角色，所有值一律 ***。
// 它复现旧规则“一刀切”的效果：排查键与 PII 同时被摧毁。
func UniformRedact(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		if v == "" {
			out[k] = ""
			continue
		}
		out[k] = "***"
	}
	return out
}

// RedactEvent 把分级角色视图套到既有 Event 类型上，返回新事件。
// Event 的结构化字段 Actor/Action 为 L0 原文；Target 按目录中 target
// 的角色策略处理；Extra 全量走 RedactMap。
func RedactEvent(e Event, role Role) Event {
	cp := Event{Actor: e.Actor, Action: e.Action, Target: e.Target, Extra: map[string]string{}}
	if spec, ok := catalogIndex["target"]; ok {
		cp.Target = ApplyRetention(e.Target, spec.RetentionFor(role))
	} else {
		cp.Target = Mask(e.Target)
	}
	for k, v := range RedactMap(e.Extra, role) {
		cp.Extra[k] = v
	}
	return cp
}
