# 订单表归档基准（bench/）

用等规模实测验证：查询耗时与表总行数的关系、归档对热表规模的压制、
归档边界条件集合，以及慢查询日志逐条核对。

## 环境与方法

- 引擎：SQLite 3.46（本机无 MySQL/Postgres/Docker）。其 rowid B-tree 与
  二级索引 B-tree 和 InnoDB 聚簇/二级索引同为 B+ 树，树高随总行数增长的
  机制一致；差异见 `REPORT.md`。
- 规模：500 万行（0.29 GiB）与 8000 万行（4.86 GiB），数据均匀覆盖 3 年。
- 冷查询：`posix_fadvise(DONTNEED)` 驱逐 OS page cache + 全新连接，
  pager 缓存上限 128 MiB（模拟受限 buffer pool）。
- 阈值：慢查询 1000 ms，语句超时 3000 ms（progress handler 中断）。
- 慢查询日志：SQLite 无内置 slow log，用 JSONL 等价采集器
  （`slow_query_*.log`），字段对齐 MySQL slow_log 的关键项。

## 脚本与产物

| 脚本 | 作用 | 产物 |
|---|---|---|
| `common.py` | 建库、数据生成、冷缓存、计时、慢日志 | `orders_*.db` |
| `phase1_rows_vs_match.py` | 主矩阵 + C1/C2/C3 对照 | `results.jsonl`、`slow_query_*.log` |
| `phase2_archive.py` | 归档拆分 + 跨期 UNION ALL 逐行核对 | `phase2.json`、`orders_80M_archived.db` |
| `phase3_boundary.py` | 归档边界条件集合（1/2 维正确，3 维反例） | `phase3.json` |
| `phase4_reconcile.py` | 四组矩阵与慢日志逐条核对、超时明细 | `phase4_reconcile.json` |
| `make_report.py` | 汇总 Markdown 报告 | `REPORT.md` |
| `make_charts.py` | 自包含 HTML/SVG 可视化 | `charts.html` |
| `run_all.py` | 一键顺序执行全部阶段 | — |

复跑：`python3 -I bench/run_all.py`（库已存在则跳过重建）。
所有读取外部数据的 Python 均以 `-I` 隔离模式运行。
