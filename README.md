# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/audit/` 审计事件、字段分级脱敏（等级目录/角色视图/后四位）、实体内部序号回溯与对照仿真
- `internal/health/` 健康聚合与排空
- `cmd/gosvc/` 命令行演示
- `cmd/masklab/` 分级脱敏核对工具：两版排查对照、泄露风险条数、证据导出

```
make test
go run ./cmd/gosvc demo
go run ./cmd/masklab sim       # 全量脱敏 vs 分级脱敏 × 客服/审计（默认画像排查失败 30.00% → 0）
go run ./cmd/masklab leak      # 保留字段后的泄露风险条数核对（分级两角色均为 0）
go run ./cmd/masklab evidence  # 生成 artifacts/mask-evidence/ 报告与 CSV/JSONL 证据
```

审计脱敏的字段等级、必须保留集合、角色矩阵、泄露条数与序号约定见
[`docs/audit-masking.md`](docs/audit-masking.md)；自动生成的对照报告见
`artifacts/mask-evidence/report.md`。
