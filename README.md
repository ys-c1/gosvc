# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表：**空 / 占位(pending) / 有结果(done) / 已过期(expired)** 三态状态机
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `cmd/gosvc/` 命令行演示
- `cmd/reconcile/` 幂等三态并发对账实验（四组并发度 2/4/8/16 + 占位 2s 超时场景），记录写入 `artifacts/reconcile/`

```
make test
go run ./cmd/gosvc demo
go run ./cmd/reconcile            # 生成 artifacts/reconcile/{records.json,summary.md}
```

## 幂等键状态机

同键并发请求中，第一个请求原子插入**占位**并执行业务；其余请求在占位上等待
`done` 通道，owner 成功后统一复用**有结果**响应副本；业务失败（nil 或 5xx）
占位**回退到空**，等待者重新认领；占位超过 `IdemPendingTTL`（默认 2 秒）或
结果超过 `IdemTTL`（默认 60 秒）则逻辑**已过期**，回收后可重新认领。

合法迁移：`空 → 占位 → 有结果 → 已过期 → 空/占位`；占位的直接出边只有
`→ 有结果`（成功）与 `→ 空`（失败/超时回退）。占位不会被读者当作结果读走。

故障证明、迁移集合与四组并发度对账数字见 `artifacts/REPORT.md`。
