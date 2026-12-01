//go:build lab

// 取证实验：熔断与限流的两种摆放顺序下的桶账与恢复峰值。
// 默认构建不含本文件，不影响 make test。
//
//	go test -tags lab ./internal/mw -run 'TestLab' -v
package mw

import (
	"fmt"
	"sort"
	"sync/atomic"
	"testing"
	"time"

	"gosvc/internal/model"
)

const (
	cap5  = 100 // 桶容量
	rate5 = 100 // 许可速率 /s
	baseW = 100 * time.Millisecond
	baseN = int(rate5 * baseW / time.Second) // 稳态 100ms 窗允许量 = 10
)

// 5 层链的全部层名，R=Recover I=RequestID A=TenantAuth L=RateLimit B=Breaker
const (
	R = "Recover"
	I = "RequestID"
	A = "TenantAuth"
	L = "RateLimit"
	B = "Breaker"
	H = "Handler"
)

type rig struct {
	b     atomic.Bool
	chain model.Handler
}

// newRig 按 slot 摆放 B：B 紧跟在 base 的第 slot 层之后（slot=1..4）。
// slot=4 即 R→I→A→L→B（公告现状：限流在熔断之前）
// slot=3 即 R→I→A→B→L（熔断在限流之前，鉴权/租户键仍在前面）
func newRig(slot, perSec int) *rig {
	r := &rig{}
	handler := func(c *model.Ctx) { c.Resp.Body = []byte("ok") }
	breaker := func(next model.Handler) model.Handler {
		return func(c *model.Ctx) {
			if r.b.Load() {
				c.Abort(503)
				return
			}
			next(c)
		}
	}
	base := []model.Middleware{
		Recover(),
		RequestID(),
		TenantAuth(map[string]string{"t-demo": "acme"}),
		RateLimit(perSec),
	}
	seq := make([]model.Middleware, 0, 5)
	for i, m := range base {
		seq = append(seq, m)
		if i+1 == slot {
			seq = append(seq, breaker)
		}
	}
	r.chain = Chain(handler, seq...)
	return r
}

func (r *rig) call(token string) int {
	c := model.NewCtx(&model.Req{Method: "POST", Path: "/x", Token: token})
	r.chain(c)
	return c.Resp.Code
}

type tally struct{ sent, ok, r503, r429, r401 int }

func (r *rig) add(t *tally, code int) {
	t.sent++
	switch code {
	case 200:
		t.ok++
	case 503:
		t.r503++
	case 429:
		t.r429++
	case 401:
		t.r401++
	}
}

// drive 以固定到达速率压 d，模拟开环压测。
func (r *rig) drive(perSec int, d time.Duration, tok string) tally {
	var t tally
	iv := time.Duration(int64(time.Second) / int64(perSec))
	next := time.Now()
	for end := next.Add(d); time.Now().Before(end); {
		now := time.Now()
		if now.Before(next) {
			time.Sleep(next.Sub(now))
		}
		r.add(&t, r.call(tok))
		next = next.Add(iv)
	}
	return t
}

// push 不限速推 d，量"瞬间能放行多少"。
func (r *rig) push(d time.Duration, tok string) tally {
	var t tally
	for end := time.Now().Add(d); time.Now().Before(end); {
		r.add(&t, r.call(tok))
	}
	return t
}

type trial struct {
	warm, open, recPeak, recRest tally
}

// 场景甲：先 50/s 400ms 保持桶满；开 250ms（300/s 压入）；关断后量恢复。
// 250ms 是题设"恢复后一半额度没了"的对应窗口。
func runHalf(slot int) trial {
	r := newRig(slot, rate5)
	var tr trial
	tr.warm = r.drive(50, 400*time.Millisecond, "t-demo")
	r.b.Store(true)
	tr.open = r.drive(300, 250*time.Millisecond, "t-demo")
	r.b.Store(false)
	tr.recPeak = r.push(5*time.Millisecond, "t-demo")
	tr.recRest = r.push(95*time.Millisecond, "t-demo")
	return tr
}

// 场景乙：先 300/s 1000ms 把桶打空；开 1000ms（300/s 压入）；关断后量恢复。
func runLong(slot int) trial {
	r := newRig(slot, rate5)
	var tr trial
	tr.warm = r.drive(300, 1000*time.Millisecond, "t-demo")
	r.b.Store(true)
	tr.open = r.drive(300, 1000*time.Millisecond, "t-demo")
	r.b.Store(false)
	tr.recPeak = r.push(5*time.Millisecond, "t-demo")
	tr.recRest = r.push(95*time.Millisecond, "t-demo")
	return tr
}

func med(xs []int) int { sort.Ints(xs); return xs[len(xs)/2] }

func chainName(slot int) string {
	out := ""
	for i, n := range []string{R, I, A, L} {
		out += n + "→"
		if i+1 == slot {
			out += B + "→"
		}
	}
	return out + H
}

type summary struct {
	slot                                int
	openSent, open503, open429, open200 int
	peak, rest, win                     int
}

func gather(run func(int) trial) []summary {
	out := make([]summary, 0, 4)
	for _, slot := range []int{1, 2, 3, 4} {
		var peaks, rests, wins []int
		var s summary
		s.slot = slot
		for i := 0; i < 3; i++ {
			tr := run(slot)
			peaks = append(peaks, tr.recPeak.ok)
			rests = append(rests, tr.recRest.ok)
			wins = append(wins, tr.recPeak.ok+tr.recRest.ok)
			s.openSent += tr.open.sent
			s.open200 += tr.open.ok
			s.open503 += tr.open.r503
			s.open429 += tr.open.r429
			fmt.Printf("    trial slot=%d open(sent/200/503/429)=%d/%d/%d/%d rec(first5ms/next95ms)=%d/%d\n",
				slot, tr.open.sent, tr.open.ok, tr.open.r503, tr.open.r429, tr.recPeak.ok, tr.recRest.ok)
		}
		s.openSent /= 3
		s.open200 /= 3
		s.open503 /= 3
		s.open429 /= 3
		s.peak = med(peaks)
		s.rest = med(rests)
		s.win = med(wins)
		out = append(out, s)
	}
	return out
}

func report(title string, run func(int) trial) {
	fmt.Printf("\n== %s ==  基线 100ms 窗=%d，容量=%d\n", title, baseN, cap5)
	fmt.Printf("%-6s %-24s %-5s %-24s %-8s %-8s %-7s %-7s\n",
		"组", "链顺序(由外到内)", "层数", "开窗 sent/200/503/429", "首5ms", "后95ms", "100ms窗", "窗/基线")
	for _, s := range gather(run) {
		fmt.Printf("%-6s %-24s %-5d %4d/%4d/%4d/%4d    %6d %6d %6d %8.1fx\n",
			fmt.Sprintf("G%d", s.slot), chainName(s.slot), 5,
			s.openSent, s.open200, s.open503, s.open429,
			s.peak, s.rest, s.win, float64(s.win)/float64(baseN))
	}
}

func TestLabOrderings(t *testing.T) {
	report("场景甲 开前桶满，断路 250ms@300/s", runHalf)
	report("场景乙 开前桶空，断路 1000ms@300/s", runLong)
}

// TestLabDebit 桶容量=1 的最小复现：开期被拒的那一个请求是否已扣掉唯一令牌。
func TestLabDebit(t *testing.T) {
	fmt.Printf("\n== 最小复现：容量 1 ==\n")
	for _, slot := range []int{3, 4} {
		r := newRig(slot, 1)
		r.b.Store(true)
		openCode := r.call("t-demo")
		r.b.Store(false)
		nextCode := r.call("t-demo") // 在 1ms 内调用，回填量≈0
		fmt.Printf("slot=%d %-20s 开期拒绝码=%d 关断后首请求码=%d %s\n",
			slot, chainName(slot), openCode, nextCode,
			map[bool]string{true: "→ 桶未被扣", false: "→ 桶已被扣（429）"}[nextCode == 200])
	}
}

// TestLabAuthOrder 熔断越过鉴权层后 401 变成 503。
func TestLabAuthOrder(t *testing.T) {
	fmt.Printf("\n== 鉴权语义 ==\n")
	for _, slot := range []int{1, 2, 3, 4} {
		r := newRig(slot, rate5)
		r.b.Store(true)
		openCode := r.call("bad")
		r.b.Store(false)
		fmt.Printf("slot=%d %-24s 熔断开时 无效 token -> %d\n", slot, chainName(slot), openCode)
	}
}

// TestLabAdjustSet 两种顺序各需调整的位置集合：
// 位置 i 需调整 当且仅当 该层的中间件或其后缀组合发生变化。
// |集合| 等于 Chain 实际重绑的位置数。
func TestLabAdjustSet(t *testing.T) {
	seqA := []string{R, I, A, L, B} // 甲：限流在熔断之前
	seqB := []string{R, I, A, B, L} // 乙：熔断在限流之前
	diff := func(x, y []string) []int {
		var set []int
		for i := 0; i < len(x) || i < len(y); i++ {
			sameName := i < len(x) && i < len(y) && x[i] == y[i]
			suffixSame := same(suffix(x, i+1), suffix(y, i+1))
			if !sameName || !suffixSame {
				set = append(set, i+1)
			}
		}
		return set
	}
	fmt.Printf("\n== 位置集合 ==\n")
	fmt.Printf("甲 %v\n乙 %v\n", seqA, seqB)
	fmt.Printf("甲↔乙 需要调整的位置 = %v，|集合|=%d，层数 N=%d\n", diff(seqA, seqB), len(diff(seqA, seqB)), len(seqA))

	// 对照：把交换挪到非最内层，验证公式 |集合| = k+1
	base := []string{R, I, A, L, B}
	for _, k := range []int{1, 2, 3} { // 交换位置 k 与 k+1（1 起）
		alt := append([]string(nil), base...)
		alt[k-1], alt[k] = alt[k], alt[k-1]
		d := diff(base, alt)
		fmt.Printf("对照 swap(%d,%d) = %v，|集合|=%d（k+1=%d）\n", k, k+1, d, len(d), k+1)
	}
}

func suffix(s []string, i int) []string { return s[i:] }

func same(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestLabPress 压测记录：300/s 开环（3 倍许可）→ 1s 开 → 关断瞬间连续打到被拒，
// 记录恢复期可放行数；重复 5 轮。
func TestLabPress(t *testing.T) {
	const rounds = 5
	tok := "t-demo"
	fireUntilRejected := func(r *rig) int {
		n := 0
		for i := 0; i < 500; i++ {
			if r.call(tok) != 200 {
				break
			}
			n++
		}
		return n
	}
	fmt.Printf("\n== 压测记录：300/s 开环, 每轮 3s 正常 + 1s 熔断, 共 %d 轮, 容量 %d ==\n", rounds, cap5)
	fmt.Printf("%-4s %-40s %-6s %-8s %-8s %-8s %-10s %-14s\n",
		"组", "链顺序", "层数", "注入", "放行", "503", "429", "恢复峰值 min/med/max")
	for _, slot := range []int{3, 4} {
		r := newRig(slot, rate5)
		var tot tally
		var peaks []int
		for k := 0; k < rounds; k++ {
			x := r.drive(300, 3*time.Second, tok)
			tot.sent += x.sent
			tot.ok += x.ok
			tot.r429 += x.r429
			tot.r503 += x.r503
			r.b.Store(true)
			o := r.drive(300, 1*time.Second, tok)
			tot.sent += o.sent
			tot.ok += o.ok
			tot.r429 += o.r429
			tot.r503 += o.r503
			r.b.Store(false)
			peaks = append(peaks, fireUntilRejected(r))
		}
		fmt.Printf("%-4s %-40s %-6d %-8d %-8d %-8d %-8d %d/%d/%d\n",
			fmt.Sprintf("G%d", slot), chainName(slot), 5, tot.sent, tot.ok, tot.r503, tot.r429,
			minInt(peaks), med(peaks), maxInt(peaks))
		fmt.Printf("      逐轮峰值: %v\n", peaks)
	}
}

func minInt(xs []int) int {
	m := xs[0]
	for _, v := range xs {
		if v < m {
			m = v
		}
	}
	return m
}

func maxInt(xs []int) int {
	m := xs[0]
	for _, v := range xs {
		if v > m {
			m = v
		}
	}
	return m
}
