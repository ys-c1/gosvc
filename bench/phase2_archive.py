# -*- coding: utf-8 -*-
"""阶段二：归档压住热表规模；跨期查询必须合并热表与历史表两次结果。

基于 80M 库做行级拆分（模拟在线归档：INSERT...SELECT 到历史表后删除热表行）：
  归档边界 B = 2026-01-01T00:00:00Z
  orders_history：created_at <  B（2024+2025，约 2/3 行，只读）
  orders        ：created_at >= B（2026，约 1/3 行，热表）
并保留 orders_all 作为归档前单表参照，用于逐行正确性核对。

验证三组查询：
  Q1 热窗口（2026 某月）：只打热表，规模变小后耗时下降
  Q2 历史窗口（2025 某月/全年）：只打历史表
  Q3 跨边界窗口（2025-12 ~ 2026-03）：必须 UNION ALL 合并两次结果，
     与原单表查询结果逐行比对（行数、金额合计、校验和）。
"""
from __future__ import annotations

import json
import os
import sqlite3
import sys
import time
from datetime import datetime, timezone

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import common  # noqa: E402


def ts(y, m, d):
    return int(datetime(y, m, d, tzinfo=timezone.utc).timestamp())


BOUNDARY = ts(2026, 1, 1)
W_HOT = (ts(2026, 6, 1), ts(2026, 7, 1))      # 2026-06 一个月
W_CROSS = (ts(2025, 12, 1), ts(2026, 3, 1))   # 横跨归档边界

RANGE_SQL = (
    "SELECT id, tenant_id, created_at, amount, status "
    "FROM orders WHERE created_at>=? AND created_at<?"
)
HIST_SQL = (
    "SELECT id, tenant_id, created_at, amount, status "
    "FROM orders_history WHERE created_at>=? AND created_at<?"
)
UNION_SQL = (
    "SELECT id, tenant_id, created_at, amount, status FROM ("
    "  SELECT * FROM orders WHERE created_at>=? AND created_at<?"
    "  UNION ALL"
    "  SELECT * FROM orders_history WHERE created_at>=? AND created_at<?"
    ") ORDER BY created_at, id"
)
ORIG_SQL = (
    "SELECT id, tenant_id, created_at, amount, status "
    "FROM orders_all WHERE created_at>=? AND created_at<? "
    "ORDER BY created_at, id"
)


def archive() -> str:
    src = common.db_path("80M")
    dst = common.db_path("80M_archived")
    if os.path.exists(dst):
        return dst
    t0 = time.perf_counter()
    with open(src, "rb") as fi, open(dst, "wb") as fo:
        while True:
            b = fi.read(8 * 1024 * 1024)
            if not b:
                break
            fo.write(b)
    con = sqlite3.connect(dst)
    con.execute("PRAGMA synchronous=OFF")
    con.execute("PRAGMA cache_size=-524288")
    con.execute("ALTER TABLE orders RENAME TO orders_all")
    con.execute("CREATE TABLE orders_history AS SELECT * FROM orders_all WHERE 0")
    con.execute("CREATE TABLE orders AS SELECT * FROM orders_all WHERE 0")
    con.execute("INSERT INTO orders_history SELECT * FROM orders_all WHERE created_at < ?", (BOUNDARY,))
    con.execute("INSERT INTO orders SELECT * FROM orders_all WHERE created_at >= ?", (BOUNDARY,))
    hist = con.execute("SELECT count(*) FROM orders_history").fetchone()[0]
    hot = con.execute("SELECT count(*) FROM orders").fetchone()[0]
    total = con.execute("SELECT count(*) FROM orders_all").fetchone()[0]
    assert hist + hot == total
    con.execute("CREATE INDEX idx_hist_created ON orders_history(created_at)")
    con.execute("CREATE INDEX idx_hist_tenant_created ON orders_history(tenant_id, created_at)")
    con.execute("CREATE INDEX idx_hot_created ON orders(created_at)")
    con.execute("CREATE INDEX idx_hot_tenant_created ON orders(tenant_id, created_at)")
    con.execute("ANALYZE")
    con.commit()
    con.close()
    print(f"[archive] copy+split in {time.perf_counter()-t0:.1f}s "
          f"history={hist:,} hot={hot:,}", flush=True)
    return dst


def table_sizes(path: str) -> dict:
    con = sqlite3.connect(path)
    try:
        con.execute("CREATE VIRTUAL TABLE IF NOT EXISTS stat USING dbstat")
        out = {}
        for t in ("orders_all", "orders", "orders_history"):
            n = con.execute(f"SELECT count(*) FROM {t}").fetchone()[0]
            pages = con.execute(
                "SELECT count(*) FROM stat WHERE name=?", (t,)).fetchone()[0]
            out[t] = {"rows": n, "pages": pages,
                      "mib": round(pages * 4096 / 1048576, 1)}
        out["btree_depth"] = common.btree_depth(path)
        return out
    finally:
        con.close()


def digest(con: sqlite3.Connection, sql: str, params: tuple) -> dict:
    rows = con.execute(sql, params).fetchall()
    return {
        "rows": len(rows),
        "sum_amount": sum(r[3] for r in rows),
        "checksum": sum(r[0] for r in rows) ^ sum(r[2] for r in rows),
        "first_id": rows[0][0] if rows else None,
        "last_id": rows[-1][0] if rows else None,
    }


def timed_cold(path: str, sql: str, params: tuple) -> dict:
    cold = common.open_cold(path)
    st, ms, n = common.run_timed(cold, sql, params, timeout_ms=600000)
    cold.close()
    return {"cold_status": st, "cold_ms": round(ms, 1), "cold_rows": n}


def main() -> None:
    path = archive()
    report = {"boundary_ts": BOUNDARY, "sizes": table_sizes(path)}

    con = sqlite3.connect(path)
    con.execute("PRAGMA cache_size=%d" % common.CACHE_PAGES)

    cases = [
        ("Q1-hot-month", RANGE_SQL, W_HOT, "热窗口只打热表 orders"),
        ("Q2-hist-month", HIST_SQL, common.W_1M, "历史窗口只打 orders_history"),
        ("Q2-hist-year", HIST_SQL, common.W_1Y, "历史全年只打 orders_history"),
        ("Q3-cross-union", UNION_SQL, (*W_CROSS, *W_CROSS),
         "跨边界：UNION ALL 合并两表"),
    ]
    results = {}
    for cid, sql, params, desc in cases:
        t = timed_cold(path, sql, params)
        t["desc"] = desc
        t["plan"] = common.explain(con, sql, params)
        results[cid] = t

    # Q3 逐行正确性：归档合并结果 vs 原始单表
    d_union = digest(con, UNION_SQL, (*W_CROSS, *W_CROSS))
    d_orig = digest(con, ORIG_SQL, W_CROSS)
    results["Q3-verify"] = {
        "union_all": d_union, "original_single_table": d_orig,
        "identical": d_union == d_orig,
    }
    con.close()
    report["queries"] = results

    out = os.path.join(common.ART, "phase2.json")
    with open(out, "w", encoding="utf-8") as f:
        json.dump(report, f, ensure_ascii=False, indent=2)
    print(json.dumps(report, ensure_ascii=False, indent=2))
    print("PHASE2 DONE ->", out)


if __name__ == "__main__":
    main()
