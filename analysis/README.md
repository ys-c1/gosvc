# 详情接口 40 字段全量返回 vs 按需裁剪 —— 可复现实验

对应任务：详情接口写死返回 40 个字段、主前端只用 3 个，流量与序列化浪费；
要求证明全量开销与字段数成正比且与用量无关、证明裁剪省流量、量化缓存按
字段组合碎片化的代价、定出各端公共字段集合（示例 40 字段 / 公共 3 个），
并把四组字段数的响应大小与网关统计对账、写出超标组的字段数/集合/占比偏差。

## 运行

```bash
python3 -I analysis/field_trim_proof.py all       # go -> proof -> analyze 一键复现
# 或分阶段：
python3 -I analysis/field_trim_proof.py go        # 调 Go 探针+基准，刷新 Go 产物
python3 -I analysis/field_trim_proof.py proof     # 线性/用量无关/公共集/节省/缓存仿真
python3 -I analysis/field_trim_proof.py analyze # 只读网关日志+测量，出对账表
```

- Python 仅用标准库；`go` 阶段需要 Go 工具链（仓库无第三方依赖，Go 1.26 实测；
  go.mod 声明 go 1.21）。无 `go` 时自动复用 `artifacts/` 中已有的 Go 产物。
- 固定随机种子 `20261203`；字段值由 `internal/detail/render.go` 的确定性
  xorshift 生成器按 `(字段, 订单 id)` 派生，字节数跨运行逐次一致；耗时类数字
  有正常抖动，断言只对字节/结构/统计关系设硬阈值。

## 代码与事实源

| 路径 | 作用 |
|---|---|
| `internal/detail/catalog.json` | **单一事实源**：40 字段元数据（类别/公共标记/kind）、5 个端用量矩阵、四组字段组、预算 B=1024 |
| `internal/detail/catalog.go` | `//go:embed` 加载目录；公共集、视图解析、`fields` 白名单 + 公共集强制并集 |
| `internal/detail/render.go` | 确定性 40 字段数据构造（含 items 明细数组等重型字段）、按选中集渲染、gzip |
| `internal/detail/handler.go` | `GET /orders/:id/detail[?fields=…|?view=…]` 处理器，非法选择 400 |
| `internal/detail/*_test.go` | 目录形状/交集=3/默认全量 40/公共集不可裁/视图计数/处理器 400 等测试 |
| `internal/detail/bench_test.go` | `BenchmarkRender{Core3,Mobile12,PC24,Full40}` 与 `BenchmarkMarshalOnly/n{3,12,24,40}` |
| `api/api.go`、`internal/model/model.go` | `Req.Query url.Values`；`App.Serve` 拆分 query 后再匹配路由 |
| `cmd/gosvc/main.go` | demo 注册详情路由并打印 full/core/badfield 三种响应 |
| `cmd/fieldprobe/main.go` | 探针：`measure` 产出 `go_measure.json`（等宽曲线/真实前缀曲线/随机子集曲线/字段权重/四组测量/用量不变性）；`replay` 经真实 `api.App` 中间件链回放 4×200 请求写 `gateway_access.jsonl` |

裁剪机制语义：

- 不带 `fields/view` → 旧行为，全量 40 字段（向后兼容）；
- `?view=core|mobile|pc|full|mini|bi` → 目录中的命名集合；
- `?fields=a,b,c` → 显式白名单，未知字段 400；
- **无论哪种选择，`order_no/status/total_amount` 三个公共字段强制保留**（与各端用量交集一致）；
- 只有选中字段进入值构造与 `json.Marshal`，未选字段不产生序列化字节。

## 口径与四组

四组字段数（题目只锚定 40 与 3，组网格为本实验设计，集合全部显式列在
`catalog.json` 与 `artifacts/comparison.md`）：

| 组 | N | 集合 | 对应 |
|---|---:|---|---|
| G1_core | 3 | 公共集 `{order_no,status,total_amount}` | 主前端（题面“只用三个”）/ `view=core` |
| G2_light | 12 | 公共 3 + 9 个移动高频字段 | 移动端 App / `view=mobile` |
| G3_wide | 24 | 公共 3 + 21 个后台/履约/金额字段（含 `items`） | PC 商家后台 / `view=pc` |
| G4_full | 40 | 目录全部字段 | 现状写死全量 / `view=full` |

另有 `mini`(8)、`bi`(18) 两个端用量集进入用量矩阵与缓存仿真；五个端用量
集合的交集由断言锁定为恰好公共 3 个。

预算标准（实验确立的网关规范口径）：单响应未压缩 body 预算 **B=1024 B**，
合规按网关统计 **p95 ≤ B** 判定（同时报告均值偏差与逐请求超标率）。

## 产物（../artifacts/）

| 文件 | 内容 |
|---|---|
| `report.md` | 中文主报告（对题面五项要求的直接回答 + 全部数字与结论） |
| `go_measure.json` | Go 探针原始测量：三条字段数曲线、40 字段权重、四组字节/gzip/耗时、用量不变性 |
| `go_bench.txt` | `go test -bench` 原始输出（端到端 Render 与 MarshalOnly） |
| `gateway_access.jsonl` | 网关式访问日志 800 条（ts/request_id/group/fields/field_count/item_id/status/body_bytes/gzip_bytes/latency_us） |
| `proof_result.json` | 28 项自动断言（proof 24 + analyze 4）、线性拟合、节省测算、缓存结论摘要 |
| `cache_fragmentation.json` / `.md` | LRU 碎片化仿真全量数据与表（C=1/4/6/16/64/256 × 容量 2000/4000 + 规范对象缓存对照） |
| `comparison.csv`（UTF-8-BOM）/ `comparison.md` / `comparison_summary.json` | 四组响应大小 ↔ 网关统计对账、加法模型偏差、预算合规与超标卡（N/集合/占比偏差） |

## 数据来源声明

工作区初始只有 `gosvc` 骨架与 `artifacts/workspace.json`，没有现成网关统计或
详情接口代码。本实验在仓库内**新增了真实的详情接口与裁剪机制（Go 代码 +
测试 + 基准）**，网关统计由 `cmd/fieldprobe replay` 经真实服务中间件链回放
产生（JSONL，字段与网关 access log 同构）；线性/缓存等证明由
`field_trim_proof.py` 对这些实测产物做计算与仿真。所有数字均来自上述程序
实际运行输出，固定种子可重放；若后续拿到真实网关日志，可把同构 JSONL 放到
`artifacts/` 后复用 `analyze` 的聚合对账口径。
