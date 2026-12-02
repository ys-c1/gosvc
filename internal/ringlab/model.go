// Package ringlab 把“两个服务互相调用、依赖成环、超时与重试放大环上调用、
// 断开一条边并把该路改成异步以消环”这件事做成可执行、可对账的实验台。
//
// 口径（题面指定 + 本实验台显式声明，全部常量集中在本文件）：
//   - 四组环长 L ∈ {2,3,4,5}，覆盖题面示例环长 2 与 4；
//   - 每组圈数 K = L（题面：圈数等于环长）；
//   - 每条同步边超时 T = 1s（题面：超时取一秒）；
//   - 每跳最多尝试 Attempts = 2 次（首次 + 1 次重试）；
//   - 慢请求单跳虚拟处理时长 D = 1200ms > T，故慢环口径下每次尝试都超时；
//   - 圈次展开的分支因子 β = 2（一次超时后的重试/反馈在因果层上使下一圈
//     每条边的记录数翻倍），闭式计数与落盘台账由同一套函数产生、再回读复算。
package ringlab

import "time"

// 题面/实验口径常量。
const (
	// TimeoutSec 是题面指定的超时秒数。
	TimeoutSec = 1.0
	// Timeout 是每条同步边的超时。
	Timeout = time.Second
	// Attempts 是每条同步逻辑调用的最大尝试次数（含首次）。
	Attempts = 2
	// Beta 是按圈展开时每条边每圈的放大因子（= 重试带来的因果分支）。
	Beta = 2
	// SlowLatencyMS 是慢请求单跳处理时长（毫秒），大于 1000ms 超时。
	SlowLatencyMS = 1200
	// SpecSeed 是所有确定性生成使用的固定种子（本实验台账为纯函数展开，
	// 种子仅留给后续随机抖动扩展，保证可复跑）。
	SpecSeed uint64 = 20261203
	// ArtifactDir 是默认产物目录（相对仓库根）。
	ArtifactDir = "artifacts/ringlab"
)

// GroupLengths 是四组环长：连续整数 2..5，包含题面示例 2 与 4。
var GroupLengths = []int{2, 3, 4, 5}

// 场景名，写入链路记录的 scenario 字段。
const (
	ScenarioUncut     = "uncut"      // 修复前：整环全部同步
	ScenarioCutAsync  = "cut-async"  // 修复后：可异步化边全部断同步、改异步
	ScenarioAsyncDemo = "async-demo" // 异步总线可执行性抽检（去重/重试）
	ScenarioRealtime  = "realtime"   // 真实时钟超时/重试抽检
)

// 链路记录种类与状态。
const (
	KindCallAttempt    = "call-attempt"    // 同步边一次调用尝试
	KindSyncProbe      = "sync-probe"      // 真实时钟超时/重试抽检
	KindAsyncEnqueued  = "async-enqueued"  // 异步事件入队（断边后的新形态）
	KindAsyncDelivered = "async-delivered" // 异步事件投递到目标
	KindAsyncDuplicate = "async-duplicate" // 幂等去重命中
	KindAsyncRetry     = "async-retry"     // 异步投递失败后重试
	KindAsyncFailed    = "async-failed"    // 异步投递最终失败
	StatusTimeout      = "timeout"
	StatusOK           = "ok"
	StatusEnqueued     = "enqueued"
	StatusDelivered    = "delivered"
	StatusDuplicate    = "duplicate"
	StatusRetry        = "retry"
	StatusFailed       = "failed"
)

// EdgeKind 描述一条边的调用语义。
type EdgeKind string

const (
	// KindRPC 是同步请求-应答：调用方必须拿到结果才能继续自己的关键路径。
	KindRPC EdgeKind = "rpc"
	// KindEvent 是事件/回调/通知：调用方不阻塞于结果，消费方可幂等处理。
	KindEvent EdgeKind = "event"
)

// Edge 是有向环 R_L 上的一条边：From -> To。
type Edge struct {
	ID           string   `json:"edge_id"`       // e0, e1, ...
	Index        int      `json:"index"`         // 环上序号 0..L-1
	From         string   `json:"from"`          // 源服务
	To           string   `json:"to"`            // 目标服务
	Route        string   `json:"route"`         // 形态路由
	RoleCN       string   `json:"role_cn"`       // 中文语义角色
	Kind         EdgeKind `json:"kind"`          // rpc | event
	CriticalPath bool     `json:"critical_path"` // 同步结果是否在调用方关键路径
	Idempotent   bool     `json:"idempotent"`    // 投递/处理是否可幂等
	Asyncable    bool     `json:"asyncable"`     // 该边是否可改成异步
	AsyncReason  string   `json:"async_reason,omitempty"`
	Cut          bool     `json:"cut"` // 修复方案中是否被断开同步并异步化
}

// Ring 是长度为 L 的有向环（L 个节点、L 条边，边 i 连接 nodes[i] -> nodes[(i+1)%L]）。
type Ring struct {
	Length int      `json:"length"`
	Nodes  []string `json:"nodes"`
	Edges  []Edge   `json:"edges"`
}

// Group 是一个实验组。
type Group struct {
	ID         string        `json:"group_id"` // G1..G4
	Length     int           `json:"length"`   // 环长 L
	Laps       int           `json:"laps"`     // 圈数 K，实验口径 K=L
	Timeout    time.Duration `json:"-"`
	TimeoutSec float64       `json:"timeout_sec"` // 1.0
	Attempts   int           `json:"attempts"`    // 2
	Beta       int           `json:"beta"`        // 2
	Ring       *Ring         `json:"ring"`
}

// DefaultGroups 构造四组实验（环长 2/3/4/5，圈数=环长，超时 1s）。
func DefaultGroups() []Group {
	gs := make([]Group, 0, len(GroupLengths))
	for idx, l := range GroupLengths {
		gs = append(gs, Group{
			ID:         groupID(idx),
			Length:     l,
			Laps:       l, // 题面：圈数等于环长
			Timeout:    Timeout,
			TimeoutSec: TimeoutSec,
			Attempts:   Attempts,
			Beta:       Beta,
			Ring:       NewRing(l),
		})
	}
	return gs
}

func groupID(idx int) string {
	return "G" + string(rune('1'+idx))
}

// LinkRecord 是链路记录（JSONL 一行一条）。
//
// 四组主台账中每条记录对应慢请求迹线在某一圈(lap)、某条边(edge)上的一次
// 调用尝试；LayerCopy 是同一 (圈,边) 内的因果副本序号，ParentSeq 把记录
// 连成二进制放大树（lap>0 的记录父节点为同边上一圈 copy/2 的记录）。
type LinkRecord struct {
	Seq        int    `json:"seq"`         // trace 内序号（从 1 开始）
	TraceID    string `json:"trace_id"`    // 一条 canonical 慢请求迹线
	Scenario   string `json:"scenario"`    // uncut | cut-async | async-demo | realtime
	GroupID    string `json:"group_id"`    // G1..G4（抽检/演示可为 RT/AD）
	RingLength int    `json:"ring_length"` // 环长
	Lap        int    `json:"lap"`         // 圈次 0..K-1；修复后固定 -1
	Edge       string `json:"edge"`        // e0..
	EdgeFrom   string `json:"edge_from"`
	EdgeTo     string `json:"edge_to"`
	LayerCopy  int    `json:"layer_copy"`         // 同 (lap,edge) 内副本 0..β^lap-1
	Attempt    int    `json:"attempt,omitempty"`  // 真实客户端抽检时的尝试序号
	ParentSeq  int    `json:"parent_seq"`         // 因果父记录 Seq；0 = 根/无
	RecordKind string `json:"record_kind"`        // 见 Kind* 常量
	Status     string `json:"status"`             // 见 Status* 常量
	TStartMS   int64  `json:"t_start_ms"`         // 相对 trace 起点的开始毫秒（虚拟时钟或实测）
	TEndMS     int64  `json:"t_end_ms"`           // 结束毫秒
	TimeoutMS  int64  `json:"timeout_ms"`         // 该次调用的超时预算
	Key        string `json:"idem_key,omitempty"` // 异步事件幂等键
	Detail     string `json:"detail,omitempty"`
}

// EdgeDeviation 是“环长 × 边”粒度的次数偏差交付行。
type EdgeDeviation struct {
	GroupID   string  `json:"group_id"`
	Length    int     `json:"ring_length"`
	Edge      string  `json:"edge"`
	From      string  `json:"from"`
	To        string  `json:"to"`
	RoleCN    string  `json:"role_cn"`
	Kind      string  `json:"kind"`
	Asyncable bool    `json:"asyncable"`
	Cut       bool    `json:"in_cut_set"`
	Recorded  int     `json:"recorded_calls"`  // 台账逐条计数
	Baseline  int     `json:"linear_baseline"` // 无重试线性口径：每边 K=L 条
	Delta     int     `json:"count_deviation"` // recorded - baseline
	Ratio     float64 `json:"amplify_ratio"`   // recorded / baseline
	LapCounts string  `json:"lap_counts"`      // 每圈计数序列，如 1,2,4
}

// Check 是一条声明检查（C01..），全部通过才允许 cmd 以 0 退出。
type Check struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Pass   bool   `json:"pass"`
	Detail string `json:"detail"`
}

// AllPassed 报告所有检查是否通过。
func AllPassed(cs []Check) bool {
	for _, c := range cs {
		if !c.Pass {
			return false
		}
	}
	return len(cs) > 0
}
