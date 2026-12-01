package filterkey

import (
	"strings"
	"testing"
)

// 四个示例参数（任务要求：示例参数取四个）。
const (
	vCat   = "phone"
	vBrand = "acme"
	vSort  = "price_asc"
	vPage  = "2"
)

// 顺序组合取三组：A/B/C 仅字段先后不同，语义完全相同。
var combos = [3]string{
	"cat=phone&brand=acme&sort=price_asc&page=2", // A 规范顺序
	"page=2&sort=price_asc&brand=acme&cat=phone", // B 完全逆序
	"brand=acme&page=2&cat=phone&sort=price_asc", // C 打乱顺序
}

func wantKey() string { return "brand=acme&cat=phone&page=2&sort=price_asc" }

// TestOrderIrrelevance 是“参数顺序与语义无关”的直接证据：
// 三组顺序组合规范化后得到同一个缓存键。
func TestOrderIrrelevance(t *testing.T) {
	for i, q := range combos {
		got, err := Normalize(q)
		if err != nil {
			t.Fatalf("组合 %c 解析失败: %v", 'A'+i, err)
		}
		if got != wantKey() {
			t.Fatalf("组合 %c 规范化结果 %q != %q", 'A'+i, got, wantKey())
		}
	}
}

// TestAllPermutations 穷举四个字段的全部 4!=24 种排列，
// 证明规范化对顺序完全免疫（充分性），同时保留取值差异（必要性）。
func TestAllPermutations(t *testing.T) {
	kv := [][2]string{
		{"cat", vCat}, {"brand", vBrand}, {"sort", vSort}, {"page", vPage},
	}
	seen := map[string]bool{}
	var walk func(n int)
	walk = func(n int) {
		if n == len(kv) {
			var b strings.Builder
			for _, p := range kv {
				if b.Len() > 0 {
					b.WriteByte('&')
				}
				b.WriteString(p[0] + "=" + p[1])
			}
			key, err := Normalize(b.String())
			if err != nil {
				t.Fatal(err)
			}
			seen[key] = true
			return
		}
		for i := n; i < len(kv); i++ {
			kv[n], kv[i] = kv[i], kv[n]
			walk(n + 1)
			kv[n], kv[i] = kv[i], kv[n]
		}
	}
	walk(0)
	if len(seen) != 1 {
		t.Fatalf("24 种排列产生了 %d 个不同的键，规范化未消除顺序差异: %v", len(seen), seen)
	}
}

// TestRawKeyFragments 复现缺陷：原始查询串当键时，三组组合各算一条。
func TestRawKeyFragments(t *testing.T) {
	seen := map[string]bool{}
	for _, q := range combos {
		seen[RawKey(q)] = true
	}
	if len(seen) != 3 {
		t.Fatalf("原始键应产生 3 条碎片，实为 %d", len(seen))
	}
}

// TestDifferentValuesDifferentKeys 必要性：取值不同必须仍是不同的键，
// 规范化只消除顺序，不得合并不同语义。
func TestDifferentValuesDifferentKeys(t *testing.T) {
	k1, _ := Normalize("cat=phone&brand=acme&sort=price_asc&page=2")
	k2, _ := Normalize("cat=phone&brand=acme&sort=price_asc&page=3")
	k3, _ := Normalize("cat=laptop&brand=acme&sort=price_asc&page=2")
	if k1 == k2 || k1 == k3 {
		t.Fatalf("不同取值被错误合并: k1=%q k2=%q k3=%q", k1, k2, k3)
	}
}

// TestRulesOnePerField 规则条数等于键控字段数。
func TestRulesOnePerField(t *testing.T) {
	if len(Fields) != 4 {
		t.Fatalf("键控字段数=%d，规则条数应与之相等", len(Fields))
	}
}

// TestFieldRulesDefaults 逐条核对 R1..R4：默认值与值规范化；
// 输出位次由通用机制按字段名字典序固定（brand,cat,page,sort）。
func TestFieldRulesDefaultsAndPositions(t *testing.T) {
	// 空查询串：四字段全部按默认值补齐，位次固定。
	got, err := Normalize("")
	if err != nil {
		t.Fatal(err)
	}
	want := "brand=all&cat=all&page=1&sort=default"
	if got != want {
		t.Fatalf("默认值/位次错误: got %q want %q", got, want)
	}

	// R4 页码整数规范形：前导零、空白、+ 号都归并为 2。
	k, _ := Normalize("cat=phone&brand=acme&sort=price_asc&page=%2B02")
	if k != wantKey() {
		t.Fatalf("R4 页码规范化失败: %q", k)
	}

	// R1..R3 空值回退默认值。
	k2, _ := Normalize("cat=&brand=&sort=&page=2")
	if k2 != "brand=all&cat=all&page=2&sort=default" {
		t.Fatalf("空值默认补齐失败: %q", k2)
	}
}

// TestNonKeyFieldsIgnored 非键控参数（投放标记等）不影响缓存键。
func TestNonKeyFieldsIgnored(t *testing.T) {
	k1, _ := Normalize("cat=phone&brand=acme&sort=price_asc&page=2&utm_source=x")
	k2, _ := Normalize("utm_source=y&page=2&cat=phone&brand=acme&sort=price_asc")
	if k1 != wantKey() || k2 != wantKey() {
		t.Fatalf("非键控参数泄漏进缓存键: %q %q", k1, k2)
	}
}

// TestMultiValueDeterministic 同字段多值：各自规范化后字典序排序，确定性输出。
func TestMultiValueDeterministic(t *testing.T) {
	k1, _ := Normalize("brand=zenith&brand=acme&cat=phone")
	k2, _ := Normalize("cat=phone&brand=acme&brand=zenith")
	want := "brand=acme%2Czenith&cat=phone&page=1&sort=default"
	if k1 != want || k2 != want {
		t.Fatalf("多值规范化不确定: %q %q want %q", k1, k2, want)
	}
}
