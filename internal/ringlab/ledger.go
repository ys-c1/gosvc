package ringlab

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// seqOf 计算未断环台账中记录 (lap j, edge i, copy k) 在 trace 内的 Seq。
//
// 排序：lap 外层、edge 中层、copy 内层。第 j 圈之前的记录总数为
//
//	Σ_{jj=0}^{j-1} L·β^{jj} = L·(β^j − 1)/(β−1)
//
// 第 j 圈、边 i 之前有 i·β^j 条；层内 copy k 从 0 起。
func seqOf(j, i, k, l, beta int) int {
	beforeLaps := l * EdgeCallTotal(j, beta) // Σ_{jj=0}^{j-1} β^jj * L
	base := beforeLaps + i*powInt(beta, j)
	return base + k + 1
}

// parentSeqOf 返回 (j,i,k) 的父记录 Seq；j=0 无根。
// 二进制放大树：层 j 的 copy k 的父是层 j-1 同边 copy k/2。
func parentSeqOf(j, i, k, l, beta int) int {
	if j == 0 {
		return 0
	}
	return seqOf(j-1, i, k/2, l, beta)
}

// BuildUncutRecords 按闭式圈次展开生成一个组修复前的完整链路台账。
// 每条记录 = 慢请求迹线上某圈某边的一次调用尝试，全部在 T=1s 超时。
func BuildUncutRecords(g Group) []LinkRecord {
	l, beta := g.Length, g.Beta
	recs := make([]LinkRecord, 0, g.Ring.Length*EdgeCallTotal(g.Laps, beta))
	traceID := "TRACE-" + g.ID + "-L" + itoa(l)
	for j := 0; j < g.Laps; j++ {
		copies := powInt(beta, j)
		for i, e := range g.Ring.Edges {
			for k := 0; k < copies; k++ {
				seq := seqOf(j, i, k, l, beta)
				startMS := int64(j)*int64(TimeoutMS()) + int64(i)*10
				recs = append(recs, LinkRecord{
					Seq:        seq,
					TraceID:    traceID,
					Scenario:   ScenarioUncut,
					GroupID:    g.ID,
					RingLength: l,
					Lap:        j,
					Edge:       e.ID,
					EdgeFrom:   e.From,
					EdgeTo:     e.To,
					LayerCopy:  k,
					ParentSeq:  parentSeqOf(j, i, k, l, beta),
					RecordKind: KindCallAttempt,
					Status:     StatusTimeout,
					TStartMS:   startMS,
					TEndMS:     startMS + int64(TimeoutMS()),
					TimeoutMS:  int64(TimeoutMS()),
					Detail:     "slow handler D=1200ms > T=1000ms，尝试超时",
				})
			}
		}
	}
	return recs
}

// TimeoutMS 返回超时预算的毫秒数（题面 1s → 1000）。
func TimeoutMS() int { return int(Timeout / time.Millisecond) }

// BuildCutRecords 生成修复后（断边并异步化）同一慢请求的链路台账。
//
// 剩余同步边：慢环仍在，每次逻辑调用按 Attempts=2 次尝试均超时，但环已断、
// 没有圈次反馈，故每条同步边固定产生 Attempts 条记录；
// 被断开的可异步化边：源端只入队一条事件（async-enqueued），总线 worker
// 幂等投递到目标（async-delivered），不再占用同步调用栈。
func BuildCutRecords(g Group) []LinkRecord {
	recs := make([]LinkRecord, 0, g.Length*Attempts+len(g.Ring.AsyncableEdges())*2)
	traceID := "TRACE-CUT-" + g.ID + "-L" + itoa(g.Length)
	seq := 0
	baseMS := int64(0)
	for _, e := range g.Ring.Edges {
		if e.Asyncable {
			seq++
			key := "evt-" + g.ID + "-" + e.ID + "-cb-1"
			recs = append(recs, LinkRecord{
				Seq: seq, TraceID: traceID, Scenario: ScenarioCutAsync,
				GroupID: g.ID, RingLength: g.Length, Lap: -1,
				Edge: e.ID, EdgeFrom: e.From, EdgeTo: e.To, LayerCopy: 0,
				ParentSeq: 0, RecordKind: KindAsyncEnqueued, Status: StatusEnqueued,
				TStartMS: baseMS, TEndMS: baseMS + 1, TimeoutMS: 0,
				Key: key, Detail: "断开同步边：发布异步事件，调用方立即返回",
			})
			baseMS += 2
			seq++
			recs = append(recs, LinkRecord{
				Seq: seq, TraceID: traceID, Scenario: ScenarioCutAsync,
				GroupID: g.ID, RingLength: g.Length, Lap: -1,
				Edge: e.ID, EdgeFrom: e.From, EdgeTo: e.To, LayerCopy: 0,
				ParentSeq: seq - 1, RecordKind: KindAsyncDelivered, Status: StatusDelivered,
				TStartMS: baseMS, TEndMS: baseMS + 5, TimeoutMS: 0,
				Key: key, Detail: "异步 worker 投递成功，消费端幂等处理一次",
			})
			baseMS += 5
			continue
		}
		// 同步边：Attempts 次尝试，全部超时；第 2 次尝试挂在第 1 次下。
		var firstSeq int
		for a := 1; a <= Attempts; a++ {
			seq++
			parent := 0
			if a > 1 {
				parent = firstSeq
			} else {
				firstSeq = seq
			}
			start := baseMS + int64((a-1))*int64(TimeoutMS())
			recs = append(recs, LinkRecord{
				Seq: seq, TraceID: traceID, Scenario: ScenarioCutAsync,
				GroupID: g.ID, RingLength: g.Length, Lap: -1,
				Edge: e.ID, EdgeFrom: e.From, EdgeTo: e.To, LayerCopy: 0,
				Attempt: a, ParentSeq: parent, RecordKind: KindCallAttempt,
				Status: StatusTimeout, TStartMS: start,
				TEndMS: start + int64(TimeoutMS()), TimeoutMS: int64(TimeoutMS()),
				Detail: fmtDetail(a),
			})
		}
		baseMS += int64(Attempts) * int64(TimeoutMS())
	}
	return recs
}

func fmtDetail(attempt int) string {
	if attempt == 1 {
		return "断环后同步边第 1 次尝试：慢下游超过 T=1000ms，超时"
	}
	return "断环后同步边第 2 次尝试（重试）：仍超时；无环反馈，不再逐圈放大"
}

// WriteJSONL 把记录逐条写成 JSONL（每行一个 JSON 对象）。
func WriteJSONL(path string, recs []LinkRecord) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.SetEscapeHTML(false)
	for _, r := range recs {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	return nil
}

// ReadJSONL 回读 JSONL 台账（对账程序不信任内存对象，一律从落盘文件复算）。
func ReadJSONL(path string) ([]LinkRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []LinkRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var r LinkRecord
		if err := json.Unmarshal(line, &r); err != nil {
			return nil, &os.PathError{Op: "decode", Path: path, Err: err}
		}
		out = append(out, r)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// EdgeAgg 是按 组×边 聚合的台账计数。
type EdgeAgg struct {
	GroupID  string
	Length   int
	Edge     string
	Total    int
	ByLap    map[int]int
	ByStatus map[string]int
}

// Aggregate 按 (group, edge) 汇总，并保留每圈计数。
func Aggregate(recs []LinkRecord) map[string]*EdgeAgg {
	m := map[string]*EdgeAgg{}
	for _, r := range recs {
		key := r.GroupID + "|" + r.Edge
		a, ok := m[key]
		if !ok {
			a = &EdgeAgg{GroupID: r.GroupID, Length: r.RingLength, Edge: r.Edge,
				ByLap: map[int]int{}, ByStatus: map[string]int{}}
			m[key] = a
		}
		a.Total++
		if r.Lap >= 0 {
			a.ByLap[r.Lap]++
		}
		a.ByStatus[r.Status]++
	}
	return m
}

// GroupRecordCount 返回每个 group 的记录数。
func GroupRecordCount(recs []LinkRecord) map[string]int {
	m := map[string]int{}
	for _, r := range recs {
		m[r.GroupID]++
	}
	return m
}

// TreeIntegrity 校验二进制放大树：
//   - 每个 lap>0 的记录 ParentSeq 指向同 trace 内一条存在的记录；
//   - 每个 lap j 的父记录在 lap j+1 恰有 2 个子记录。
//
// 返回 (是否通过, 细节)。
func TreeIntegrity(recs []LinkRecord) (bool, string) {
	byTraceSeq := map[string]map[int]LinkRecord{}
	children := map[string]map[int][]int{}
	for _, r := range recs {
		if byTraceSeq[r.TraceID] == nil {
			byTraceSeq[r.TraceID] = map[int]LinkRecord{}
			children[r.TraceID] = map[int][]int{}
		}
		byTraceSeq[r.TraceID][r.Seq] = r
	}
	for _, r := range recs {
		if r.ParentSeq == 0 {
			continue
		}
		parent, ok := byTraceSeq[r.TraceID][r.ParentSeq]
		if !ok {
			return false, "trace " + r.TraceID + " seq=" + itoa(r.Seq) + " 父记录 " + itoa(r.ParentSeq) + " 不存在"
		}
		if parent.Lap < 0 || r.Lap != parent.Lap+1 || parent.Edge != r.Edge {
			return false, "trace " + r.TraceID + " seq=" + itoa(r.Seq) + " 父子圈/边关系异常"
		}
		children[r.TraceID][r.ParentSeq] = append(children[r.TraceID][r.ParentSeq], r.Seq)
	}
	for tid, ch := range children {
		for pseq, kids := range ch {
			p := byTraceSeq[tid][pseq]
			// 只有未到最后一圈的父节点才应有 2 个孩子；最后一圈节点无孩子。
			if p.Lap >= 0 && p.Lap < maxLapOf(byTraceSeq[tid]) && len(kids) != 2 {
				return false, "trace " + tid + " 父 seq=" + itoa(pseq) + " 子节点数=" + itoa(len(kids)) + "，应为 2"
			}
		}
	}
	return true, "父引用全部存在，中间层每个父节点恰有 2 个子记录"
}

func maxLapOf(bySeq map[int]LinkRecord) int {
	m := -1
	for _, r := range bySeq {
		if r.Lap > m {
			m = r.Lap
		}
	}
	return m
}

// SortedEdgeAggKeys 让输出顺序稳定。
func SortedEdgeAggKeys(m map[string]*EdgeAgg) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
