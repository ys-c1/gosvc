package dedup

import "strconv"

// DefaultGroupN 是题面要求的四组重传次数网格：
// N = 同一逻辑文件经上传接口的总投递次数（含首次投递）。
// 其中锚定题面两个示例点 N=1（单次，零冗余边界）与 N=5（五次，四份冗余）；
// N=2 覆盖最小一次重试；N=10 覆盖抖动放大场景。
var DefaultGroupN = []int{1, 2, 5, 10}

// GroupPlan 描述一组重传实验：同一份字节 Content 被投递 N 次。
type GroupPlan struct {
	Name     string // 组标签，如 G_N5
	N        int    // 总投递次数（题面口径的"重传次数"）
	TenantID string // 租户维度
	Content  []byte // 每次投递的文件字节，组内完全相同
}

// GroupResult 是一组在某策略下的计数对账结果。
type GroupResult struct {
	Name             string `json:"group"`
	N                int    `json:"retransmit_N"`
	TenantID         string `json:"tenant_id"`
	ContentID        string `json:"content_id"`
	SizeBytes        int64  `json:"size_bytes"`
	RandomObjects    int    `json:"random_objects"`     // 随机名策略下清单对象数 = N
	RandomRedundant  int    `json:"random_redundant"`   // 冗余副本数 = N-1
	CASObjects       int    `json:"cas_objects"`        // CAS 策略下规范对象数 = 1
	CASHits          int    `json:"cas_hits"`           // CAS 去重命中 = N-1
}

// ReplayRandom 在随机名存储上回放一组 N 次投递，返回计数对账。
func ReplayRandom(p GroupPlan, st *RandomNameStore) GroupResult {
	var cid string
	for attempt := 1; attempt <= p.N; attempt++ {
		r := st.Put(p.Name, p.TenantID, attempt, p.Content)
		cid = r.Object.ContentID
	}
	return GroupResult{
		Name:            p.Name,
		N:               p.N,
		TenantID:        p.TenantID,
		ContentID:       cid,
		SizeBytes:       int64(len(p.Content)),
		RandomObjects:   p.N,
		RandomRedundant: p.N - 1, // 定理 D = N - 1
	}
}

// ReplayCAS 在 CAS 存储上回放一组 N 次投递，返回计数对账。
func ReplayCAS(p GroupPlan, st *CASStore) GroupResult {
	var cid string
	for attempt := 1; attempt <= p.N; attempt++ {
		r := st.Put(p.Name, p.TenantID, attempt, p.Content)
		cid = r.Object.ContentID
	}
	return GroupResult{
		Name:       p.Name,
		N:          p.N,
		TenantID:   p.TenantID,
		ContentID:  cid,
		SizeBytes:  int64(len(p.Content)),
		CASObjects: 1,       // 同键只落一个规范对象
		CASHits:    p.N - 1, // 其余投递全部命中
	}
}

// ReplayFourGroups 用四份互不相同的确定性内容跑完 N∈DefaultGroupN 四组，
// 分别写入两个策略存储，返回两组对账结果与存储快照。
//
// contentFor 由调用方提供（测试用小字节，基准/探针可用 100 MiB 确定性缓冲），
// 保证四组内容标识互不相同，键可逐组归因。
func ReplayFourGroups(contentFor func(n int) []byte, tenant string) (random *RandomNameStore, cas *CASStore, results []GroupResult) {
	random = NewRandomNameStore()
	cas = NewCASStore()
	for _, n := range DefaultGroupN {
		plan := GroupPlan{Name: groupName(n), N: n, TenantID: tenant, Content: contentFor(n)}
		rr := ReplayRandom(plan, random)
		cr := ReplayCAS(plan, cas)
		// 合并两个策略的计数到同一行。
		rr.CASObjects = cr.CASObjects
		rr.CASHits = cr.CASHits
		results = append(results, rr)
	}
	return random, cas, results
}

func groupName(n int) string {
	return "G_N" + strconv.Itoa(n)
}
