# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `internal/canary/` 灰度分流：FNV 千分位权重、uid/device/session 粘性条件集、画像分层对齐（含 2pq 跳变性质测试）
- `cmd/gosvc/` 命令行演示

```
make test
go run ./cmd/gosvc demo
```

## 灰度分流一致性验证

`internal/canary` 与 `artifacts/canary_sim/simulate.py` 使用同一套 FNV-1a32 千分位分桶规则，
分别在 Go 测试与 Python 仿真中证明：不绑用户的内容哈希下，同一用户两次刷新的跳变率为 `2pq`；
绑定 uid 后跳变为 0；分层配额可对齐两版本画像。四组权重（1:9、2:8、3:7、5:5）、2000 用户、
访问日志抽查与粘性条件集（条件数 = 分流维度数 = 3）的完整报告见
`artifacts/canary_sim/report.md`。

```
python3 artifacts/canary_sim/simulate.py   # 重新生成日志、样本、results.json、图与报告
make test                                  # go vet + 全部 Go 测试（含 canary 性质测试）
```
