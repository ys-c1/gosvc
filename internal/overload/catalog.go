// Package overload 是「过载分级与降级顺序」证据实验室。
//
// 它在进程内用确定性时间步进仿真复现题面的完整因果链：
//
//   - 不分级（flat）：所有能力域共用同一条数据库连接池（同一资源池），
//     过载时先被打穿的是共享下游 DB（连接耗尽 → 排队 → 等待超时 → 崩塌），
//     哪些接口报错只取决于流量与 DB 工作量，与接口的重要性标签无关；
//   - 分级（tiered）：按 tier 分配预算、按降级序整域摘除（集合 D_N）、
//     池内严格优先级调度，核心域在 3 倍过载下错误率≈0，代价是全部非核心域
//     被整体摘除（可用性为 0）；
//   - 降级顺序集合 D_N 是有序的能力域目录，|D_N| = 可独立降级的能力域数 N
//     （示例 N=6 与 N=20），每个过载程度对应一个前缀激活集 S_L。
//
// 所有随机数都来自按 (catalog, domain) 固定种子的 rand.Source，
// 因此 flat 与「交换重要性标签」对照实验在物理计数上逐域一致。
package overload

import (
	"fmt"
	"hash/fnv"
)

// Tier 是能力域的重要性分级。数值越小优先级越高（池调度与降级序都按它）。
type Tier int

const (
	TierCore      Tier = 0 // 核心：支付、下单、鉴权、余额
	TierImportant Tier = 1 // 重要：库存、订单查询、物流、价格、购物车、退款
	TierNonCore   Tier = 2 // 非核心：推荐、营销、画像、评论、榜单等
)

// String 返回英文机器名（写 JSON/监控标签用）。
func (t Tier) String() string {
	switch t {
	case TierCore:
		return "core"
	case TierImportant:
		return "important"
	default:
		return "noncore"
	}
}

// CN 返回中文分级名（报告用）。
func (t Tier) CN() string {
	switch t {
	case TierCore:
		return "核心"
	case TierImportant:
		return "重要"
	default:
		return "非核心"
	}
}

// Domain 是一个可独立降级的能力域：一组路由 + 固定的流量与 DB 工作量画像。
//
// DegradeOrder 即它在降级顺序集合 D_N 中的位置（0 = 最先被摘）；
// 目录切片本身就按 DegradeOrder 升序排列，D_N = (d_0, d_1, ..., d_{N-1})。
type Domain struct {
	ID           string  `json:"id"`             // 稳定标识，如 d5-pay / e17-pay
	Name         string  `json:"name"`           // 中文名
	Route        string  `json:"route"`          // 代表路由
	Tier         Tier    `json:"-"`              // 分级（序列化用 TierName）
	TierName     string  `json:"tier"`           // core/important/noncore
	TierCN       string  `json:"tier_cn"`        // 核心/重要/非核心
	DegradeOrder int     `json:"degrade_order"`  // 在 D_N 中的位置，0 最先降级
	Rate0        float64 `json:"rate0_qps"`      // 1× 过载程度下该域的标称到达 QPS
	HoldMS       float64 `json:"db_hold_ms"`     // 每请求平均占用 DB 连接的毫秒数（含查询）
	DBQueries    int     `json:"db_queries"`     // 每请求 DB 查询数（口径说明）
	Criticality  int     `json:"criticality"`    // 重要性秩：1=最不关键（最先摘），N=最关键（最后保护）= DegradeOrder+1
	Note         string  `json:"note,omitempty"` // 降级理由
}

// Work0 返回该域在 1× 下的 DB 工作量（ms 连接占用 / 秒）= rate0 * hold。
func (d *Domain) Work0() float64 { return d.Rate0 * d.HoldMS }

// TrafficShare 返回该域在目录总标称流量中的占比。
func (d *Domain) TrafficShare(totalRate float64) float64 {
	if totalRate <= 0 {
		return 0
	}
	return d.Rate0 / totalRate
}

// Catalog 是一组能力域及其降级顺序集合 D_N。
type Catalog struct {
	Key      string    `json:"key"`     // n6 / n20
	Name     string    `json:"name"`    // 中文名
	Size     int       `json:"size"`    // |D_N| = 能力域数
	Domains  []*Domain `json:"domains"` // 按降级序排列，长度 = Size
	TotalQPS float64   `json:"total_qps"`
	Work0    float64   `json:"work0_ms_per_s"` // 1× 总 DB 工作量
	SeedKey  string    `json:"-"`              // RNG 种子口径键（标签交换对照沿用原目录键）
}

// DomainByID 按 ID 找域。
func (c *Catalog) DomainByID(id string) *Domain {
	for _, d := range c.Domains {
		if d.ID == id {
			return d
		}
	}
	return nil
}

// TierDomains 返回某分级的域（保持降级序）。
func (c *Catalog) TierDomains(t Tier) []*Domain {
	var out []*Domain
	for _, d := range c.Domains {
		if d.Tier == t {
			out = append(out, d)
		}
	}
	return out
}

// SwapTierLabels 返回一个「仅交换重要性标签」的对照目录副本：
// 物理画像（ID/顺序/流量/DB 工作量）完全不变，只把两个域的 Tier 标签对调。
// 用于证明 flat 机制下结果与接口重要性无关。
func (c *Catalog) SwapTierLabels(idA, idB string) *Catalog {
	cp := &Catalog{Key: c.Key + "-swap", Name: c.Name + "（标签交换对照）", Size: c.Size, TotalQPS: c.TotalQPS, Work0: c.Work0, SeedKey: c.Key}
	for _, d := range c.Domains {
		nd := *d
		nd.Tier = d.Tier
		switch d.ID {
		case idA:
			nd.Tier = c.DomainByID(idB).Tier
		case idB:
			nd.Tier = c.DomainByID(idA).Tier
		}
		nd.TierName = nd.Tier.String()
		nd.TierCN = nd.Tier.CN()
		cp.Domains = append(cp.Domains, &nd)
	}
	return cp
}

// Config 是仿真与策略的全部常数（同时写入 catalog.json 供独立审计复算）。
type Config struct {
	TickMS              float64         `json:"tick_ms"`               // 时间步进 1ms
	DurationS           float64         `json:"duration_s"`            // 每个场景仿真时长
	TailS               float64         `json:"tail_s"`                // 收尾排空时长
	Seed                int64           `json:"seed"`                  // 全局随机种子基
	PoolConns           int             `json:"pool_conns"`            // 共享 DB 连接池大小 C
	WaitTimeoutMS       float64         `json:"wait_timeout_ms"`       // 等连接超时（请求截止）
	BudgetUtil          float64         `json:"budget_util"`           // 分级控制器保护预算利用率 B=util*C*1000
	ControlIntervalS    float64         `json:"control_interval_s"`    // 降级控制周期
	EWMAAlpha           float64         `json:"ewma_alpha"`            // 到达率 EWMA 系数
	RaiseConfirm        int             `json:"raise_confirm"`         // 连续候选一致才升 k（防抖动）
	DecreaseConfirm     int             `json:"decrease_confirm"`      // 连续候选一致才降 k
	CollapseQueue       int             `json:"collapse_queue"`        // 1s 内排队峰值崩塌阈值
	CollapseTimeoutRate float64         `json:"collapse_timeout_rate"` // 1s 超时率崩塌阈值
	CollapseHoldMult    float64         `json:"collapse_hold_mult"`    // 崩塌后服务时间膨胀倍数（锁/CPU 争用）
	CollapseFailProb    float64         `json:"collapse_fail_prob"`    // 崩塌期获取连接即快速失败的概率
	CollapseCooldownS   float64         `json:"collapse_cooldown_s"`   // 崩塌最小持续
	RecoverQueue        float64         `json:"recover_queue"`         // 恢复排队阈值
	RecoverTimeoutRate  float64         `json:"recover_timeout_rate"`  // 恢复超时率阈值
	HoldJitter          float64         `json:"hold_jitter"`           // 服务时间 ±比例抖动
	BucketBurstS        float64         `json:"bucket_burst_s"`        // 令牌桶突发容量（=配额速率×秒数）
	TierQuotaMult       map[int]float64 `json:"tier_quota_mult"`       // tier -> 域令牌桶速率 = mult*Rate0
	QuotaDemoMult       map[int]float64 `json:"quota_demo_mult"`       // 仅限流对照实验的配额倍数
	Levels              []float64       `json:"levels"`                // 题面四组过载程度
	SweepLevels         []float64       `json:"sweep_levels"`          // 核心拖垮程度细扫
}

// DefaultConfig 返回题面口径的默认参数。
func DefaultConfig() *Config {
	return &Config{
		TickMS:              1,
		DurationS:           20,
		TailS:               1,
		Seed:                20261206,
		PoolConns:           40,
		WaitTimeoutMS:       200,
		BudgetUtil:          0.66, // B = 0.66*40*1000 = 26400 ms·连接/s
		ControlIntervalS:    0.2,  // 200ms 一个控制周期，保证在 DB 崩塌前完成摘域
		EWMAAlpha:           0.6,
		RaiseConfirm:        1,    // 升档立即生效（过载保护优先）
		DecreaseConfirm:     3,    // 降档需连续 3 周期确认（约 0.6s 滞回）
		BucketBurstS:        0.25, // 域令牌桶突发容量 = 配额速率 × 0.25s
		CollapseQueue:       160,
		CollapseTimeoutRate: 0.25, // 1s 超时率崩塌阈值
		CollapseHoldMult:    3.0,  // 崩塌后服务时间膨胀倍数（锁/CPU 争用）
		CollapseFailProb:    0.35, // 崩塌期获取连接即快速失败的概率
		CollapseCooldownS:   1.0,  // 崩塌最小持续
		RecoverQueue:        24,   // 恢复时当前排队阈值
		RecoverTimeoutRate:  0.05, // 恢复超时率阈值
		HoldJitter:          0.15, // 服务时间 ±比例抖动
		TierQuotaMult: map[int]float64{
			int(TierCore):      4.0, // 核心配额 4× 标称，覆盖 3× 冲击且留余量
			int(TierImportant): 3.0,
			int(TierNonCore):   2.0,
		},
		QuotaDemoMult: map[int]float64{
			int(TierCore):      3.0, // 纯按级限流演示：核心配额恰好 3×
			int(TierImportant): 1.5,
			int(TierNonCore):   1.0,
		},
		Levels:      []float64{1.0, 1.5, 2.0, 3.0},
		SweepLevels: []float64{1.0, 1.25, 1.5, 1.75, 2.0, 2.25, 2.5, 3.0, 3.5},
	}
}

// BudgetB 返回分级控制器的 DB 工作量保护预算（ms/s）。
func (c *Config) BudgetB() float64 { return c.BudgetUtil * float64(c.PoolConns) * 1000 }

// seedFor 由目录键与域 ID 派生稳定种子，保证对照实验 RNG 流一致。
func seedFor(base int64, catalogKey, domainID string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(catalogKey + "|" + domainID))
	return base + int64(h.Sum64()%1_000_000_000)
}

// buildCatalog 把有序域规格装成 Catalog，并回填秩与占比口径。
func buildCatalog(key, name string, specs []struct {
	id, cn, route string
	tier          Tier
	rate, hold    float64
	queries       int
	note          string
}) *Catalog {
	c := &Catalog{Key: key, Name: name}
	total := 0.0
	w0 := 0.0
	for i, s := range specs {
		d := &Domain{
			ID: s.id, Name: s.cn, Route: s.route, Tier: s.tier,
			TierName: s.tier.String(), TierCN: s.tier.CN(),
			DegradeOrder: i, Rate0: s.rate, HoldMS: s.hold,
			DBQueries: s.queries, Criticality: i + 1, Note: s.note,
		}
		c.Domains = append(c.Domains, d)
		total += s.rate
		w0 += d.Work0()
	}
	c.Size = len(c.Domains)
	c.TotalQPS = total
	c.Work0 = w0
	return c
}

type spec = struct {
	id, cn, route string
	tier          Tier
	rate, hold    float64
	queries       int
	note          string
}

// CatalogN6 返回示例一：6 个可独立降级能力域（2 核心 / 2 重要 / 2 非核心）。
// 降级序刻意让「流量最大、DB 工作量最重」的推荐流排在最前被摘，
// 而支付虽是核心却流量小——用于暴露无分级时失败与重要性无关。
func CatalogN6() *Catalog {
	specs := []spec{
		{"d0-rec", "推荐信息流", "GET /rec/feed", TierNonCore, 560, 18, 3, "非核心且 DB 工作量最大，最先降级"},
		{"d1-mkt", "营销券包", "POST /mkt/coupon", TierNonCore, 240, 14, 2, "活动弹性流量，可整体关闭"},
		{"d2-profile", "画像标签", "GET /profile/tags", TierNonCore, 200, 12, 2, "离线画像可改走缓存/兜底"},
		{"d3-inv", "库存查询", "GET /inventory/:sku", TierImportant, 360, 8, 1, "履约相关，限流但不轻易摘"},
		{"d4-ordq", "订单查询", "GET /orders/:id", TierImportant, 340, 7, 1, "用户高频只读，保留"},
		{"d5-pay", "下单支付", "POST /orders/:id/pay", TierCore, 300, 10, 2, "资金关键路径，最后保护"},
	}
	return buildCatalog("n6", "六能力域示例", specs)
}

// CatalogN20 返回示例二：20 个可独立降级能力域（10 非核心 / 6 重要 / 4 核心）。
func CatalogN20() *Catalog {
	specs := []spec{
		{"e01-rec", "推荐流", "GET /rec/feed", TierNonCore, 220, 18, 3, "重查询推荐，首个摘除"},
		{"e02-ad", "广告填充", "GET /ad/fill", TierNonCore, 90, 10, 1, "广告可停投"},
		{"e03-coupon", "优惠券", "POST /coupon/claim", TierNonCore, 100, 14, 2, "营销弹性"},
		{"e04-profile", "画像标签", "GET /profile/tags", TierNonCore, 80, 10, 2, "可走缓存"},
		{"e05-comment", "评论点赞", "POST /comment/like", TierNonCore, 120, 6, 1, "互动非交易"},
		{"e06-hotrank", "热搜榜单", "GET /rank/hot", TierNonCore, 70, 9, 1, "可静态化"},
		{"e07-similar", "相似商品", "GET /item/similar", TierNonCore, 90, 15, 2, "推荐同族，可降级"},
		{"e08-notify", "消息推送", "POST /notify/send", TierNonCore, 60, 5, 1, "推送可延迟"},
		{"e09-history", "浏览历史", "GET /history", TierNonCore, 70, 7, 1, "可本地缓存"},
		{"e10-activity", "活动页", "GET /activity/:id", TierNonCore, 100, 13, 2, "活动结束即关"},
		{"e11-inv", "库存查询", "GET /inventory/:sku", TierImportant, 180, 8, 1, "履约只读"},
		{"e12-ordq", "订单查询", "GET /orders/:id", TierImportant, 170, 7, 1, "高频只读"},
		{"e13-logistics", "物流轨迹", "GET /logistics/:id", TierImportant, 120, 9, 1, "可异步刷新"},
		{"e14-price", "价格查询", "GET /price/:sku", TierImportant, 110, 6, 1, "价格缓存兜底"},
		{"e15-cart", "购物车", "GET /cart", TierImportant, 80, 8, 1, "交易前置"},
		{"e16-refundq", "退款进度", "GET /refund/:id", TierImportant, 40, 10, 1, "低频售后"},
		{"e17-pay", "支付", "POST /orders/:id/pay", TierCore, 120, 10, 2, "资金关键路径"},
		{"e18-ordercreate", "下单", "POST /orders", TierCore, 90, 12, 2, "交易入口"},
		{"e19-auth", "登录鉴权", "POST /auth/login", TierCore, 60, 4, 1, "所有请求前置"},
		{"e20-balance", "账户余额", "GET /account/balance", TierCore, 30, 8, 1, "资金只读"},
	}
	return buildCatalog("n20", "二十能力域示例", specs)
}

// PlannedK 是开环降级计划：给定过载倍数 L 与保护预算 B，
// 返回最小前缀长度 k，使摘除 D_N[0:k] 后剩余域的期望 DB 工作量 ≤ B。
// 这正是「降级顺序集合在某过载程度下的激活前缀」的定义式。
func PlannedK(c *Catalog, L, B float64) int {
	remain := c.Work0 * L // 全部域在 L 下的工作量
	k := 0
	for i, d := range c.Domains {
		if remain <= B+1e-9 {
			return k
		}
		remain -= L * d.Work0() // 摘除第 i 个域（前缀扩展）
		k = i + 1
	}
	return k
}

// PlannedSet 返回某过载程度下应激活的摘除集合（域 ID 有序列表）。
func PlannedSet(c *Catalog, L, B float64) []string {
	k := PlannedK(c, L, B)
	out := make([]string, 0, k)
	for i := 0; i < k; i++ {
		out = append(out, c.Domains[i].ID)
	}
	return out
}

// LevelLabel 把过载倍数格式化成稳定的场景/键标签。
func LevelLabel(L float64) string {
	return fmt.Sprintf("%g", L)
}
