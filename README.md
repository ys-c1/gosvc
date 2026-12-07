# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `internal/audit/` 审计记录、字段脱敏，以及分级保留、冷存段、到期归档导出、时间范围只读检索与成本/可查率核算
- `cmd/gosvc/` 命令行演示

```
make test
go run ./cmd/gosvc demo
```

## 审计保留与合规检索

保留期由合规查询范围（两年）反推，并按记录类型分级：安全/资金类保留
24–36 个月（热存 90 天 + 压缩冷存 + 到期前归档），普通操作日志保留
90–365 天（默认 180 天）。到期删除前必须成功导出带校验和的归档包，
导出失败禁止删除；审计检索支持时间范围/类型/操作人过滤与游标分页，
查询走只读 `Reader`（生产接只读副本连接，不压主库事务）。

- 设计、区间与成本/可查率核算：[`docs/audit-retention.md`](docs/audit-retention.md)
- 检索接口：`GET /audit/events?from=2026-01-01&to=2026-06-01&kind=security,financial`（需租户 token）
- 核算表可复跑：`go test ./internal/audit/ -run TestReferenceScenarios -v`
