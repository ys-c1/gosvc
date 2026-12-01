# 停机顺序与长轮询排空上限：命题、证明与接线

> 配套实验：`internal/drainlab`（四组虚拟时钟核对）、`internal/shutdown`（顺序编排与真实
> 回环套接字证据）、`cmd/drainlab` / `cmd/drainlive`。完整数据报告：
> `artifacts/停机排空分析报告.md`、`artifacts/drainlab/reconciliation.md`。

## 1. 问题模型

设宣布停机时刻为 `T0`（题面故事时钟 9.050s）。一条长轮询连接在时刻 `a` 被监听接受，
计划挂起时长为 `P`，其自然回包时刻为 `e = a + P`。停机拆连时刻为 `C`：

- 若 `e <= C`，回包在强拆前写出，请求成功（`served`）；
- 若连接已接受但 `e > C`，拆连/进程退出把连接 reset，客户端拿不到回包——**漏接**（`cut`）；
- 若请求在监听关闭后才到达，连接根本不建立，快速拒绝（`refused`），网关可重试。

旧 `internal/health.Drain` 只有一个由请求路径显式 `Enter/Leave` 驱动的 `inflight` 计数。
长轮询处理器挂起数十至数百秒且不调用 `Enter/Leave`，因此：

1. 计数在 `T0` 对长连接的可见数恒为 0（题面唯一的普通请求 9.000→9.003 已在 `T0` 前结束）；
2. `Drain.Wait` 首次轮询见 0 即返回「已排空」，给出虚假的完成信号；
3. 停机流程没有把 `StopAccepting`/关闭监听接到真实入口，监听在宣布后继续 Accept——
   题面 9.060（`T0+10ms`）仍接入的长连接就是证据。

## 2. 命题一：必须先关监听，再排空；顺序反了必然漏掉长连接

### 2.1 正确顺序冻结连接集合

正确停机序列：

```
T0   ① announce：health 置 not-ready，网关/注册中心摘流（停止新路由）
     ② listener.Close()：关闭监听套接字，内核不再接受新连接
T0+ε ③ 在【全部连接台账】Tracker 上 Wait(D)（长轮询必须 Acquire 登记）
     ④ 台账清零或到 D 后，未完成连接才允许强拆
```

步骤 ② 之后，「需要排空的连接集合」被冻结为 `T0` 时刻已建立（含 Accept 队列中即将取出）
的有限集合 `S0`。之后的排空只处理 `S0`，不存在「排空中又新来一条」的开放集合问题。

### 2.2 反序顺序的不可保证性

反序序列是 `① announce → ③ 旧计数 Wait(D)（监听仍开）→ ② 关监听 → ④ 拆连`。
令监听开放区间为 `[T0, T_close]`，反序下 `T_close ≈ T0 + D`（排空窗口结束才关），
拆连时刻 `C ≈ T_close`。对任一在窗口内到达的长轮询 `a ∈ [T0, T_close]`，漏接条件为

```
a + P > C ≈ T0 + D
⇔ P > (T0 + D) − a = D − (a − T0)。
```

题面两档 `P ∈ {30s, 600s}`、两档 `D ∈ {5s, 30s}` 满足 `P ≫ D`：即使取最靠近截止的到达
`a → T_close`，右端趋于 0，不等式仍成立；对台账中全部 `T0` 后到达的 6 条（G2）或 8~9 条
（其余组）长连接，漏接是**逐行必然**，与调度抖动无关。

用反证法表述：假设反序能保证任意长轮询零漏接，则对任意 `a < T_close` 和最长轮询
`P_max` 都要有 `a + P_max <= C`。令 `a → T_close` 且反序下 `C − T_close ≈ 0`
（关监听后立即进入拆连），得到 `P_max <= 0`，矛盾。要使该不等式成立，唯一办法是让
`T_close` 提前到 `T0`——即把「关监听」移到「排空」之前。**顺序反了不是概率性风险，
而是把一个开放的、含长寿命连接的集合交给一个看不见它们的计数器，漏接是结构必然。**

### 2.3 真实套接字佐证（`internal/shutdown/live.go`，缩小时长档）

| 场景 | 顺序 | P | D | 观测 | 结论 |
|---|---|---:|---:|---|---|
| L1 | 反序（窗口 180ms 后才关监听+强拆） | 500ms | 180ms | 宣布后发起的 LP 在 accepted 信号后建立；客户端 180ms 收到 `EOF`，无 200；关后新探测被拒 | 9.06 现象在真实 socket 上复现：宣布后接入的长连接被切 |
| L2 | 正序（T0 立即关监听，Tracker 排空 2s） | 250ms | 2000ms | 停机前在册 LP 251ms 拿到 `200`；关后全新连接被拒 | 先关监听+全量台账排空，长轮询完整回包 |
| L3 | 正序但 `D=120ms < P=500ms` | 500ms | 120ms | 到点台账仍剩 1 条，`srv.Close()` 后客户端 `EOF` | 顺序正确但上限不足仍漏——引出命题二 |

三组断言在 `go test ./internal/shutdown` 中锁定，证据原文见
`artifacts/drainlab/live-ordering.json`。

### 2.4 「宣布」为什么不能替代「关监听」

`announce`（健康检查转 down、SIGTERM 日志、`Drain.StopAccepting` 置位）只是一个
**信号**：

- 若网关仍按旧端点列表转发，流量继续到达进程；
- 若请求路径不经过 `Drain.Enter` 的门禁（长轮询端点正是如此），`draining` 标志不产生
  任何拒绝；
- 监听套接字仍在 Accept，内核继续完成三次握手。

因此宣布必须与「网关摘流 + 关闭监听/接入门禁」原子地衔接；实践中还应先从注册中心/
网关摘除并等待一个传播小窗口，再关监听，避免网关侧已发出但尚未到达的请求撞上关闭。

## 3. 命题二：排空上限由最长轮询时长反解，与平均时长无关

正序关监听后，在册集合是 `S0` 中 `a < T0` 的长连接（加普通在途请求）。零漏接要求排空
上限覆盖最大自然完成时刻：

```
D_req = max_{i ∈ S0} (a_i + P_i − T0) + δ，
```

其中 `δ` 是回包写入、调度与时钟余量（题面锚点 RTT 约 3ms，工程上取数十毫秒量级并按
部署实测调整）。在最坏到达假设下（最长轮询恰在 `T0` 前一刻建立，剩余寿命≈`P_max`），
可直接配置保守界：

```
D* = P_max + δ。
```

**为什么不能用平均时长**：排空截止是对集合中**最大**完成时刻的约束，一个 600s 长尾
连接不会被 9 条 30s 短轮询「平均掉」。`drainlab` 的混合舰队核对：

| 舰队 | 平均 P | 最大 P | 按平均定 D 的漏接 | 按最大定 D 的漏接 |
|---|---:|---:|---:|---:|
| 9×30s + 1×600s | 87s | 600s | 1（600s 那条） | 0 |
| 8×30s + 2×600s | 144s | 600s | 2（两条 600s） | 0 |

四组网格本身也是该命题的边界实验：`G2 (P=30,D=30)` 是唯一 `D=P` 的对角格，正序同上限
下战前两条长连接（剩余 29.9s、29.999s）刚好在截止前完成、漏接 0（最近一条仅余 1ms
裕量，故生产必须加 `δ`）；其余三格 `D<P`，正序同上限仍各漏 2 条战前长连接；按
`D*=P` 反解后四组漏接全 0。

## 4. 修复接线（仓库内已提供的构件）

```go
// 长轮询处理器：必须登记到连接级台账，而不是只靠短请求的 Drain 计数。
func longPollHandler(tr *health.Tracker, poll time.Duration) http.HandlerFunc {
    return func(w http.ResponseWriter, r *http.Request) {
        release := tr.Acquire(r.Header.Get("X-Conn-ID")) // 或随机 ID
        defer release()
        select {
        case <-time.After(poll):
            w.WriteHeader(http.StatusOK)
            _, _ = io.WriteString(w, "ok")
        case <-r.Context().Done():
            return
        }
    }
}

// 停机编排（internal/shutdown/order.go）：
res := shutdown.CloseListenerThenDrain(
    announce,          // 健康转 not-ready + 网关/注册中心摘流
    listener,          // 真实 *net.TCPListener（或任何 Close() error）
    tracker,           // 所有连接（含长轮询）的台账
    shutdownBound,     // = P_max + δ，而不是平均轮询时长
)
if !res.Drained {
    // 到上限仍有在册连接：记录剩余 ID 与指标，再决定强拆；强拆前应已通知网关摘除。
}
```

事故反序的等价编排 `shutdown.DrainCounterThenCloseListener(drain, announce, listener, D)`
保留在包中，仅用于对照实验与回归测试，**不得**作为生产停机路径。

## 5. 复现与回归

```bash
make test       # go vet + go test -count=1 ./...（含 500 组随机台账交叉核对、真实 socket 三场景）
make drainlab   # 生成 artifacts/drainlab/{gateway-records.jsonl,gateway-records.csv,groups.csv,reconciliation.json,reconciliation.md,live-ordering.json}
go test -race ./...
```

锁定的四组反序漏接计数为 `[G1=8, G2=6, G3=8, G4=9]`，正序同上限为 `[2,0,2,2]`，
反解上限后为 `[0,0,0,0]`；`internal/drainlab/drainlab_test.go` 与
`internal/shutdown/live_test.go` 会在这些数字被改坏时直接失败。
