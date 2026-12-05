# -*- coding: utf-8 -*-
"""订单表归档基准：公共配置、数据生成、冷缓存、慢查询日志。

运行方式：python3 -I bench/<script>.py （从仓库根目录执行）
数据库引擎：SQLite 3.46（环境无 MySQL/Postgres/Docker）。
机制对应：SQLite 的 rowid B-tree / 二级索引 B-tree 与 InnoDB 聚簇索引/二级索引
同为 B+ 树结构，树高随总行数增长；差异在报告中注明。
"""
from __future__ import annotations

import ctypes
import ctypes.util
import json
import os
import random
import sqlite3
import time
from datetime import datetime, timezone

# ---- 基准参数 ----------------------------------------------------------------
ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
ART = os.path.join(ROOT, "artifacts", "bench")
os.makedirs(ART, exist_ok=True)

SIZES = {"5M": 5_000_000, "80M": 80_000_000}
TENANTS = 100
STATUSES = ("CREATED", "PAID", "SHIPPED", "DONE", "CANCELLED")

# 数据均匀覆盖 3 个完整年份：2024-01-01 ~ 2027-01-01（含 36 个月）
T0 = int(datetime(2024, 1, 1, tzinfo=timezone.utc).timestamp())
T_END = int(datetime(2027, 1, 1, tzinfo=timezone.utc).timestamp())
SPAN = T_END - T0  # 秒
YEAR = 365 * 86400
MONTH = 30 * 86400

# 去年（2025）的两个标准窗口
W_1M = (  # 去年某一个月：2025-06
    int(datetime(2025, 6, 1, tzinfo=timezone.utc).timestamp()),
    int(datetime(2025, 7, 1, tzinfo=timezone.utc).timestamp()),
)
W_1Y = (  # 去年全年：2025
    int(datetime(2025, 1, 1, tzinfo=timezone.utc).timestamp()),
    int(datetime(2026, 1, 1, tzinfo=timezone.utc).timestamp()),
)

# 缓存与阈值（模拟受限 buffer pool）
CACHE_PAGES = 32000          # 4KB/页 => 128 MiB
SLOW_MS = 1000               # 慢查询阈值
TIMEOUT_MS = 3000            # 语句超时（模拟业务 statement_timeout）

DDL = """
CREATE TABLE orders (
    id         INTEGER PRIMARY KEY,          -- rowid 聚簇 B-tree
    tenant_id  INTEGER NOT NULL,
    created_at INTEGER NOT NULL,             -- unix 秒，分区/归档维度
    amount     INTEGER NOT NULL,             -- 分为单位
    status     TEXT NOT NULL
);
CREATE INDEX idx_orders_created ON orders(created_at);
CREATE INDEX idx_orders_tenant_created ON orders(tenant_id, created_at);
"""


def db_path(tag: str) -> str:
    return os.path.join(ART, f"orders_{tag}.db")


def slowlog_path(tag: str) -> str:
    return os.path.join(ART, f"slow_query_{tag}.log")


def results_path() -> str:
    return os.path.join(ART, "results.jsonl")


# ---- 数据生成（确定性、均匀分布）---------------------------------------------
def gen_rows(n: int, seed: int = 20261206):
    rng = random.Random(seed)
    for i in range(1, n + 1):
        yield (
            i,
            rng.randrange(TENANTS),
            T0 + (i * SPAN // n),          # 时间在 3 年内严格均匀
            rng.randrange(100, 1_000_000),
            STATUSES[rng.randrange(len(STATUSES))],
        )


def build_database(tag: str, n: int) -> str:
    path = db_path(tag)
    if os.path.exists(path):
        return path
    con = sqlite3.connect(path)
    con.execute(f"PRAGMA page_size=4096")
    con.execute("PRAGMA journal_mode=DELETE")
    con.execute("PRAGMA synchronous=OFF")
    con.execute("PRAGMA cache_size=-131072")  # 加载期给大缓存
    con.executescript(DDL)
    con.execute("BEGIN")
    batch = 100_000
    buf = []
    t0 = time.perf_counter()
    for row in gen_rows(n):
        buf.append(row)
        if len(buf) == batch:
            con.executemany(
                "INSERT INTO orders VALUES (?,?,?,?,?)", buf)
            buf.clear()
    if buf:
        con.executemany("INSERT INTO orders VALUES (?,?,?,?,?)", buf)
    con.commit()
    con.execute("ANALYZE")
    con.close()
    dt = time.perf_counter() - t0
    print(f"[build] {tag}: {n:,} rows in {dt:.1f}s, "
          f"{os.path.getsize(path) / 1e9:.2f} GiB", flush=True)
    return path


# ---- 冷缓存：fadvise(DONTNEED) 驱逐该文件的 OS page cache --------------------
_libc = ctypes.CDLL(ctypes.util.find_library("c"))
POSIX_FADV_DONTNEED = 4


def drop_cache(path: str) -> None:
    fd = os.open(path, os.O_RDONLY)
    try:
        _libc.posix_fadvise(fd, 0, 0, POSIX_FADV_DONTNEED)
    finally:
        os.close(fd)


def open_cold(path: str) -> sqlite3.Connection:
    """每条被测语句使用全新连接（清空 pager 缓存），缓存上限 128MiB。"""
    drop_cache(path)
    con = sqlite3.connect(path)
    con.execute("PRAGMA cache_size=%d" % CACHE_PAGES)
    con.execute("PRAGMA mmap_size=0")
    return con


# ---- 带超时的执行（sqlite3 progress handler 中断）---------------------------
class QueryTimeout(Exception):
    pass


def run_timed(con: sqlite3.Connection, sql: str, params: tuple,
              timeout_ms: int = TIMEOUT_MS):
    """返回 (状态, 耗时ms, 返回行数, 实际执行次数计数)。"""
    deadline = time.perf_counter() + timeout_ms / 1000.0

    def _tick():
        return 1 if time.perf_counter() > deadline else 0

    con.set_progress_handler(_tick, 1000)
    t0 = time.perf_counter_ns()
    timed_out = False
    rows = 0
    try:
        cur = con.execute(sql, params)
        for _ in cur:
            rows += 1
    except sqlite3.OperationalError as e:
        if "interrupted" in str(e):
            timed_out = True
        else:
            raise
    finally:
        con.set_progress_handler(None, 0)
    ms = (time.perf_counter_ns() - t0) / 1e6
    return ("TIMEOUT" if timed_out else "OK"), ms, rows


def explain(con: sqlite3.Connection, sql: str, params: tuple) -> str:
    plan = con.execute("EXPLAIN QUERY PLAN " + sql, params).fetchall()
    return " ; ".join(r[3] for r in plan)


def btree_depth(path: str) -> dict:
    """求各 B-tree 高度（叶子层=1）。

    此构建的 dbstat 无 height/parent 列（SQLite 3.48 才有 height），
    但 path 按层级编码：根 '/'、一级页 '/000/'、二级页 '/000/001/'，
    树高 = path 以 '/' 分隔出的段数最大值 + 1。
    """
    con = sqlite3.connect(path)
    try:
        con.execute("CREATE VIRTUAL TABLE IF NOT EXISTS stat USING dbstat")
        out = {}
        for name, p in con.execute(
            "SELECT name, path FROM stat WHERE pagetype IN ('internal','leaf')"
        ):
            depth = p.strip("/").count("/") + 1 if p.strip("/") else 1
            if depth > out.get(name, 0):
                out[name] = depth
        return out
    finally:
        con.close()


# ---- 慢查询日志（JSON Lines，等价于 MySQL slow_log 的关键字段）---------------
def append_slowlog(tag: str, rec: dict) -> None:
    rec = {"ts": datetime.now(timezone.utc).isoformat(), **rec}
    with open(slowlog_path(tag), "a", encoding="utf-8") as f:
        f.write(json.dumps(rec, ensure_ascii=False) + "\n")


def append_result(rec: dict) -> None:
    with open(results_path(), "a", encoding="utf-8") as f:
        f.write(json.dumps(rec, ensure_ascii=False) + "\n")
