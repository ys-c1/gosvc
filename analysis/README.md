# analysis/ —— 连点两次幂等键分析：证明、规则集合与四组对账

对应任务：用户连点两次提交生成两个订单、客服只能手动合并；幂等键用请求里的时间戳，
两次点击时间不同、键自然不同。要求证明时间戳键必然失效且失效比例等于间隔分布落在
键变化区间内的比例，证明业务单号能去重但要先取号（多一次往返），定出与可用业务唯一
标识数等基数的键来源规则集合，并用四组点击间隔（示例 200ms 与 5s，每组客户 1000）
的重复单量与订单日志对账，写出重复项的间隔、规则与占比偏差。

## 运行

```bash
make test          # go vet ./... + go test ./...（internal/keysrc 的 9 个测试钉死全部头条数字）
make recon         # = genclickdata + idemrecon，确定性重建数据与全部产物
# 或分步：
go run ./analysis/cmd/genclickdata    # 读 data/click-scenario.json → data/click-pairs.jsonl（4000 对）+ identifier-catalog.json
go run ./analysis/cmd/idemrecon       # 真实 api.App + idem.Store 跑矩阵 → data/order-log-timestamp-ms.jsonl + out/*
```

纯标准库 + 仓库内 `gosvc` 包，无第三方依赖、无网络。固定随机种子 `20261206`，
重复运行数据逐字节一致（`TestCheckedInPairsMatchGeneration` 守 drift）。

## 口径

- 四组间隔：G1 固定 **200ms**（题面示例短间隔）；G2 均匀 100–900ms（公式 Q=0.50）；
  G3 固定 **5000ms**（题面示例长间隔）；G4 55% 均匀 120–400ms + 30% 均匀 400–1500ms
  + 15% 均匀 1500–8000ms 的真实混合分布（Q≈0.5439）。每组 **N=1000** 客户，共 4000 个连点会话。
- 主运行键 = 毫秒时间戳桶 `legacy:ts:{tenant}:{unix_milli}`（题面现状），每组一个全新
  `api.App`（独立幂等表/订单台账），两次点击都真实经过路由、恢复、请求号、租户鉴权、
  令牌桶限流中间件链与 `idem.Store.Do`。
- 公式实验键 = 秒级取整 `...:{unix_seconds}`；每对用独立 `idem.Store` 评估，隔离跨客户碰撞，
  专门检验单对机制与 `Q=∫min(δ/r,1)dF`。
- 四条业务规则各跑四组共享表矩阵：`rule-order-no`（先调 `/orders/numbers` 取号，每会话
  额外 1 次往返）、`rule-submit-token`、`rule-content-fingerprint`、`rule-cart-id`。
- 占比偏差 =（实测重复占比 − 理论 Q）×100，单位 pp；z 为相对二项期望 N·Q 的标准化偏差。

## 产物

| 路径 | 内容 |
|---|---|
| `REPORT.md` | 主交付报告：两个证明、规则集合、四组对账、锚点明细、落地接线与局限 |
| `data/click-scenario.json` | 显式场景规格（四组、种子、题面参数 200/5000/1000、粒度/TTL） |
| `data/click-pairs.jsonl` | 生成的 4000 个连点会话（精确毫秒时刻、间隔、四个业务标识、提交体） |
| `data/identifier-catalog.json` | 4 个业务唯一标识目录与 4 条键规则（基数恒等式） |
| `data/order-log-timestamp-ms.jsonl` | 主运行订单日志 8000 行（每笔实际创建的订单，含键/订单号/客户/组） |
| `out/metrics.json` | 全部结构化数字：三方勾稽、24 格矩阵、秒级实验、锚点、往返成本 |
| `out/reconciliation-table.md` | 四组主对账表（预测=Store=日志，4000 三方相等） |
| `out/coarse-key-table.md` | 秒级公式验证表（184/481/1000/558 与偏差、z） |
| `out/rule-set-table.md` | 4 规则目录 + 16 格实测（全部 1000 命中/1000 单） |
| `out/duplicate-rows.md` | 题目硬性要求的重复明细：间隔 · 规则 · 占比偏差 + 200ms/5s 锚点客户 |
| `out/duplicate-events.jsonl` | 4000 条重复事件全量明细（间隔/新旧键/两订单/四规则结果/组偏差） |
| `out/coarse-pair-results.jsonl` | 秒级实验 4000 条逐对结果（键是否发散、是否命中、条件概率） |
