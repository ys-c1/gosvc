# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合、
存活/就绪探针分离、集群级就绪失败比例闸门与四组探针周期误摘核对。

- `api/` 对外入口，`Options` 是参数声明处；`api/probe.go` 是 `/livez`、`/readyz`
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空；`probe.go` 提供三态就绪状态机、
  由 `T/P` 决定的允许同时不健康比例区间 `AllowedBand` 与比例闸门 `RatioGuard`
- `internal/httpsrv/` 把 `api.App` 适配为真实 `net/http` 处理器
- `internal/probeaudit/` 四组探针周期确定性回放 + 发布记录严格核对
- `cmd/gosvc/` 命令行演示（含 db 断开时 live/ready 对比）
- `cmd/probeaudit/` 生成 `artifacts/` 下的结果与核对报告
- `analysis/data/` 场景常量与独立发布台账；`analysis/reconcile_check.py` 独立复算
- `deploy/probes.yaml` liveness/readiness + PDB 部署示例
- `artifacts/PROBE-REPORT.md` 本次探针专项报告（区间推导、四组核对、误摘明细）

```
make test      # go vet + 全部单测（含区间数值、闸门配额、核对失败分支）
make audit     # 四组周期回放 + 发布记录核对 + Python 独立复算
make check     # test + audit
go run ./cmd/gosvc demo
```

## 探针分层与比例区间（摘要）

- `/livez` 只证明进程活着，不查依赖；依赖故障时仍 200，失败处置是重启。
- `/readyz` 跑依赖检查（超时 T），失败 503 并带明细；失败处置是摘流不重启。
- 允许同时不健康比例区间由 `ρ = T/P` 决定：`[r_lo, r_hi] = [ρ, min(1/2, F·ρ)]`，
  闸门配额 `Q = floor(r_hi·N)`。示例 T=2s：P=5s → [40%,50%]（Q=12/24）；
  P=30s → [6.7%,13.3%]（Q=3/24）。
- 四组 P=5/10/20/30s 对 16s 依赖抖动的误摘数为 12/9/0/0，
  与发布台账 24 条摘除 24/24 匹配；详见 `artifacts/PROBE-REPORT.md`。
