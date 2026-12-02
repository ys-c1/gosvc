# CTI 实验：先查后插的并发重复与唯一约束兜底

完整结论与数据解读见 `../../reports/cti/README.md`。这里只说明代码结构与运行方式。

## 结构

- `main.go`：并发驱动器与两套持久层写法
  - `racy`：`SELECT EXISTS` → 业务处理 → `INSERT`，表上只有普通索引
  - `guard`：直接 `INSERT`，捕获 `23505` 后按业务键读回，表上有唯一约束
  - 四个业务键：`order_no`、`payment_ref`、`idem_key(tenant)`、`external_id(tenant)`
  - 三种相位：`natural`（到达抖动）、`barrier`（全部预检后同时插入）、`sweep`（概率-并发度扫描）
  - 每条 SQL 带 `/* cti phase=... mode=... c=... trial=... key=... req=... */` 注释，便于日志核对
- `logcheck/main.go`：解析 PostgreSQL 日志，按注释聚合 INSERT / 23505 / 成功插入，
  与 `runs.json` 中的 Go 侧观察值和表内行数逐条核对，任一不一致即非零退出
- `txdemo/main.go`：事务内冲突处理对照（裸 INSERT / ON CONFLICT / SAVEPOINT）

## 运行

```bash
# 需要 PostgreSQL，默认 DSN: host=127.0.0.1 port=54398 user=ys dbname=cti
go run . -trials 50 -jitter 20ms -biz 2ms -out ../../reports/cti/data
go run ./logcheck -runs ../../reports/cti/data/runs.json -out ../../reports/cti/data -from 0
go run ./txdemo
```

每组实验前 `main.go` 会重建 `cti_racy` 与 `cti_guard` 两张表。

## 日志配置

服务端需开启（`postgres -c ...`）：

```
log_statement=all
log_error_verbosity=verbose
log_line_prefix='%m [%p] %a '
```

`logcheck` 依赖 `LOG: ... statement:`、`ERROR: 23505`、`STATEMENT:` 三种行，
以及连接级的 `application_name`（`cti-<group>`）。
