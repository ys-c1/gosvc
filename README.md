# gosvc

进程内 HTTP 风格服务骨架：路由、中间件链、幂等键、事务单元、健康聚合与优雅停机。

- `api/` 对外入口，`Options` 是参数声明处
- `internal/model/` 请求、响应、上下文
- `internal/router/` 方法+路径分发，支持 `:name`
- `internal/mw/` 恢复、请求号、租户鉴权、令牌桶限流
- `internal/idem/` 带 TTL 的幂等表
- `internal/tx/` 顺序执行、逆序补偿
- `internal/health/` 健康聚合与排空
- `internal/logx/` 请求日志落盘路径（与展示层分离）
- `internal/mask/` 脱敏字段集合、落盘前脱敏与日志抽样验证
- `internal/render/` 展示层脱敏
- `cmd/gosvc/` 命令行演示

```
make test
go run ./cmd/gosvc demo
```

## 日志脱敏

审计整改：请求日志落盘前按字段集合脱敏，集合 = 带个人属性且无排查价值的字段。
示例字段十二个，其中敏感六个：

| 组 | 个人属性 | 排查价值 | 示例字段 | 落盘策略 |
|----|---------|---------|---------|---------|
| A | 有 | 无 | name, bank_card, email, address | 打星（必须脱敏的集合） |
| B | 有 | 有 | id_card, phone | 哈希，可检索不留明文 |
| C | 无 | 有 | order_id, trace_id, idem_key, tenant | 保留明文 |
| D | 无 | 无 | client_ver, referer | 保留明文 |

证据链见 `api/logaudit_test.go`：展示层脱敏管不到落盘、入口统一脱敏误伤排查字段、
按集合脱敏后抽样验证四组明文条数，残留会报出字段、行号与条数偏差。
