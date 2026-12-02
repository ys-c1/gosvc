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

## 位点提交时机核验

针对「先提交位点再处理导致失败即完成」的账单重复/丢失问题，仓库附带一套可复现核验：

- 报告：`artifacts/位点提交时机核验报告.md`（两条顺序定理的证明、`|提交时机集合|=处理阶段边界数=4`、四组 N=10000 × 失败率 1%/20% 的逐条日志对账与偏差）
- 实验室：`bash artifacts/offset_lab/run.sh`（Python 标准库，133 项断言；产物在 `artifacts/offset_lab/run/`）
- Go 参考实现与不变量测试：`internal/consume/`（`make test` 含万条四组恒等式）
