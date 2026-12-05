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

## 过载分级与降级顺序证据实验室（`internal/overload` + `cmd/overloadlab`）

针对「过载时所有接口一起变慢、核心与非核心共用一条资源池、最后数据库先倒」的命题，
用确定性时间步进仿真（固定种子、无外部依赖）实跑 37 个场景，回答：

1. **不分级时最先崩的是共享下游 DB，与接口重要性无关**：DB 连接池 5ms 占满、
   55ms 排队越临界、1s 崩塌，早于首个核心错误（217ms）；3× 下 N=6 六域错误率
   0.794–0.799 齐平（极差 0.5pp），错误占比≈流量占比（偏差≈0pp）；
   交换核心/非核心重要性标签后逐域计数完全一致。
2. **按级限流 + 降级集保住核心，代价是非核心整体不可用**：分级四档（含 3×）
   核心全窗 5xx=0、稳态可用率 100%，DB 全程未崩塌；3× 稳态 N=6 的 3 个、
   N=20 的 10 个非核心域被 100% 整域摘除。
3. **降级顺序集合 D_N 的基数 = 可独立降级能力域数 N**：示例 N=6 与 N=20；
   四档激活前缀 k 序列分别为 `[0,1,2,3]` 与 `[0,1,4,10]`，3× 恰摘完全部非核心。
4. **四组过载程度（1/1.5/2/3×）错误率与监控逐条核对**：监控秒级聚合与引擎
   总账在 474 个场景×域组合、3 318 个计数格子上零差异，16 主格错误率偏差 0.0000pp；另有独立 M/M/c
   解析对照。
5. **核心被拖垮三要素**：N=6 越限程度 1.75×（核心错误 65.9%，该档仅需摘
   `d0-rec`），N=20 为 2.0×（64.0%，需摘前 4 域）；3× 核心错误率 79.8%/75.7%，
   错误占比−流量占比偏差 +0.01pp/−0.06pp。

```
make recon     # go run ./cmd/overloadlab，产物写入 artifacts/overload（含 checks.json 38 项自检）
python3 analysis/make_charts.py   # 生成 artifacts/overload/figures/fig1..6.png
make audit     # python3 -I analysis/audit_overload.py 独立审计，16 项检查
make verify    # test + recon + charts + audit 一键复现
```

主报告：`artifacts/overload/REPORT.md`；四档监控核对：`artifacts/overload/reconciliation.md`；
核心三要素：`artifacts/overload/core-drag.md`；独立审计：`artifacts/overload/audit.md`；
机器表格：`artifacts/overload/tables.md`。
