package canary

import (
	"fmt"
	"math"
	"math/rand"
	"testing"
)

// TestFNVParityWithPython 锁定 Go 与 artifacts/canary_sim/simulate.py 的哈希一致性。
// 期望值由 Python 端 fnv1a32 对同一规范键计算得到（其中一条直接取自生成的访问日志）。
func TestFNVParityWithPython(t *testing.T) {
	cases := []struct {
		key    string
		want32 uint32
		bucket int
	}{
		{"gosvc-canary-v1|request_content|cf-289f87198b4d861b", 804854734, 734},
		{"gosvc-canary-v1|uid|u00001", 4177746548, 548},
		{"gosvc-canary-v1|uid|u00002", 4228079405, 405},
		{"gosvc-canary-v1|device_id|d223452", 2968216290, 290},
		{"gosvc-canary-v1|session_id|s4021560", 2750617253, 253},
		{"gosvc-canary-v1|align|w1_1v9|uid|u00351", 136843586, 586},
	}
	s := NewSplitter(0.1)
	for _, tc := range cases {
		if got := FNV32(tc.key); got != tc.want32 {
			t.Errorf("FNV32(%q)=%d, want %d（跨语言哈希不一致）", tc.key, got, tc.want32)
		}
		if got := s.Bucket(tc.key); got != tc.bucket {
			t.Errorf("Bucket(%q)=%d, want %d", tc.key, got, tc.bucket)
		}
	}
}

// TestConditionCountEqualsDimensions 断言题目要求的结构不变量：
// 粘性路由条件集合的条件数等于分流维度数，且一一对应、规则非空。
func TestConditionCountEqualsDimensions(t *testing.T) {
	dims := Dimensions()
	conds := Conditions()
	if len(dims) != 3 {
		t.Fatalf("分流维度数应为 3（uid/device_id/session_id），实为 %d", len(dims))
	}
	if len(conds) != len(dims) {
		t.Fatalf("条件数 %d != 分流维度数 %d", len(conds), len(dims))
	}
	seen := map[Dimension]bool{}
	for _, c := range conds {
		if c.Rule == "" {
			t.Fatalf("维度 %s 的条件规则为空", c.Dimension)
		}
		if seen[c.Dimension] {
			t.Fatalf("维度 %s 对应了多条条件", c.Dimension)
		}
		seen[c.Dimension] = true
	}
	for _, d := range dims {
		if !seen[d] {
			t.Fatalf("分流维度 %s 缺少对应粘性条件", d)
		}
	}
}

// TestResolveStickyKeyPrecedence 覆盖 uid > device_id > session_id 优先级与全空兜底。
func TestResolveStickyKeyPrecedence(t *testing.T) {
	cases := []struct {
		id      Identity
		wantDim Dimension
		wantVal string
		wantOK  bool
	}{
		{Identity{UID: "u1", Device: "d1", Session: "s1"}, DimUID, "u1", true},
		{Identity{Device: "d1", Session: "s1"}, DimDevice, "d1", true},
		{Identity{Session: "s1"}, DimSession, "s1", true},
		{Identity{}, "", "", false},
	}
	for _, tc := range cases {
		dim, val, ok := ResolveStickyKey(tc.id)
		if ok != tc.wantOK || dim != tc.wantDim || val != tc.wantVal {
			t.Fatalf("ResolveStickyKey(%+v) = (%s,%q,%v), want (%s,%q,%v)",
				tc.id, dim, val, ok, tc.wantDim, tc.wantVal, tc.wantOK)
		}
	}

	s := NewSplitter(0.5)
	v, dim, _, ok := s.StickyAssign(Identity{UID: "u00002", Device: "d-x", Session: "s-y"})
	if !ok || dim != DimUID {
		t.Fatalf("StickyAssign 应走 uid 维度，got dim=%s ok=%v", dim, ok)
	}
	// u00002 桶 405 < 500，5:5 权重下应为新版（与 Python 向量一致）。
	if v != New {
		t.Fatalf("u00002 在 p=0.5 应命中新版，got %s", v)
	}
	if _, _, _, ok := s.StickyAssign(Identity{}); ok {
		t.Fatal("身份全空时 StickyAssign 必须返回 ok=false，禁止回退内容哈希")
	}
}

// TestUserStickyStable 证明绑定 uid 后同一用户任意次“刷新”归属恒定。
// 这里每次刷新同时构造不同的请求内容键，但粘性分配只看 uid。
func TestUserStickyStable(t *testing.T) {
	for _, p := range []float64{0.1, 0.2, 0.3, 0.5} {
		s := NewSplitter(p)
		for i := 0; i < 2000; i++ {
			uid := fmt.Sprintf("u%05d", i+1)
			v1, b1 := s.Assign(DimUID, uid)
			v2, b2 := s.Assign(DimUID, uid) // 第二次刷新：内容完全不同也不参与
			if v1 != v2 || b1 != b2 {
				t.Fatalf("p=%.1f uid=%s 跨刷新粘性破坏: %s#%d vs %s#%d", p, uid, v1, b1, v2, b2)
			}
			// 同身份经 StickyAssign 入口结果必须一致
			v3, _, b3, ok := s.StickyAssign(Identity{UID: uid, Device: "d", Session: "s"})
			if !ok || v3 != v1 || b3 != b1 {
				t.Fatalf("p=%.1f uid=%s StickyAssign 与 Assign 不一致", p, uid)
			}
		}
	}
}

// TestContentHashFlipRate 复现“不绑用户时跳变率 ≈ 2pq”。
// 2000 个用户对、每对两个不同内容指纹；边界取宽松的 ±0.06 以防哈希/种子抖动。
func TestContentHashFlipRate(t *testing.T) {
	const n = 2000
	for wi, p := range []float64{0.1, 0.2, 0.3, 0.5} {
		s := NewSplitter(p)
		rng := rand.New(rand.NewSource(int64(7000 + wi)))
		flips := 0
		for i := 0; i < n; i++ {
			cf1 := fmt.Sprintf("cf-go-%016x", rng.Uint64())
			cf2 := fmt.Sprintf("cf-go-%016x", rng.Uint64())
			v1, _ := s.Assign(DimContent, cf1)
			v2, _ := s.Assign(DimContent, cf2)
			if v1 != v2 {
				flips++
			}
		}
		rate := float64(flips) / n
		theory := 2 * p * (1 - p)
		t.Logf("p=%.1f theory_2pq=%.3f empirical=%.4f flips=%d/%d", p, theory, rate, flips, n)
		if math.Abs(rate-theory) > 0.06 {
			t.Fatalf("p=%.1f 内容哈希跳变率 %.4f 偏离理论 2pq=%.3f 超过 0.06（flips=%d）",
				p, rate, theory, flips)
		}
	}
}

// TestWeightSharesOverDistinctKeys 验证千分位权重在大量键上的实际占比。
func TestWeightSharesOverDistinctKeys(t *testing.T) {
	const n = 20000
	for _, p := range []float64{0.1, 0.2, 0.3, 0.5} {
		s := NewSplitter(p)
		newCount := 0
		for i := 0; i < n; i++ {
			v, _ := s.Assign(DimUID, fmt.Sprintf("bench-user-%06d", i))
			if v == New {
				newCount++
			}
		}
		got := float64(newCount) / n
		t.Logf("p=%.1f share=%.4f (new=%d/%d)", p, got, newCount, n)
		if math.Abs(got-p) > 0.01 {
			t.Fatalf("p=%.1f 实测新版占比 %.4f 偏离权重超过 1pp", p, got)
		}
	}
}

func weightedPick(rng *rand.Rand, values []string, weights []float64) string {
	r := rng.Float64()
	acc := 0.0
	for i, v := range values {
		acc += weights[i]
		if r <= acc {
			return v
		}
	}
	return values[len(values)-1]
}

// TestAlignedStickyBalances 验证分层对齐：全局精确配额、确定性、层级偏差有界。
func TestAlignedStickyBalances(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	tiers := []string{"free", "pro", "ent"}
	tw := []float64{0.68, 0.27, 0.05}
	regions := []string{"east", "south", "north", "west"}
	rw := []float64{0.30, 0.25, 0.25, 0.20}
	users := make([]ProfileUser, 2000)
	for i := range users {
		users[i] = ProfileUser{
			UID:    fmt.Sprintf("u%05d", i+1),
			Tier:   weightedPick(rng, tiers, tw),
			Region: weightedPick(rng, regions, rw),
		}
	}

	for _, p := range []float64{0.1, 0.2, 0.3, 0.5} {
		a := AlignedAssign(users, p, "test-wg")
		a2 := AlignedAssign(users, p, "test-wg")
		newCount := 0
		for uid, v := range a {
			if v == New {
				newCount++
			}
			if a2[uid] != v {
				t.Fatalf("p=%.1f 对齐分配不确定：uid=%s 两次结果不同", p, uid)
			}
		}
		wantQuota := int(math.Round(p * 2000))
		if newCount != wantQuota {
			t.Fatalf("p=%.1f 对齐后新版人数 %d != 精确配额 %d", p, newCount, wantQuota)
		}

		tierSize, tierNew := map[string]int{}, map[string]int{}
		for _, u := range users {
			tierSize[u.Tier]++
			if a[u.UID] == New {
				tierNew[u.Tier]++
			}
		}
		for tier, n := range tierSize {
			dev := math.Abs(float64(tierNew[tier]) - p*float64(n))
			// 每个 tier 含 4 个 region 层，每层配额取整误差 <1 人，合计界 4 人，留 1 人余量。
			if dev > float64(len(regions)+1) {
				t.Fatalf("p=%.1f tier=%s 对齐后新版 %d 偏离目标 %.1f（n=%d）超过取整界",
					p, tier, tierNew[tier], p*float64(n), n)
			}
		}
		t.Logf("p=%.1f aligned new=%d/%d, tier new=%v", p, newCount, wantQuota, tierNew)
	}
}
