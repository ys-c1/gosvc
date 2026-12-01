# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、**三段式就绪健康判定**与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处；`api/health.go` 提供 `/healthz`、`/readyz` 处理器
- `internal/model/` 请求、响应、上下文（`Resp.Headers` 可带回响应头）
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流（探针路径免鉴权/限流）
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` **三段状态机 `unknown / ready / unhealthy`**、并发依赖聚合（超时）、周期检查器与排空
- `internal/deps/` 滚动发布实测用的三项模拟依赖 `db / cache / mq`（真实时钟连接延迟）
- `internal/httpsrv/` 把进程内路由桥到真实 `net/http`，并注册带依赖闸门的下单路由
- `internal/rollout/` 四组启动耗时 × 三策略 × 50/200ms 超时的确定性滚动发布回放、判定表与发布记录核对
- `cmd/gosvc/` 命令行演示；`cmd/evidence/` 一键生成全部实证产物；`cmd/reconcile/` 独立核对

## 健康契约（三段状态，Unknown 独立成段）

就绪判定只有一条：**最近一轮依赖检查全部通过（每项在超时内返回 nil）才是 `ready`**。

| 状态 | 含义 | `/readyz` | 流量动作 |
|---|---|---|---|
| `unknown` | 进程已起、首轮检查尚未完成（Tracker 初态） | 503 + `"state":"unknown"` + `X-Ready-State: unknown` | 不接流，保留实例继续探针 |
| `ready` | 三项依赖检查全过 | 200 + `"state":"ready"` | 接流 |
| `unhealthy` | 至少一项失败/超时 | 503 + `"state":"unhealthy"` + 明细 | 摘流，进程不杀，继续轮询待恢复 |

`/healthz` 是存活探针，只表示进程活着（恒 200）；依赖故障走 `/readyz` 摘流，不触发杀实例。
把 `unknown` 并入 `ready` 会在启动窗错放流量；并入 `unhealthy` 并由发布闸门 fail-fast 处置会造成重启死循环。证据与判定表见 `artifacts/READINESS-REPORT.md`。

## 运行

```bash
make test                 # vet + 全部单测（含真实 50/200ms 时序与真实 HTTP 实测）
go run ./cmd/gosvc demo   # 现场打印 unknown ->（50/200ms 超时对比）-> ready
make evidence             # 生成 artifacts/ 下全部证据（确定性回放 + 真实时钟/HTTP 实测）
make reconcile            # 独立重读 startup-groups.json 与 release-records.json 做核对
```

`make evidence` 产出：`startup-groups.json`、`release-records.json`、`reconciliation.json/.md`、
`health-state-trace.json`、`http-rollout-live.json`、`evidence-run.json`（10 项断言全过才退出 0）。
