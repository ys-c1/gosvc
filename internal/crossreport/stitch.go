package crossreport

import (
	"fmt"
	"hash/fnv"
	"sort"
	"strconv"
	"time"
)

// KV 是排序后的一个拼接结果键值。
type KV struct {
	Key   string `json:"key"`
	Value int64  `json:"value"`
}

// StitchResult 是应用侧内存拼接（多库结果 hash 关联 + 内存排序）的产物与耗时。
// 三种执行模式（串行/并行/聚合层）对同一组 BranchRecord 必须得到完全相同的
// Checksum——这是「并行只改时序、不改拼装语义」的正确性证据。
type StitchResult struct {
	InputRows  int     `json:"input_rows"`
	JoinedRows int     `json:"joined_rows"`
	Checksum   string  `json:"checksum"`
	Top        []KV    `json:"top"`
	JoinMS     float64 `json:"join_ms"`
	SortMS     float64 `json:"sort_ms"`
	TotalMS    float64 `json:"total_ms"`
}

// branchRows 由一条慢日志记录确定性生成该分支返回的行：
// 共享 640 个业务键空间（如订单/ SKU /会员组合键），保证跨库能连上。
func branchRows(rec BranchRecord) map[string]int64 {
	h := hashKey("rows", strconv.FormatUint(Seed, 10), rec.QueryID)
	rnd := newLCG(h)
	n := 240 + int(rnd.next()%520) // 240..759 行
	keySpace := 640
	out := make(map[string]int64, n)
	for i := 0; i < n; i++ {
		keyIdx := int(rnd.next() % uint64(keySpace))
		key := "K-" + padKey(keyIdx)
		val := int64(1 + rnd.next()%9999)
		out[key] += val
	}
	return out
}

func padKey(i int) string {
	s := strconv.Itoa(i)
	for len(s) < 5 {
		s = "0" + s
	}
	return s
}

// Stitch 复刻应用自己拼报表的动作：以第一路为主表做 hash 左关联，
// 把各库分支的指标按业务键求和，再按指标降序在内存排序。
// 全程真实执行并计时（不是账本数字）。
func Stitch(recs []BranchRecord) *StitchResult {
	t0 := time.Now()
	branchMaps := make([]map[string]int64, len(recs))
	inputRows := 0
	for i, rec := range recs {
		m := branchRows(rec)
		branchMaps[i] = m
		inputRows += len(m)
	}

	// hash 关联：主路（第一分支）的每个键，去其余各路取匹配值。
	joined := make([]KV, 0, len(branchMaps[0]))
	for key, primary := range branchMaps[0] {
		total := primary
		for i := 1; i < len(branchMaps); i++ {
			total += branchMaps[i][key] // 缺失键按 0（左连接）
		}
		joined = append(joined, KV{Key: key, Value: total})
	}
	joinMS := float64(time.Since(t0).Nanoseconds()) / 1e6

	// 内存排序：指标降序、键升序保证确定性。
	ts := time.Now()
	sort.Slice(joined, func(i, j int) bool {
		if joined[i].Value != joined[j].Value {
			return joined[i].Value > joined[j].Value
		}
		return joined[i].Key < joined[j].Key
	})
	sortMS := float64(time.Since(ts).Nanoseconds()) / 1e6

	// 校验和覆盖全部排序后行，跨模式可比对。
	h := fnv.New64a()
	for _, kv := range joined {
		h.Write([]byte(kv.Key))
		h.Write([]byte("="))
		h.Write([]byte(strconv.FormatInt(kv.Value, 10)))
		h.Write([]byte("\n"))
	}
	topN := 5
	if len(joined) < topN {
		topN = len(joined)
	}
	top := make([]KV, topN)
	copy(top, joined[:topN])

	return &StitchResult{
		InputRows:  inputRows,
		JoinedRows: len(joined),
		Checksum:   fmt.Sprintf("%016x", h.Sum64()),
		Top:        top,
		JoinMS:     joinMS,
		SortMS:     sortMS,
		TotalMS:    joinMS + sortMS,
	}
}
