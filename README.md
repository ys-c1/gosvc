# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处；`App.Serve` 会拆分 path 上的 query 并解析到 `Req.Query`
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `internal/detail/` 订单详情：40 字段目录（`catalog.json` 单一事实源）、确定性数据、`?fields=`/`?view=` 按需投影，公共三字段 `order_no/status/total_amount` 强制保留；默认无参数仍返回全量 40 字段
- `cmd/gosvc/` 命令行演示（含详情全量 vs `view=core` 对比）
- `cmd/fieldprobe/` 字段裁剪实验探针：`measure` 出测量 JSON，`replay` 经真实中间件链出网关式访问日志
- `analysis/field_trim_proof.py` + `artifacts/report.md`：40 字段全量开销线性证明、裁剪收益、缓存组合碎片化仿真、四组字段数与网关统计对账及超标卡（`python3 -I analysis/field_trim_proof.py all`）

```
make test
go run ./cmd/gosvc demo
go run ./cmd/fieldprobe all
python3 -I analysis/field_trim_proof.py all
```
