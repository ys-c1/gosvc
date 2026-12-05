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

## 跨库报表拼接证据实验室

`internal/crossreport` + `cmd/crosslab` 针对「报表同时读交易/库存/会员等库、
应用内循环拼接、无聚合层」的场景，用确定性慢查询数据集（四组库数 K=2,3,4,5、
八张报表、112 条分支慢日志）真实执行三种下发方式并仪表化连接池：

- 串行循环：单报表耗时 = 各库查询耗时之和（与 GOMAXPROCS/请求并发无关）
- 并行下发：耗时压到最慢一路 `max`，但连接占用按库数放大（C=8、K=5 时 8→40）
- 聚合层：必须走聚合层的集合 S = {R04..R08}，基数 5 = 跨库关联报表数；
  应用侧每报表只占 1 条到聚合层的连接

```
make recon     # go run ./cmd/crosslab，产物与机器核对表写入 artifacts/crossdb/
make audit     # python3 -I analysis/audit_crossdb.py 独立逐条重算并出 audit.json/md
```

主报告：`artifacts/crossdb/REPORT.md`；逐条对账：`artifacts/crossdb/reconciliation.md`；
超时明细（库数/集合/耗时偏差）：`artifacts/crossdb/timeout-cases.md`。
