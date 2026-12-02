# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `internal/startup/` 启动顺序模型：无依赖时的首次失败率、等待依赖就绪的代价、启动探活条件集合
- `cmd/gosvc/` 命令行演示
- `cmd/startupreport/` 四组依赖启动耗时对照报告

```
make test
make report   # 生成 docs/startup-report.md
go run ./cmd/gosvc demo
```

## 启动顺序

容器同启时定时任务可能先于依赖就绪触发。设任务首次触发时刻 F ~ U[0,W)，
强依赖耗时固定为 d_i，无启动依赖时首次执行失败当且仅当 max_i d_i > F，
故失败率 = min(1, max_i d_i / W)。等待依赖就绪可把失败率压到 0，
代价是启动时间被拉到最慢依赖 max_i d_i（任务触发晚于它时不产生额外等待）。

启动探活条件集合由 `startup.NewGate` 从强依赖列表生成：每条强依赖恰好一条条件，
条件数恒等于强依赖个数；弱依赖不进入该集合。

四组对照实验（每组 3 个强依赖，耗时取 5s / 90s）见
[`docs/startup-report.md`](docs/startup-report.md)，含失败明细与启动日志抽检。
