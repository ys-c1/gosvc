package bench

import (
	"testing"
	"time"

	"gosvc/internal/mw"
)

// 虚拟时钟压测与真实墙钟压测应给出相同量级的拒绝次数。
// 用短窗口、低速率把真实压测控制在亚秒级，避免拖慢常规测试。
func TestRealtimeMatchesVirtual(t *testing.T) {
	if testing.Short() {
		t.Skip("真实压测在 -short 下跳过")
	}
	l := mw.Limit{Rate: 50, Burst: 200} // 突发 4 秒
	d := 5 * time.Second
	load := 200.0 // 4× 速率，5 秒内共 1001 次到达，超出 C+rT=450 之后开始拒绝

	virtual := Run("v", l, load, d)
	real := Realtime("r", l, load, d)
	t.Logf("虚拟  %s", virtual)
	t.Logf("真实  %s", real)

	// 相对偏差以解析预测为基准。真实压测受调度抖动影响，允许 10% 的窗口误差。
	want := float64(virtual.Rejected)
	if want < 20 {
		t.Fatalf("样本太少，压测设计应产生足够拒绝：%v", want)
	}
	if diff := float64(real.Rejected) - want; diff < -0.1*want || diff > 0.1*want {
		t.Fatalf("真实拒绝 %d 与虚拟 %d 偏差超过 10%%", real.Rejected, virtual.Rejected)
	}
}
