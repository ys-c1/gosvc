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

## 扩容冷启动与预热实验（warmlab）

三台新实例上线十秒被打满、老实例稳定：限流状态只在各实例进程内存里，
新实例冷启动时累计已消费配额为 0、令牌桶却是满的（C=1000=10R），
入池后约 10s 内以 λ=200/s 全量放行、超过服务能力 S=120/s。

- `internal/warmup/` 解析式（`ColdQuota/BurstSeconds/Overload/Interval`）
  与 1ms 步长确定性仿真；`warmup_test.go` 钉死四组 × 三台的黄金数字与区间边界
- `cmd/warmlab/` 生成四组预热时长（0/5/10/60s）的台账（100ms 窗口）与
  监控（1s 对齐桶）逐项对账，输出 `artifacts/warmup/` 与镜像 `docs/warmup/`
- `internal/mw/warmup.go` 预热门（预热期业务 503、探针放行）；
  `mw.RateLimitSeeded` 支持按 `B(Tw)=max(0,C-R·Tw)` 播种桶；
  `api.Options{WarmupSec,BucketCapacity,Now}` 把预热门与种子桶装进 `App`，
  中间件链在 `New` 时只构建一次，桶表跨请求存活

关键结论：预热可用区间 **Tw ∈ [C/R, E-b_max] = [10, 29]s**，
下界耗尽突发额度、上界被扩容生效时限 E=30s（最慢启动 b_max=1s）压住；
推荐 Tw=10s（G10 零过载，时限内容量损失 33.9%）；Tw=60s 虽零过载，
但三台 60/60.5/61s 才入池，时限内容量损失 100%。G0/G5 共 6 台次被打满，
其中 N2（入池落在 0.5s）监控各少计 50 次，详见
[`artifacts/warmup/reconciliation.md`](artifacts/warmup/reconciliation.md)。

```
go test ./internal/warmup/ -v   # 公式 + 黄金对账
go run ./cmd/warmlab            # 重新生成 artifacts/warmup 与 docs/warmup
```
