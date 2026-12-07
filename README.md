# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/audit/` 审计：实体内部单调序号、跨重启水位、独立提交、对账导出
- `internal/health/` 健康聚合与排空
- `cmd/gosvc/` 命令行演示
- `cmd/auditcheck/` 审计错序核对工具（仿真、参数网格、CSV 导出与核对）

## 审计排序约定

并发写同一实体时落库顺序不等于真实发生顺序，时间戳还会同分辨率打平，
因此审计回溯不能依赖时间戳。每条审计记录必须携带：

| 字段 | 职责 |
| --- | --- |
| `entity_type` + `entity_id` | 序号单调域：序号只在同一实体内单调 |
| `seq` | 实体内严格单调递增主排序键（从 1 开始，允许有洞） |
| `occurred_at` | 事件发生时刻（UTC 纳秒），仅辅助/跨实体时间线 |
| `event_id` | 全局唯一事件号，幂等去重与对账，不参与主排序 |

回溯与导出统一 `ORDER BY entity_type, entity_id, seq`。

- **不做全局单调**：全局锁会把不同实体的水位 CAS 串行化，基准测试中
  8 实体分散写入下吞吐降至约 1/8（见 `BenchmarkGlobalSequencer`）。
- **跨重启延续**：`FileSeqStore` 原子落盘高水位，重启读回后续号，
  不从 0 重编；`Bootstrap` 支持用历史审计最大序号回填。
- **与业务事务分开提交**：事件先入事务级 `Outbox`，业务提交后再写
  独立审计 Sink；业务回滚走 `FlushIndependent`，主库回滚带不走审计。
- **可导出对账**：`ExportCSV/ExportJSONL` 按排序键稳定排序输出。

```
make test
go run ./cmd/gosvc demo
go run ./cmd/auditcheck sim       # 两版方案错序对照（默认画像错序行 21.87%）
go run ./cmd/auditcheck grid      # 参数网格扫描
go run ./cmd/auditcheck export    # 导出带/不带序号两份 CSV 证据
go run ./cmd/auditcheck check <csv>
```
