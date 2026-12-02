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

## 金额单位同名歧义分析（元 → 分）

`analysis/REPORT.md` 是一份完整的证明与对账报告：老接口金额字段以元为单位、新接口同名改以分为单位，报告形式化证明了“同名不同义必然出错、错误条数等于跨版本调用次数”，证明改字段名消歧但硬改名破坏老调用方、过渡期必须双写的字段集合为 `{amount, refund_amount}`（两个语义变更字段），并用四组调用方 × 两字段的确定性日志与对账台账比对，列出三条不一致行（`caller-order-legacy/amount` +50.0%、`caller-ops-gateway/refund_amount` +20.0%、`caller-dw-sync/amount` +9.1%）。

核心逻辑在 `internal/amountv/`（带测试），复现：

```
make test
make recon
```
