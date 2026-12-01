package filtercache

import (
	"testing"

	"gosvc/internal/filterkey"
	"gosvc/internal/model"
)

// 三个顺序组合（与 filterkey 包一致）：仅字段先后不同，语义相同。
var (
	qA = "cat=phone&brand=acme&sort=price_asc&page=2"
	qB = "page=2&sort=price_asc&brand=acme&cat=phone"
	qC = "brand=acme&page=2&cat=phone&sort=price_asc"
)

// origin 模拟回源：真实过滤结果只取决于解析后的字段值，
// 与查询串顺序无关，因此回源结果按规范化键构造，
// 同键命中时拿到的响应体也必然一致。
func origin(query string) *model.Resp {
	key, err := filterkey.Normalize(query)
	if err != nil {
		return &model.Resp{Code: 500}
	}
	return &model.Resp{Code: 200, Body: []byte("result:" + key)}
}

func repeat(seq []string, times int) []string {
	out := make([]string, 0, len(seq)*times)
	for i := 0; i < times; i++ {
		out = append(out, seq...)
	}
	return out
}

// TestFourGroups 跑四组对照访问，逐条输出缓存日志并断言命中率。
//
//	每组 12 次访问：
//	单顺序组：A 重复 12 次
//	多顺序组：A/B/C 三组顺序组合各 4 次
func TestFourGroups(t *testing.T) {
	single := repeat([]string{qA}, 12)
	mixed := repeat([]string{qA, qB, qC}, 4)

	cases := []struct {
		group      string
		normalized bool
		queries    []string
		wantHits   int
		wantMiss   int
	}{
		{"G1-规范化键-单顺序", true, single, 11, 1},
		{"G2-原始键-单顺序", false, single, 11, 1},
		{"G3-规范化键-三组顺序", true, mixed, 11, 1},
		{"G4-原始键-三组顺序", false, mixed, 9, 3},
	}

	for _, tc := range cases {
		c := New()
		for _, q := range tc.queries {
			key := filterkey.RawKey(q)
			if tc.normalized {
				k, err := filterkey.Normalize(q)
				if err != nil {
					t.Fatal(err)
				}
				key = k
			}
			c.Get(tc.group, q, key, func() *model.Resp { return origin(q) })
		}
		c.PrintLog(tc.group)
		s := c.Stats()[tc.group]
		total, hits := s[0], s[1]
		miss := total - hits
		if total != 12 || hits != tc.wantHits || miss != tc.wantMiss {
			t.Fatalf("%s 统计不符: total=%d hits=%d miss=%d", tc.group, total, hits, miss)
		}
		// 逐条核对：每条日志的命中标记必须与“该键此前是否出现过”一致。
		seen := map[string]bool{}
		for _, e := range c.Log() {
			if e.Hit != seen[e.Key] {
				t.Fatalf("%s 日志 #%d 命中标记与键出现历史矛盾 key=%q hit=%v", tc.group, e.Seq, e.Key, e.Hit)
			}
			seen[e.Key] = true
		}
		t.Logf("%s: total=%d hits=%d miss=%d 命中率=%.2f%%",
			tc.group, total, hits, miss, float64(hits)/float64(total)*100)
	}
}
