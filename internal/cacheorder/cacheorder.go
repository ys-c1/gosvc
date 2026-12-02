// Package cacheorder 用确定性离散事件模拟（DES）回答缓存与数据库双写顺序问题：
//
//   - 四组可行做法 = 四种“写顺序 × 可回填触发点”的组合（见 Groups）；
//   - 虚拟时钟单位为毫秒，缓存 TTL 固定 60_000ms（一分钟）；
//   - 引擎是单线程事件堆，同时间戳按入队序号 FIFO，配合固定种子可完整复现交织；
//   - 台账分两层：omniscient 地面真相的不一致片段（Episode）与周期对账器写出的
//     对账记录（ReconRecord），二者通过 EpisodeID 关联，用于条数/覆盖率/占比偏差比对。
package cacheorder

import (
	"fmt"
	"math/rand"
)

// Key 是实验中唯一的热点键。所有并发竞争都发生在同一个键上，
// 这样并发度 C（读客户端数）的影响不被键数稀释。
const Key = "hot:item:42"

// TTLMS 是题目给定的缓存存活时间：一分钟（虚拟毫秒）。
const TTLMS int64 = 60_000

// 不一致成因标签。
const (
	CauseOrderGap   = "order_gap"        // 写库已提交、缓存侧步骤尚未完成的顺序内窗口
	CauseStaleFill  = "stale_backfill"   // 慢读用旧快照回填，覆盖了新值（经典竞争毒化）
	CauseOpFailure  = "cache_op_failure" // 缓存变更失败且无重试/未修复
	CauseTTL        = "ttl_expiry"       // 占位：TTL 到期被动失效（本模型中到期即视为缺失）
	CauseSerialized = "serialized"       // 串行化模式（不应出现）
)

// GroupID 标识四组顺序做法。
type GroupID string

const (
	// G1 先删缓存再写库；一致性依赖读未命中回填（τ1）。
	G1DeleteThenDB GroupID = "G1_DEL_THEN_DB__READ_BACKFILL"
	// G2 先写库再删缓存，删除失败按指数退避重试（τ3）。
	G2DBThenDeleteRetry GroupID = "G2_DB_THEN_DEL__DELETE_RETRY"
	// G3 先写库再把新值写回缓存（PUT 回填，τ2）。
	G3DBThenSet GroupID = "G3_DB_THEN_SET__WRITE_BACKFILL"
	// G4 先写库再删缓存，由周期对账扫描比对并回填（τ4）。
	G4DBThenDeleteRecon GroupID = "G4_DB_THEN_DEL__PERIODIC_RECONCILE"
)

// TriggerPoint 是“可回填触发点”。集合 T 恰有 4 个元素，
// 与可行做法集合 ℱ 的四组一一对应：|ℱ| = |T| = 4。
type TriggerPoint struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// TriggerPoints 列出系统数据路径上全部主动回填/修复触发点。
var TriggerPoints = []TriggerPoint{
	{ID: "tau1_read_miss", Name: "读未命中回填", Description: "读路径 cache miss 时读库并 SET 回缓存（Cache-Aside 固有）"},
	{ID: "tau2_write_put", Name: "写后回填", Description: "写库提交后由写路径直接把新版本 PUT 进缓存"},
	{ID: "tau3_delete_retry", Name: "失效重试", Description: "缓存删除失败后本地重试 / MQ / 订阅 binlog 重复失效"},
	{ID: "tau4_periodic_reconcile", Name: "周期对账回填", Description: "定时扫描比对缓存与库版本，发现差异即删除或回填"},
}

// GroupDef 描述一组“顺序 + 做法 + 回填触发点”。
type GroupDef struct {
	ID        GroupID `json:"id"`
	Code      string  `json:"code"`
	Name      string  `json:"name"`
	Order     string  `json:"order"`    // 时间先后顺序（人类可读）
	Practice  string  `json:"practice"` // 做法说明
	TriggerID string  `json:"trigger_id"`
	Trigger   string  `json:"trigger"` // 触发点名称
	Repair    string  `json:"repair"`  // 修复路径与残余风险
}

// Groups 是可行做法集合 ℱ，元素个数等于可回填触发点数 4。
var Groups = []GroupDef{
	{
		ID:        G1DeleteThenDB,
		Code:      "G1",
		Name:      "先删缓存 → 再写库（读回填）",
		Order:     "C.DEL(k) ──► D.WRITE(v')",
		Practice:  "更新前先删除缓存；随后写数据库；缓存不主动写，靠后续读未命中从库回填",
		TriggerID: "tau1_read_miss",
		Trigger:   "τ1 读未命中回填",
		Repair:    "删除失败即中止本次更新（fail-fast，不计库写）；结构竞争窗口无法靠 τ1 自身消除，毒化片段靠下一次更新的删除或对账兜底",
	},
	{
		ID:        G2DBThenDeleteRetry,
		Code:      "G2",
		Name:      "先写库 → 再删缓存（带重试）",
		Order:     "D.WRITE(v') ──► C.DEL(k) ──►(失败) 退避重试",
		Practice:  "先提交数据库，再删除缓存（Cache-Aside 推荐顺序）；删除失败按 2/4/8/16/32ms 退避最多 5 次",
		TriggerID: "tau3_delete_retry",
		Trigger:   "τ3 失效重试",
		Repair:    "重试把“删除失败”窗口压到毫秒级；重试耗尽仍残留则由公共对账器（τ4 审计兜底）与 TTL 收口；生产对应 MQ/binlog 重试",
	},
	{
		ID:        G3DBThenSet,
		Code:      "G3",
		Name:      "先写库 → 再写缓存（PUT 新值）",
		Order:     "D.WRITE(v') ──► C.SET(k, v')",
		Practice:  "数据库提交后直接把新版本写入缓存（写穿式更新缓存，而非删除）；单次 SET，失败不重试",
		TriggerID: "tau2_write_put",
		Trigger:   "τ2 写后回填",
		Repair:    "写路径自身即回填点；但 SET 与 DB 提交非原子，且多写者并发时两次 SET 可能相对 DB 提交序倒置，失败残留靠对账/TTL",
	},
	{
		ID:        G4DBThenDeleteRecon,
		Code:      "G4",
		Name:      "先写库 → 再删缓存（周期对账兜底）",
		Order:     "D.WRITE(v') ──► C.DEL(k)；每 5s 对账扫描 ──► 差异回填",
		Practice:  "数据库提交后删除缓存（单次、不重试）；独立周期对账器每 5s 比对版本，发现不一致写对账记录并立即按库回填",
		TriggerID: "tau4_periodic_reconcile",
		Trigger:   "τ4 周期对账回填",
		Repair:    "对账把残留窗口上限压到一个扫描周期（5s）量级；短于扫描间隔的毫秒级窗口对账不可见，只能靠顺序本身/重试",
	},
}

// GroupByID 便于查找。
func GroupByID(id GroupID) GroupDef {
	for _, g := range Groups {
		if g.ID == id {
			return g
		}
	}
	panic(fmt.Sprintf("unknown group %q", id))
}

// LatencyProfile 定义各类存储操作的虚拟耗时分布（单位 ms）。
// 取值是“模型化 RPC 延迟”的典型量级：缓存亚毫秒~几毫秒，
// 数据库读 2~5ms、写 3~7ms，并带少量尾延迟，用于制造慢读交叉。
type LatencyProfile struct {
	GetBase, GetJitter         int64 // cache get: [GetBase, GetBase+GetJitter]
	SetBase, SetJitter         int64 // cache set
	DelBase, DelJitter         int64 // cache del
	DBReadBase, DBReadJitter   int64 // db read
	DBWriteBase, DBWriteJitter int64
	SlowTailProb               float64 // 命中尾延迟的概率
	SlowTailAddMax             int64   // 尾延迟额外 1..SlowTailAddMax ms
}

// DefaultLatency 返回题目示例使用的延迟画像。
func DefaultLatency() LatencyProfile {
	return LatencyProfile{
		GetBase: 1, GetJitter: 1, // 1..2ms
		SetBase: 1, SetJitter: 2, // 1..3ms
		DelBase: 1, DelJitter: 1, // 1..2ms
		DBReadBase: 2, DBReadJitter: 3, // 2..5ms
		DBWriteBase: 3, DBWriteJitter: 4, // 3..7ms
		SlowTailProb:   0.06,
		SlowTailAddMax: 40, // 尾延迟最高再加 40ms（慢读/慢写）
	}
}

// Duration 采样一次操作耗时。r 由引擎持有，保证种子可复现。
func (p LatencyProfile) Duration(k OpKind, r *rand.Rand) int64 {
	var d int64
	switch k {
	case OpCacheGet:
		d = p.GetBase + r.Int63n(p.GetJitter+1)
	case OpCacheSet:
		d = p.SetBase + r.Int63n(p.SetJitter+1)
	case OpCacheDel:
		d = p.DelBase + r.Int63n(p.DelJitter+1)
	case OpDBRead:
		d = p.DBReadBase + r.Int63n(p.DBReadJitter+1)
	case OpDBWrite:
		d = p.DBWriteBase + r.Int63n(p.DBWriteJitter+1)
	}
	if r.Float64() < p.SlowTailProb {
		d += 1 + r.Int63n(p.SlowTailAddMax)
	}
	return d
}

// Config 是一个实验单元（某组 × 某并发度 × 某种子）的全部参数。
type Config struct {
	Seed           int64          `json:"seed"`
	Concurrency    int            `json:"concurrency"` // C：并发读客户端数，取 10 或 1000
	HorizonMS      int64          `json:"horizon_ms"`  // 虚拟观测时长
	UpdateCount    int            `json:"update_count"`
	UpdatePhase    int64          `json:"update_phase_ms"`  // 首个更新时刻
	UpdateGap      int64          `json:"update_gap_ms"`    // 更新定期间隔
	UpdateJitter   int64          `json:"update_jitter_ms"` // 每次更新时刻 ±jitter
	TTLMS          int64          `json:"ttl_ms"`
	ReconInterval  int64          `json:"recon_interval_ms"`
	ReconPhase     int64          `json:"recon_phase_ms"`
	ThinkMin       int64          `json:"think_min_ms"` // 读客户端两次请求间思考时间
	ThinkMax       int64          `json:"think_max_ms"`
	StartJitter    int64          `json:"start_jitter_ms"` // 客户端启动错开窗口
	CacheFailProb  float64        `json:"cache_fail_prob"` // 每次缓存变更尝试失败概率
	MaxDelAttempts int            `json:"max_del_attempts"`
	BackoffMS      []int64        `json:"backoff_ms"`
	StaleSampleCap int            `json:"stale_sample_cap"` // 脏读明细最多保留条数（计数不截断）
	SerializeAll   bool           `json:"serialize_all"`    // 全局串行化闸门（证明 1 的反例对照）
	IncludeLedger  bool           `json:"include_ledger"`   // 是否保留完整事件台账（canonical 保留，扫种子只留聚合）
	Profile        LatencyProfile `json:"latency_profile"`
}

// CanonicalConfig 构造主实验配置：H=240s（4 个 TTL），24 次更新每 10s 一轮，
// 对账每 5s 一次，读客户端思考 30..150ms。
func CanonicalConfig(seed int64, concurrency int) Config {
	return Config{
		Seed: seed, Concurrency: concurrency,
		HorizonMS: 240_000, UpdateCount: 24,
		UpdatePhase: 5_000, UpdateGap: 10_000, UpdateJitter: 400,
		TTLMS:         TTLMS,
		ReconInterval: 5_000, ReconPhase: 2_500,
		ThinkMin: 30, ThinkMax: 150, StartJitter: 500,
		CacheFailProb: 0.03, MaxDelAttempts: 5,
		BackoffMS:      []int64{2, 4, 8, 16, 32},
		StaleSampleCap: 200, IncludeLedger: true,
		Profile: DefaultLatency(),
	}
}

// SweepConfig 构造多种子复制配置：更短的 H=120s、12 次更新，
// 用于在统计上确认四组排序结论的稳定性。
func SweepConfig(seed int64, concurrency int) Config {
	c := CanonicalConfig(seed, concurrency)
	c.HorizonMS = 120_000
	c.UpdateCount = 12
	c.UpdatePhase = 4_000
	c.UpdateGap = 10_000
	c.ThinkMin = 60
	c.ThinkMax = 220
	c.StartJitter = 1_000
	c.StaleSampleCap = 0
	c.IncludeLedger = false
	return c
}

// Schedule 用独立 RNG 生成带抖动的更新时刻（确定性）。
func (c Config) Schedule() []int64 {
	r := rand.New(rand.NewSource(c.Seed ^ 0x5EED_1234))
	times := make([]int64, 0, c.UpdateCount)
	for i := 0; i < c.UpdateCount; i++ {
		t := c.UpdatePhase + int64(i)*c.UpdateGap
		if c.UpdateJitter > 0 {
			t += r.Int63n(2*c.UpdateJitter+1) - c.UpdateJitter
		}
		times = append(times, t)
	}
	return times
}
