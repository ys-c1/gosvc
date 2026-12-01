# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿（注意：补偿错误被吞，见下）
- `internal/ledger/` 账面与流水、对账与故障注入
- `internal/saga/` 补偿后回查、失败强制上报的补偿器
- `internal/recon/` 四组回查次数（N=0/1/3/5）对账实验
- `internal/health/` 健康聚合与排空
- `cmd/gosvc/` 命令行演示
- `cmd/recon/` 四组对账演示：`go run ./cmd/recon`

```
make test
make recon
go run ./cmd/gosvc demo
```

## 补偿失败被吞与回查修复

`internal/tx` 的 `Commit` 用 `_ = Undo()` 丢弃补偿错误、`Rollback` 除空事务外恒返回
nil，且每个补偿只调一次、不做状态回查。证据见 `internal/tx/tx_swallow_test.go`，
端到端复现（HTTP 200 但账面流水差 -100）见 `api/e2e_recon_test.go`。
`internal/saga` 的补偿器每次补偿后回查真实状态，不一致按 200ms 间隔重试，
次数用尽通过 Alert 强制上报，完整推导与四组对账数据见
[docs/recon-report.md](docs/recon-report.md)。

