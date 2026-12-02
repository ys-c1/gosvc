# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `cmd/gosvc/` 命令行演示

```
make test
go run ./cmd/gosvc demo
```

## 环依赖放大实验台（`internal/ringlab` + `cmd/ringlab`）

针对“两个服务互相调用、依赖成环、超时与重试把环上调用指数放大”的题面任务，
在骨架之上新增了可执行、可对账的实验台：

- `internal/ringlab/model.go` 口径与链路记录类型（四组环长 2/3/4/5、圈数=环长、超时 1s、每跳 2 次尝试）
- `internal/ringlab/ring.go` 环拓扑、可异步化边判据、三色 DFS 消环证明
- `internal/ringlab/recurrence.go` 指数递推闭式计数 `N_e=2^L−1`、`N=L(2^L−1)` 与 L=2..10 扫描
- `internal/ringlab/ledger.go` 链路台账确定性展开、JSONL 落盘与回读聚合、放大树完整性
- `internal/ringlab/async.go` 真实超时/重试同步客户端 + 异步总线（队列、worker、幂等去重、投递重试、优雅排空）
- `internal/ringlab/reconcile.go` / `markdown.go` / `report.go` 回读复算、C01..C12 声明检查与对账报告
- `cmd/ringlab/` 入口；产物在 `artifacts/ringlab/`（`link-records.jsonl`、`cut-records.jsonl`、
  `edge-counts.csv`、`groups.csv`、`length-scan.csv`、`realtime-check.json`、
  `async-demo.json`、`reconciliation.json`、`reconciliation.md`、`verify.py`）
- 完整证明与工程方案见 `docs/ring-cycle.md`

```
make test        # vet + 全部单测（含 ringlab 不变量、异步总线、超时重试）
make lab         # 以题面口径（真实 1s 超时）重跑实验并刷新 artifacts/ringlab/
make audit       # 独立 Python 审计器逐条复算落盘记录（104 项检查）
```

关键结论：环上每圈每边调用数按 `c_{j+1}=2·c_j` 指数增长；四组（L=2/3/4/5）
台账 6/21/60/155 条与闭式逐条一致，相对线性基线偏差 +2/+12/+44/+130；
删除任意一条边 DFS 即无环；必须断开的边集合恰为环上可异步化边集合
（G1=[e1]、G2=[e1,e2]、G3=[e1,e3]、G4=[e1,e3,e4]），断边改异步后
同步面记录降至 2/2/4/4，放大反馈被消除。

