package api

import "testing"

// TestRateLimitPersistsAcrossServe 覆盖一个骨架缺陷：限流中间件必须在 App 构造时
// 创建一次（桶状态保存在闭包里）。若每次 Serve 都新建 mw.RateLimit，
// 令牌桶随请求重置，连发请求永远不会得到 429。
func TestRateLimitPersistsAcrossServe(t *testing.T) {
	a := newApp(t) // DefaultOptions: RatePerSec=10，桶容量 10
	codes := map[int]int{}
	for i := 0; i < 12; i++ {
		r := a.Serve(&Req{Method: "POST", Path: "/orders/1/pay", Token: "t-demo"})
		codes[r.Code]++
	}
	if codes[200] != 10 {
		t.Fatalf("前 10 次应放行(200)，实际分布 %v", codes)
	}
	if codes[429] != 2 {
		t.Fatalf("第 11、12 次应被限流(429)，实际分布 %v", codes)
	}
}
