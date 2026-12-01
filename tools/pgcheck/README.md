# tools/pgcheck — 真实 PostgreSQL 交叉验证（可选）

`internal/reconcile` 的 MVCC 快照模型只用 Go 标准库实现，`go test ./internal/reconcile`
即可重复验证全部结论。本目录是**可选的独立交叉验证**：用真实 PostgreSQL 的
`READ COMMITTED` / `REPEATABLE READ` 实现复现同一套确定性证明与四组矩阵，
产物写入 `artifacts/pg/`（`pg-proof.json`、`pg-matrix.json`、`pg-cross-check.md`）。

本目录是嵌套 Go module（依赖 `github.com/jackc/pgx/v5`），不影响根模块
`make test` / `go test ./...`（根模块不会进入带独立 `go.mod` 的子目录）。

## 准备一个 PostgreSQL（无需 root）

本机环境没有系统 PG 时，可以下载 Ubuntu 官方 deb 并解压到用户目录：

```bash
mkdir -p /tmp/pgdl /tmp/pg18root && cd /tmp/pgdl
apt-get download postgresql-18 postgresql-client-18 libpq5 liburing2
for d in *.deb; do dpkg-deb -x "$d" /tmp/pg18root; done

export LD_LIBRARY_PATH=/tmp/pg18root/usr/lib/x86_64-linux-gnu
PGBIN=/tmp/pg18root/usr/lib/postgresql/18/bin
mkdir -p /tmp/pgsock /tmp/pgdata
$PGBIN/initdb -D /tmp/pgdata -U "$USER" --auth=trust --locale=C.UTF-8 -E UTF8 \
  -L /tmp/pg18root/usr/share/postgresql/18
$PGBIN/pg_ctl -D /tmp/pgdata -l /tmp/pg.log start \
  -o "-c unix_socket_directories=/tmp/pgsock -c listen_addresses=127.0.0.1 -p 54399 \
      -c fsync=off -c synchronous_commit=off"
```

已有 PostgreSQL 14+ 时直接用即可，通过 `PG_DSN` 覆盖连接串：

```bash
export PG_DSN="postgres://user:pass@127.0.0.1:54399/postgres?sslmode=disable"
```

## 运行

```bash
cd tools/pgcheck
GOPROXY=https://goproxy.cn,direct go mod tidy   # 仅首次/离线环境需要镜像
go run . --out ../../artifacts/pg --duration 4s
```

程序会自动 `DROP/CREATE TABLE recon_orders`（仅操作该表），依次执行：

1. 确定性证明：差 3 笔复刻 + 提前 RR 反事实；RC vs RR 区间 5 提交对照；
   查询集合 RC 跨语句漂移 2 vs RR 四查询同快照。9 条断言全部通过才退出 0。
2. 四组矩阵：2/s、20/s × RC、RR，每组 4 秒真实并发写入与约 12 轮对账，
   每轮用 `commit_seq` 台账独立核对 `observed_diff == ledger_delta`，
   并记录 RC 事务内 COUNT→明细的语句级快照漂移与 RR 双计数稳定性。
