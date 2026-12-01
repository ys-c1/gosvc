# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `internal/bench/` 令牌桶的确定性压测与档位反解
- `cmd/gosvc/` 命令行演示

```
make test
go run ./cmd/gosvc demo
go run ./cmd/gosvc tiers
```

## 档位与限流

白名单把租户分成三档，档位只改限流速率，容量固定为速率的 `BurstFactor` 倍（默认 5）：

| 档位 | 速率 | 容量 | 容量/速率 | 瞬时突发 |
| --- | --- | --- | --- | --- |
| basic | 5/s | 25 | 5s | 25 |
| standard | 20/s | 100 | 5s | 100 |
| premium | 100/s | 500 | 5s | 500 |

`Options.TierRates` / `Options.TenantTier` 声明档位，`Options.Limit` 据此给出桶参数。
未列入白名单的租户退回 `RatePerSec` 默认档。

压测模型（`internal/bench`）：窗口 `T` 内到达 `S` 个请求，桶从满容量开始，
放行 `min(S, C+rT)`，拒绝 `max(0, S−C−rT)`。

- 同容量不同速率：短窗口两侧都未被压满，拒绝数同为 0，突发表现趋同；
  持续压力下放行量差 `Δr·T`。
- 反序档（高速率小容量 vs 低速率大容量）在 `T* = −ΔC/Δr` 处拒绝数完全相同（别名）；
  同序档（如全部 `C=5r`）无别名，可区分集合随时长单调变宽。
- 单次压测只能定出 `C+rT` 一条方程；跨两个时长才能同时反解速率与容量。
