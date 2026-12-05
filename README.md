# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `internal/degrade/` 降级返回旧值的错误率、时间标记信任代价、可降级接口集合
- `cmd/gosvc/` 命令行演示
- `cmd/degrade/` 产出降级分析的 JSON / CSV / 报告

```
make test
go run ./cmd/gosvc demo
go run ./cmd/degrade          # 写 artifacts/degrade/REPORT.md 等
```

## 降级返回旧值：错误率、标记与可降级集合（`internal/degrade`）

主链路超时后返回旧缓存只保证“有响应”，没保证“数据新鲜”。本包把三件事
做成可复现的证据：

1. **错误率 = 变化率 × 缓存年龄**。一阶式 `ε_lin = λA` 是泊松精确式
   `p(A) = 1-e^{-λA}` 在 `λA→0` 的展开；λA≤0.1 时偏差 <5%，λA>1 时
   线性式已 >100%，必须换成精确式。业务对账用确定性时钟逐条判定旧值，
   与精确式偏差 <3%。
2. **加时间标记让用户自行判断，但会暴露降级**。误判率从 p̂ 降到 q·p̂，
   但每条降级响应的暴露率从 0 变 1；净信任差 `ΔT = γ(1-q)p̂ - δ`，
   临界旧值率 4%。新鲜度好的接口加标记净降信任，高旧值率接口才净增信任。
3. **可降级接口集合 = 数据可容忍陈旧的读接口数**。
   `S_A = { i | i 是 GET 读 ∧ i.Tolerance ≥ A }`，大小由谓词计数而非白名单；
   10 个接口（9 读 + 1 写）在 1m/10m/30m/60m 下集合大小为 6/6/5/3，
   `Validate` 逐接口拒绝多放（价格进 30m 集合即事故配置）与漏放。

四组年龄 × 10 接口的对账结果、错的条目的年龄/集合/占比偏差见
`artifacts/degrade/REPORT.md`，原始数据见 `artifacts/degrade/results.json`。

