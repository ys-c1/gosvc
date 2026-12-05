# -*- coding: utf-8 -*-
"""阶段一：证明查询耗时随表内总行数增长，与命中行数无关。

四组主矩阵（表行数 × 查询跨度）：
  5M/一月、5M/一年、80M/一月、80M/一年
另加两组对照，把"总行数"与"命中行数"两个变量拆开：
  C1 全表 COUNT(*)：命中=全表，只比较总行数
  C2 同窗口窄条件（单月 + 单租户）：两表命中行数几乎相等，只比较总行数

每个用例采集：冷查询（fadvise 驱逐 OS 缓存 + 新连接，缓存上限 128MiB）
与温查询（热连接第二次执行），并与慢查询日志逐条核对。
"""
from __future__ import annotations

import json
import os
import sqlite3
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import common  # noqa: E402

RANGE_SQL = (
    "SELECT id, tenant_id, created_at, amount, status "
    "FROM orders WHERE created_at>=? AND created_at<?"
)
COUNT_SQL = "SELECT count(*) FROM orders"
NARROW_SQL = (
    "SELECT id, tenant_id, created_at, amount, status "
    "FROM orders WHERE tenant_id=? AND created_at>=? AND created_at<?"
)


def matched_rows(path: str, sql: str, params: tuple) -> int:
    """命中行数用 COUNT(*) 预算（不计入被测语句耗时）。"""
    con = sqlite3.connect(path)
    try:
        head = sql.split(" FROM", 1)[1]
        return con.execute("SELECT count(*) FROM" + head, params).fetchone()[0]
    finally:
        con.close()


def execute_case(tag: str, case_id: str, desc: str, path: str,
                 sql: str, params: tuple, expect_rows: int) -> dict:
    size = common.SIZES[tag]
    con0 = sqlite3.connect(path)
    plan = common.explain(con0, sql, params)
    con0.close()

    # 冷查询（受 3s 语句超时约束，超时即中断，用于慢日志核对）
    cold_con = common.open_cold(path)
    cstatus, cms, crows = common.run_timed(cold_con, sql, params)
    cold_con.close()

    # 完整冷查询（不设上限，给出真实全量耗时；同样从冷缓存起测）
    full_con = common.open_cold(path)
    fstatus, fms, frows = common.run_timed(full_con, sql, params,
                                            timeout_ms=600000)
    full_con.close()

    # 温查询：新连接先完整跑一次预热，再测第二次
    warm_con = sqlite3.connect(path)
    warm_con.execute("PRAGMA cache_size=%d" % common.CACHE_PAGES)
    warm_con.execute("PRAGMA mmap_size=0")
    common.run_timed(warm_con, sql, params, timeout_ms=600000)
    wstatus, wms, wrows = common.run_timed(warm_con, sql, params)
    warm_con.close()

    rec = {
        "case_id": case_id, "table": tag, "total_rows": size,
        "desc": desc, "sql": sql,
        "params": list(params), "expected_rows": expect_rows,
        "plan": plan,
        "cold": {"status": cstatus, "ms": round(cms, 1), "rows": crows},
        "full_cold": {"status": fstatus, "ms": round(fms, 1), "rows": frows},
        "warm": {"status": wstatus, "ms": round(wms, 1), "rows": wrows},
        "slow_threshold_ms": common.SLOW_MS,
        "timeout_ms": common.TIMEOUT_MS,
    }
    # 慢查询日志：冷/温分别记录（等价 slow_log 一行一条语句）
    for run in ("cold", "warm"):
        r = rec[run]
        if r["status"] == "TIMEOUT" or r["ms"] >= common.SLOW_MS:
            common.append_slowlog(tag, {
                "case_id": case_id, "run": run, "table": tag,
                "total_rows": size, "desc": desc,
                "condition": {"sql": sql, "params": list(params)},
                "expected_matched_rows": expect_rows,
                "rows_fetched_before_timeout": r["rows"],
                "elapsed_ms": r["ms"], "status": r["status"],
                "full_cold_ms_if_timeout": (
                    rec["full_cold"]["ms"]
                    if run == "cold" and r["status"] == "TIMEOUT" else None),
                "plan": plan,
                "over_threshold_ms": round(r["ms"] - common.SLOW_MS, 1),
                "over_timeout_ms": (round(r["ms"] - common.TIMEOUT_MS, 1)
                                    if r["status"] == "TIMEOUT" else None),
            })
    common.append_result(rec)
    return rec


def main() -> None:
    open(common.results_path(), "w").close()
    for tag in ("5M", "80M"):
        if os.path.exists(common.slowlog_path(tag)):
            os.remove(common.slowlog_path(tag))

    cases = []
    for tag in ("5M", "80M"):
        path = common.db_path(tag)
        for cid, span, win in (("A", "一月", common.W_1M),
                               ("B", "一年", common.W_1Y)):
            expect = matched_rows(path, RANGE_SQL, win)
            cases.append((tag, f"{tag}-{cid}", f"按月份范围查去年（跨度{span}）",
                          path, RANGE_SQL, win, expect))
        # C1：全表 COUNT，命中=总行数
        cases.append((tag, f"{tag}-C1", "全表 COUNT(*)（命中=全表）",
                      path, COUNT_SQL, (), common.SIZES[tag]))
        # C2：单月+单租户，两表命中接近（5M 约 274 行，80M 约 2740 行同量级可控）
        p2 = (42, *common.W_1M)
        cases.append((tag, f"{tag}-C2", "单月+单租户窄条件（控制命中行数）",
                      path, NARROW_SQL, p2,
                      matched_rows(path, NARROW_SQL, p2)))

    for tag, cid, desc, path, sql, params, expect in cases:
        rec = execute_case(tag, cid, desc, path, sql, params, expect)
        print(json.dumps({k: rec[k] for k in
                          ("case_id", "total_rows", "expected_rows",
                           "cold", "warm")}, ensure_ascii=False), flush=True)
    print("PHASE1 DONE")


if __name__ == "__main__":
    main()
