// Package canary 实现灰度版本分流与粘性路由条件集。
//
// 两种分桶键对照验证（与 artifacts/canary_sim/simulate.py 逐字节同规则）：
//
//   - 内容哈希（旧链路）：键维度为 request_content，值是逐请求变化的内容指纹，
//     同一用户两次刷新的桶近似独立，相邻两次命中不同版本的概率为 2*p*(1-p)；
//   - 用户粘性（修复）：键维度为 uid（兜底 device_id / session_id），
//     同一身份永远映射同一版本。
//
// 分桶使用 FNV-1a 32 位哈希对 1000 取模，新版占用前 round(p*1000) 个桶。
package canary

import (
	"fmt"
	"hash/fnv"
	"math"
)

// Version 是灰度版本标识。
type Version string

const (
	// Old 是旧版本（权重 q=1-p）。
	Old Version = "old"
	// New 是新版本（权重 p）。
	New Version = "new"
)

// Salt 是分流哈希的固定盐；必须与 artifacts/canary_sim/simulate.py 的 SALT 一致。
const Salt = "gosvc-canary-v1"

// HashMod 是桶空间大小（千分位权重）。
const HashMod = 1000

// Dimension 是粘性路由可绑定的分流维度（身份键维度）。
type Dimension string

const (
	// DimUID 是登录用户稳定标识，粘性主维度。
	DimUID Dimension = "uid"
	// DimDevice 是设备标识，未登录时的兜底维度。
	DimDevice Dimension = "device_id"
	// DimSession 是会话标识，匿名会话内兜底维度。
	DimSession Dimension = "session_id"
	// DimContent 是旧链路的逐请求内容维度，仅用于复现跳变，不属于粘性维度集合。
	DimContent Dimension = "request_content"
)

// Splitter 按千分位权重把规范键映射到新旧版本。
type Splitter struct {
	newPermille int
}

// NewSplitter 用新版权重 p∈[0,1] 构造分桶器；p=0.1 即 1:9，p=0.5 即 5:5。
func NewSplitter(p float64) *Splitter {
	k := int(math.Round(p * HashMod))
	if k < 0 {
		k = 0
	}
	if k > HashMod {
		k = HashMod
	}
	return &Splitter{newPermille: k}
}

// NewPermille 返回新版占用的千分位桶数。
func (s *Splitter) NewPermille() int { return s.newPermille }

// HashKey 生成规范哈希输入：Salt|dimension|value。
// 跨语言实现（Python simulate.py 的 canonical_key）必须与此格式完全一致。
func HashKey(dim Dimension, value string) string {
	return fmt.Sprintf("%s|%s|%s", Salt, dim, value)
}

// FNV32 返回 key 的 FNV-1a 32 位哈希，等价于 Python 的 fnv1a32。
func FNV32(key string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return h.Sum32()
}

// Bucket 返回 FNV-1a32(key) % 1000。
func (s *Splitter) Bucket(key string) int {
	return int(FNV32(key) % HashMod)
}

// Assign 对 (dim, value) 求值，返回版本与桶号。
func (s *Splitter) Assign(dim Dimension, value string) (Version, int) {
	return s.AssignKey(HashKey(dim, value))
}

// AssignKey 对已构造的规范键求值。
func (s *Splitter) AssignKey(key string) (Version, int) {
	b := s.Bucket(key)
	if b < s.newPermille {
		return New, b
	}
	return Old, b
}

// Condition 是一条与分流维度一一对应的粘性路由条件。
type Condition struct {
	// Dimension 是该条件约束的分流维度。
	Dimension Dimension
	// Rule 是条件的文字化验收规则。
	Rule string
}

// Dimensions 返回粘性路由的分流维度集合 D；顺序即身份解析优先级。
func Dimensions() []Dimension {
	return []Dimension{DimUID, DimDevice, DimSession}
}

// Conditions 返回粘性路由条件集合 C。
//
// 约定（由 TestConditionCountEqualsDimensions 断言）：
//
//	len(Conditions()) == len(Dimensions())
//
// 即“粘性路由的条件数等于分流维度数”，每个身份维度恰好对应一条条件。
func Conditions() []Condition {
	return []Condition{
		{
			Dimension: DimUID,
			Rule: "哈希键必须绑定不可变登录态 uid（Salt|uid|<uid>）；同一 uid 在任意刷新、" +
				"任意请求内容下必须映射同一版本桶；禁止把请求内容指纹、nonce、请求号、时间戳纳入用户级键。",
		},
		{
			Dimension: DimDevice,
			Rule: "uid 缺失（未登录）时以稳定 device_id 为粘性键（Salt|device_id|<device>）；" +
				"设备与 uid 绑定后以 uid 为准，保证同一人登录前后、多设备归并同桶；设备标识不得逐请求轮换。",
		},
		{
			Dimension: DimSession,
			Rule: "uid 与 device_id 均缺失时才退到 session_id 键（Salt|session_id|<session>），" +
				"仅在会话生命周期内承诺粘性；session 键不得含逐请求字段；上层维度可用时不得使用下层键。",
		},
	}
}

// Identity 是一次请求可解析出的身份维度值；空串表示该维度不可用。
type Identity struct {
	UID     string
	Device  string
	Session string
}

// ResolveStickyKey 按 uid > device_id > session_id 的优先级选择粘性维度。
// 三者全空时 ok=false：调用方应把请求导向默认旧版（或拒绝灰度），
// 绝不允许回退到逐请求内容哈希，否则跳变问题复发。
func ResolveStickyKey(id Identity) (Dimension, string, bool) {
	switch {
	case id.UID != "":
		return DimUID, id.UID, true
	case id.Device != "":
		return DimDevice, id.Device, true
	case id.Session != "":
		return DimSession, id.Session, true
	default:
		return "", "", false
	}
}

// StickyAssign 是接线入口：解析身份键并完成版本分配。
// 身份维度全部缺失时返回 ok=false（Version 为 Old 占位），由调用方决定兜底策略。
func (s *Splitter) StickyAssign(id Identity) (version Version, dim Dimension, bucket int, ok bool) {
	dim, value, found := ResolveStickyKey(id)
	if !found {
		return Old, "", 0, false
	}
	v, b := s.Assign(dim, value)
	return v, dim, b, true
}
