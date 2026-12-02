package dedup

import (
	"bytes"
	"fmt"
	"testing"
)

// TestContentIDKnownVector 用公开已知向量锁定内容标识格式与哈希算法。
func TestContentIDKnownVector(t *testing.T) {
	got := ContentID([]byte("abc"))
	want := "sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if got != want {
		t.Fatalf("ContentID(\"abc\") = %s, want %s", got, want)
	}
}

// TestKeyFieldSet 锁定去重键的字段集合恰为 {TenantID, ContentID}：
// 规范化字符串、租户维度不可省略、同内容跨租户键不同、同租户同内容键相同。
func TestKeyFieldSet(t *testing.T) {
	cid := ContentID([]byte("same-bytes"))
	kAcme, err := NewKey("t-acme", cid)
	if err != nil {
		t.Fatal(err)
	}
	kBeta, err := NewKey("t-beta", cid)
	if err != nil {
		t.Fatal(err)
	}
	if kAcme.String() != "t-acme|"+cid {
		t.Fatalf("规范键字符串异常: %q", kAcme.String())
	}
	if kAcme.String() == kBeta.String() {
		t.Fatal("租户维度未进入键：不同租户的同内容得到了相同键")
	}
	kAcme2, _ := NewKey("t-acme", ContentID([]byte("same-bytes")))
	if kAcme.String() != kAcme2.String() {
		t.Fatal("相同 (租户, 内容) 必须得到相同键")
	}
	if _, err := NewKey("", cid); err == nil {
		t.Fatal("空租户必须被拒绝")
	}
	if _, err := NewKey("t-acme", "md5:098f6bcd4621d373cade4e832627b4f6"); err == nil {
		t.Fatal("非 sha256 内容标识必须被拒绝")
	}
}

// deterministicContent 生成由组号派生的确定性内容，保证四组内容标识互不相同。
func deterministicContent(n int) []byte {
	return bytes.Repeat([]byte(fmt.Sprintf("gosvc-dedup-lab-group-%02d-", n)), 64)
}

// TestRandomNamingInvariant 证明定理 D = N - 1 在代码层面成立：
// 随机名策略下 N 次投递 => 清单恰有 N 个对象、N 个互不相同的随机对象名、
// 全部对象的内容标识相同，冗余副本数恰为 N-1。
func TestRandomNamingInvariant(t *testing.T) {
	for _, n := range DefaultGroupN {
		st := NewRandomNameStore()
		plan := GroupPlan{Name: groupName(n), N: n, TenantID: "t-acme", Content: deterministicContent(n)}
		res := ReplayRandom(plan, st)
		objs := st.Objects()

		if len(objs) != n {
			t.Fatalf("N=%d: 随机名清单对象数=%d, want %d", n, len(objs), n)
		}
		if res.RandomObjects != n || res.RandomRedundant != n-1 {
			t.Fatalf("N=%d: 对账结果 objects=%d redundant=%d, want %d/%d",
				n, res.RandomObjects, res.RandomRedundant, n, n-1)
		}
		names := make(map[string]struct{}, n)
		for i, o := range objs {
			if o.ContentID != res.ContentID {
				t.Fatalf("N=%d 第 %d 个对象内容标识 %s 与组标识 %s 不一致", n, i+1, o.ContentID, res.ContentID)
			}
			if o.SizeBytes != int64(len(plan.Content)) {
				t.Fatalf("N=%d 第 %d 个对象大小不符", n, i+1)
			}
			if _, dup := names[o.ObjectKey]; dup {
				t.Fatalf("N=%d: 随机对象名碰撞 %s", n, o.ObjectKey)
			}
			names[o.ObjectKey] = struct{}{}
		}
		// 冗余副本计数按清单独立复算：同键对象数 - 1（首个为规范副本）。
		if redundant := len(objs) - 1; redundant != n-1 {
			t.Fatalf("N=%d: 清单独立复算冗余=%d, want %d", n, redundant, n-1)
		}
	}
}

// TestRandomNamesAreUniqueAtScale 抽查 1000 次随机命名无碰撞（UUIDv4 128bit 空间）。
func TestRandomNamesAreUniqueAtScale(t *testing.T) {
	st := NewRandomNameStore()
	content := []byte("x")
	seen := make(map[string]struct{}, 1000)
	for i := 1; i <= 1000; i++ {
		r := st.Put("scale", "t-acme", i, content)
		if _, ok := seen[r.Object.ObjectKey]; ok {
			t.Fatalf("第 %d 次命名碰撞: %s", i, r.Object.ObjectKey)
		}
		seen[r.Object.ObjectKey] = struct{}{}
	}
}

// TestCASDeduplicatesAndTenantScoped 证明摘要命名去重，且键的租户维度生效：
// 同租户同内容 N 次投递只落 1 个对象、N-1 次命中；
// 同内容换租户是另一个键、另一个对象；换回原租户仍命中。
func TestCASDeduplicatesAndTenantScoped(t *testing.T) {
	content := deterministicContent(5)
	st := NewCASStore()
	res := ReplayCAS(GroupPlan{Name: "G_N5", N: 5, TenantID: "t-acme", Content: content}, st)

	if len(st.Objects()) != 1 {
		t.Fatalf("CAS 规范对象数=%d, want 1", len(st.Objects()))
	}
	if res.CASObjects != 1 || res.CASHits != 4 || st.Hits() != 4 || st.Attempts() != 5 {
		t.Fatalf("CAS 对账异常: %+v store attempts=%d hits=%d", res, st.Attempts(), st.Hits())
	}
	canonical := st.Objects()[0]
	if canonical.ObjectKey != "cas/t-acme/"+res.ContentID+".bin" {
		t.Fatalf("CAS 对象路径未按键命名: %s", canonical.ObjectKey)
	}

	// 同内容、不同租户：键不同，必须独立落盘（租户隔离）。
	other := st.Put("P_TENANT", "t-beta", 1, content)
	if other.DedupHit || !other.Stored {
		t.Fatal("跨租户同内容不应命中 t-acme 的键")
	}
	if other.Object.DedupKey == canonical.DedupKey {
		t.Fatal("租户维度未区分去重键")
	}
	if len(st.Objects()) != 2 {
		t.Fatalf("跨租户后规范对象数=%d, want 2", len(st.Objects()))
	}

	// 原租户再次重传：仍命中原键。
	again := st.Put("G_N5", "t-acme", 6, content)
	if !again.DedupHit || again.Stored {
		t.Fatal("同租户同内容第 6 次投递应命中去重")
	}
	if again.Object.DedupKey != canonical.DedupKey {
		t.Fatal("命中返回的对象键与规范对象不一致")
	}
	if st.Hits() != 5 { // 4 (G_N5 的 2..5) + 1 (第 6 次)
		t.Fatalf("命中数=%d, want 5", st.Hits())
	}
}

// TestReplayFourGroupsTable 端到端核对四组网格在两种策略下的计数行。
func TestReplayFourGroupsTable(t *testing.T) {
	_, cas, rows := ReplayFourGroups(deterministicContent, "t-acme")
	if len(rows) != 4 {
		t.Fatalf("四组结果行数=%d, want 4", len(rows))
	}
	for i, n := range DefaultGroupN {
		r := rows[i]
		if r.N != n {
			t.Fatalf("第 %d 行 N=%d, want %d", i, r.N, n)
		}
		if r.RandomObjects != n || r.RandomRedundant != n-1 {
			t.Fatalf("N=%d 随机策略计数错误: %+v", n, r)
		}
		if r.CASObjects != 1 || r.CASHits != n-1 {
			t.Fatalf("N=%d CAS 计数错误: %+v", n, r)
		}
	}
	if len(cas.Objects()) != 4 { // 四份不同内容 => 四个规范键
		t.Fatalf("CAS 四组规范对象=%d, want 4", len(cas.Objects()))
	}
}

// TestKeyStringStableAcrossMaps 确保键字符串可直接作为 map 键与清单主键。
func TestKeyStringStableAcrossMaps(t *testing.T) {
	k := Key{TenantID: "t-acme", ContentID: ContentID(deterministicContent(1))}
	m := map[string]int{k.String(): 1}
	k2 := Key{TenantID: "t-acme", ContentID: ContentID(deterministicContent(1))}
	if m[k2.String()] != 1 {
		t.Fatal("键字符串不具备值相等性")
	}
}
