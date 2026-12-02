# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表（只缓存 <400 的业务结果，错误响应不缓存）
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `internal/batch/` 批量导入返回码契约：4 个结果分类 ↔ 4 条「码+结构+动作」映射（200/207/422/ErrorEnvelope），`MappingSet()` 基数由测试守护
- `cmd/gosvc/` 命令行演示
- `cmd/batchlab/` 批量导入语义证据实验室：五批×100、四组策略 vs 调用方日志、误判与重复导入账本、中间件探针

```
make test
go run ./cmd/gosvc demo
bash artifacts/returncode_lab/run.sh   # 批量导入返回码语义核验（测试 + 实验室，断言全过退出 0）
```

批量导入返回码语义的完整论证与四组对照数据见
`artifacts/batch-returncode-report.md`，机器可读证据在
`artifacts/returncode_lab/run/`（CSV/JSON/run_log.txt）。
