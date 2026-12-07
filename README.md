# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处（含 `DrainCap` 排空硬上限，默认 60s）
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空：请求+后台任务统一排空，硬上限兜底卡死任务
- `internal/job/` 后台批量任务：登记排空、批次边界取消、半批逆序回滚
- `internal/timeout/` 主/子/单步三级超时预算，子流程强制继承父 deadline
- `internal/audit/` 审计落地、脱敏、角色兼任留痕与事务式写入
- `cmd/gosvc/` 命令行演示
- `docs/drain-cap.md` 排空硬上限取值推导（60s 的两端数字与敏感性）

```
make test
go run ./cmd/gosvc demo
```
