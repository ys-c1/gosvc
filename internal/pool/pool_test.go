package pool

import "testing"

// 证明一：不探活的池子必然留存死连接，数量等于重启期间的闲置连接数。
//
// 论证：池不探活，就没有任何代码路径去询问服务端状态；
// 重启作废连接时客户端收不到通知，于是一条闲置连接在重启前被认为活着，
// 重启后仍被认为活着 —— 它死了，但池子里没有谁能发现，必然留存。
// 留存的集合恰好是重启那一刻躺在池里的闲置连接，故数量相等。
func TestNoValidationKeepsDeadConns(t *testing.T) {
	for _, size := range []int{8, 64} {
		clock := &Clock{}
		db := NewDB(clock)
		p := NewPool(db, clock, size, None, 0)

		// 重启那一刻池内全部闲置，闲置数即池大小。
		idleDuringRestart := p.Size()
		db.Restart()

		// 不探活 ⇒ 死连接全部留存，数量 == 重启期间闲置连接数。
		if got := p.DeadIdle(); got != idleDuringRestart {
			t.Fatalf("size=%d: 留存死连接=%d, 重启期间闲置=%d", size, got, idleDuringRestart)
		}
		// 池子还以为它们是活的：一条都没被移除。
		if p.Size() != size {
			t.Fatalf("size=%d: 重启后池大小=%d, 仍应为 %d", size, p.Size(), size)
		}
		// 与数据库日志对账：早高峰失败数 == 日志里重启作废数 == 闲置数。
		for i := 0; i < 4*size; i++ {
			p.Do()
		}
		if p.Failures != db.Killed || db.Killed != idleDuringRestart {
			t.Fatalf("size=%d: 失败=%d 日志killed=%d 闲置=%d, 三者应相等",
				size, p.Failures, db.Killed, idleDuringRestart)
		}
	}
}

// 证明一的边界情形：重启时部分连接被借出，留存死连接只等于闲置的那部分。
func TestDeadConnsEqualIdleCountDuringRestart(t *testing.T) {
	clock := &Clock{}
	db := NewDB(clock)
	p := NewPool(db, clock, 8, None, 0)

	// 借出 3 条（重启时在业务手里，不在池里）。
	borrowed := []*Conn{p.checkout(), p.checkout(), p.checkout()}
	idleDuringRestart := p.Size() // 5
	db.Restart()
	if got := p.DeadIdle(); got != idleDuringRestart {
		t.Fatalf("留存死连接=%d, 重启期间闲置=%d", got, idleDuringRestart)
	}
	_ = borrowed
}

// 证明二：取连接时探活比定时探活更省，代价是每次取用多一次往返。
//
// 取出时探活成本 = 请求数 R（每次取用恰好一次往返）；
// 定时探活成本 = 池大小 N × 空闲时长 T / 间隔 I，与有没有请求无关。
// 取出时更省 ⟺ R < N·T/I，夜间低流量下恒成立，且空闲越久、池越大，定时越亏。
func TestCheckoutProbeCheaperThanPeriodic(t *testing.T) {
	for _, idle := range []int64{1800, 21600} { // 30 分钟、6 小时
		for _, size := range []int{8, 64} {
			reqs := 4 * size
			onCheckout := Run(Scenario{Size: size, IdleSec: idle, Requests: reqs, Interval: 60, Strategy: OnCheckout})
			periodic := Run(Scenario{Size: size, IdleSec: idle, Requests: reqs, Interval: 60, Strategy: Periodic})

			// 两种做法都零失败，比较的是纯成本。
			if onCheckout.Failures != 0 || periodic.Failures != 0 {
				t.Fatalf("idle=%d size=%d: 探活后仍有失败 co=%d pd=%d", idle, size, onCheckout.Failures, periodic.Failures)
			}
			// 取出时：稳态每次取用恰好一次往返；
			// 另加故障后排干死连接的一次性开销，每条死连接一次，上界为池大小。
			if onCheckout.Pings < reqs || onCheckout.Pings > reqs+size {
				t.Fatalf("idle=%d size=%d: 取出时探活往返=%d, 应在 [%d, %d]",
					idle, size, onCheckout.Pings, reqs, reqs+size)
			}
			// 定时：池大小 × 空闲时长 / 间隔，与请求量无关。
			wantPeriodic := size * int(idle/60)
			if periodic.Pings != wantPeriodic {
				t.Fatalf("idle=%d size=%d: 定时探活往返=%d, 应为 %d", idle, size, periodic.Pings, wantPeriodic)
			}
			// 夜间低流量：R < N·T/I，取出时更省。
			if onCheckout.Pings >= periodic.Pings {
				t.Fatalf("idle=%d size=%d: 取出时(%d) 应比定时(%d)省", idle, size, onCheckout.Pings, periodic.Pings)
			}
		}
	}
}

// 证明三：探活策略的可用做法数等于探活时机数。
func TestStrategyCountEqualsTimingCount(t *testing.T) {
	if got, want := len(Strategies()), len(Timings); got != want {
		t.Fatalf("做法数=%d, 时机数=%d, 应相等", got, want)
	}
	for i, tm := range Timings {
		if Strategies()[i] != Strategy(i+1) {
			t.Fatalf("时机 %s 没有对应做法", tm.Key)
		}
	}
}

// 四组实验（空闲 30 分钟/6 小时 × 池大小 8/64）与数据库日志对账。
// 不探活与归还时探活：失败数 == 日志 killed；取出时与定时：零失败。
func TestFourGroupsReconcileWithDBLog(t *testing.T) {
	for _, idle := range []int64{1800, 21600} {
		for _, size := range []int{8, 64} {
			for _, st := range append([]Strategy{None}, Strategies()...) {
				r := Run(Scenario{Size: size, IdleSec: idle, Requests: 4 * size, Interval: 60, Strategy: st})
				switch st {
				case OnCheckout, Periodic:
					if r.Failures != 0 {
						t.Fatalf("idle=%d size=%d %s: 失败=%d, 应为 0", idle, size, st, r.Failures)
					}
				case None, OnReturn:
					// 归还时探活抓不到"闲置期间死在池里"的连接，与不探活同样失败。
					if r.Failures != r.Killed {
						t.Fatalf("idle=%d size=%d %s: 失败=%d, 日志killed=%d, 应相等",
							idle, size, st, r.Failures, r.Killed)
					}
				}
			}
		}
	}
}
