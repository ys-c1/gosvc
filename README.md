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

## 连点两次与幂等键来源分析（时间戳键失效 → 业务单号去重）

`analysis/REPORT.md` 是完整的证明与对账报告：用户连点两次提交生成两个订单、客服只能手动合并，
根因是幂等键用了请求里的时间戳——报告形式化证明了“键含时间（毫秒精度）时两次点击键必然不同、
必然失效”，失效比例等于重复间隔分布落在键变化区间内的比例 `Q = ∫ min(δ/r,1) dF(δ)`；
证明改用业务单号可去重但前端必须先取号（每会话多一次往返）；并定出键来源规则集合
`{order_no, submit_token, content_fingerprint, cart_id}`，规则数 **4** 等于可用业务唯一标识数 **4**。

四组点击间隔（G1 固定 200ms、G2 均匀 100–900ms、G3 固定 5000ms、G4 混合分布，每组 1000 客户）
用仓库真实 `api.App` + `internal/idem.Store` 实跑并与订单日志勾稽：毫秒时间戳键下 4000/4000 对全部
重复（日志 8000 行 = 4000 对 ×2），三方计数完全相等；四条业务规则在 16 个格子里全部 1000/1000 去重。
秒级粗键公式实验的实测偏差为 G1 −1.60pp（184/1000 vs 理论 200）、G2 −1.90pp（481 vs 500）、
G3 0.00pp（1000 vs 1000）、G4 +1.41pp（558 vs 543.9），均在二项抽样涨落内。

核心逻辑在 `internal/keysrc/`（带 9 个测试，数字被测试钉死），复现：

```bash
make test     # vet + 全部测试（含命题、规则基数、端到端对账数字）
make recon    # 生成 analysis/data/click-pairs.jsonl 与订单日志，刷新 analysis/out/ 四张表与 metrics.json
```
