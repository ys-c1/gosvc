# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `internal/bodylimit/` 请求体上限模型：按上限切片再解析、截断率曲线、区间反解、真实网关日志对账与慢连接占用实测
- `cmd/gosvc/` 命令行演示
- `cmd/bodylab/` 请求体上限四组核对实验

```
make test
go run ./cmd/gosvc demo
make bodylab        # 或 go run ./cmd/bodylab --dir artifacts/bodylab --n 10
make verify        # vet + 全量测试 + bodylab 声明检查
```

## 请求体上限评估

回答「请求体上限设多少」的实验口径见 `internal/bodylimit/` 与报告
`artifacts/请求体上限评估报告.md`，一键复现 `make bodylab`，产物落 `artifacts/bodylab/`：

- **解析行为形式化**：解析器只看到按上限 `L` 切出的前 `min(M,L)` 字节
  （`SliceAtLimit` / `ParseSliced`）。`M>L` 时报文被切断，JSON 必然不完整
  （实测错误 `unexpected end of JSON input`）。
- **四组 2×2 网格**：报文长度 `M∈{64,256} KiB` × 上限 `L∈{32,128} KiB`
  （G1=(64,32) G2=(64,128) G3=(256,32) G4=(256,128)），每组 10 条精确长度报文，
  经真实回环 HTTP 网关（`/s/<G>` 切片解析口径、`/e/<G>` 边缘 413 对照口径），
  逐请求写 `gateway-records.jsonl`，客户端独立观测写 `client-records.jsonl`，
  对账程序回读落盘记录、用独立谓词逐条复算。
- **核心结论**：四组截断次数 `[10,0,10,10]`，模型与日志偏差全 0；上限超过
  最大合法报文长度 `M_max=256 KiB` 后成功率饱和（`L≥256KiB` 合法流量截断率为 0），
  再调大只线性延长慢速超限请求的连接占用（真实定速套接字实测：切点占用 ≈ `L/bps`，
  上限 256→1024 KiB 使同一 2MiB 慢请求占用 1.0s→4.0s）。
- **搭配区间**：零合法截断要求 `L ≥ M_max`（区间下界由最大合法报文长度决定），
  上界由慢客户端速率 × 占用预算与内存/并发预算反解；示例预算下区间
  `[256 KiB, 512 KiB]`，推荐取下界 `L*=256 KiB`。
- 结构化结果：`reconciliation.json`（10 项声明检查）、`reconciliation.md`、
  `groups.csv`、`gateway-records.csv`、`occupancy.json`、`interval-scan.json`，
  实验文本 `artifacts/bodylab.txt`。
