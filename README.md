# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合、旧版在途计数 `Drain` 与连接级台账 `Tracker`
- `internal/shutdown/` 停机顺序编排（先关监听再排空）与真实回环套接字顺序证据
- `internal/drainlab/` 长轮询停机四组核对：整数毫秒虚拟时钟回放、区间解析、网关记录与对账
- `cmd/gosvc/` 命令行演示
- `cmd/drainlab/` 四组核对一键入口（产出 `artifacts/drainlab/`）
- `cmd/drainlive/` 仅跑真实套接字停机顺序证据

```
make test          # go vet + 全量测试（含真实回环 HTTP 停机演练）
make drainlab      # 四组 P{30s,600s} × D{5s,30s} 核对，生成网关记录与对账产物
make drainlive     # 真实 socket 三场景：反序漏切 / 正序成功 / 正序上限不足仍漏
make verify        # test + drainlab，声明检查全部通过才退出 0
go run ./cmd/gosvc demo
```

## 长轮询停机顺序与排空上限（本仓库新增的核对实验）

题面事故锚点：t=9.000 发请求、9.003 收包；9.050 宣布停机；9.060 仍有新长连接接入。
根因是旧 `health.Drain` 只统计显式 `Enter/Leave` 的短请求，长轮询不进计数，且停机流程
没有先关闭监听——宣布之后监听窗口内建立的长连接全部落在拆连截止之后被强切。

结论与数字（`make drainlab` 可复算，产物在 `artifacts/drainlab/`，完整报告在
`artifacts/停机排空分析报告.md`，命题证明见 `docs/shutdown-drain.md`）：

1. **顺序命题**：停机必须「宣布/摘流 → 关监听 → 排空全部连接台账」。反序时监听在排空
   窗口内仍接受新连接，而 P≫剩余窗口的长轮询必然被切；`internal/shutdown` 的真实
   回环实验 L1 观测到宣布后接入的长轮询在 D=180ms（P=500ms）处收到 EOF、拿不到 200。
2. **上限反解**：零漏接要求 `D* ≥ max_i(a_i+P_i−T0)+δ`，最坏由最长轮询 `P_max` 决定，
   不是平均时长。混合舰队 9×30s+1×600s 平均 87s、8×30s+2×600s 平均 144s，按平均定
   上限分别仍漏 1 条、2 条 600s 长连接；按 `P_max` 定上限漏 0。
3. **四组核对**（反序事故口径，网关记录漏接数，台账 10 行/组）：

| 组 | P | D | 网关记录漏接 | 区间解析 | 次数偏差(记录−计数口径) | 正序同 D | 正序+D*=P |
|---|---:|---:|---:|---:|---:|---:|---:|
| G1 | 30s | 5s | 8 | 8（Δ=0） | 8 | 2 | 0 |
| G2 | 30s | 30s | 6 | 6（Δ=0） | 6 | 0 | 0 |
| G3 | 600s | 5s | 8 | 8（Δ=0） | 8 | 2 | 0 |
| G4 | 600s | 30s | 9 | 9（Δ=0） | 9 | 2 | 0 |

四组漏接均超过一条，明细（时长/上限/偏差/请求 ID）由
`artifacts/drainlab/reconciliation.md` 第 2 节与 `reconciliation.json` 给出；
8 项声明检查（含 500 组随机台账的解析/事件交叉核对、`-race` 全量测试）全部通过。

修复接线方式见 `docs/shutdown-drain.md`：长轮询处理器进入时
`release := tracker.Acquire(id); defer release()`，停机调用
`shutdown.CloseListenerThenDrain(announce, listener, tracker, D*)`。
