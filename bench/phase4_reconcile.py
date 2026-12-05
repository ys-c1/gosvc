# -*- coding: utf-8 -*-
"""阶段四：四组主矩阵与慢查询日志逐条核对 + 超时明细（行数/条件/耗时偏差）。

输入：phase1 的 results.jsonl 与 slow_query_*.log
输出：phase4_reconcile.json，包含
  - 四组用例的冷/温耗时、命中行数、执行计划
  - 慢日志逐条核对（每条慢日志都能在用例结果中找到且数值一致）
  - 超时/超阈明细：行数、条件、相对阈值/超时的耗时偏差
  - 两个库的 B-tree 高度与页占用
"""
from __future__ import annotations

import json
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import common  # noqa: E402

MATRIX_IDS = ("5M-A", "5M-B", "80M-A", "80M-B")


def load_jsonl(p: str) -> list:
    with open(p, encoding="utf-8") as f:
        return [json.loads(x) for x in f if x.strip()]


def main() -> None:
    results = load_jsonl(common.results_path())
    by_id = {r["case_id"]: r for r in results}

    matrix = []
    for cid in MATRIX_IDS:
        r = by_id[cid]
        matrix.append({
            "case_id": cid,
            "total_rows": r["total_rows"],
            "span": "一月" if cid.endswith("A") else "一年",
            "matched_rows": r["expected_rows"],
            "plan": r["plan"],
            "cold_ms": r["cold"]["ms"], "cold_status": r["cold"]["status"],
            "full_cold_ms": r.get("full_cold", {}).get("ms"),
            "warm_ms": r["warm"]["ms"], "warm_status": r["warm"]["status"],
        })

    # 慢日志逐条核对
    reconciliation = []
    for tag in ("5M", "80M"):
        p = common.slowlog_path(tag)
        if not os.path.exists(p):
            continue
        for entry in load_jsonl(p):
            r = by_id[entry["case_id"]]
            run = entry["run"]
            actual_ms = r[run]["ms"]
            reconciliation.append({
                "slowlog_case": entry["case_id"], "run": run,
                "logged_ms": entry["elapsed_ms"],
                "result_ms": actual_ms,
                "match": abs(entry["elapsed_ms"] - actual_ms) < 1e-6,
                "logged_status": entry["status"],
                "result_status": r[run]["status"],
                "total_rows": entry["total_rows"],
                "condition": entry["condition"],
                "expected_matched_rows": entry["expected_matched_rows"],
            })

    # 超时/超阈明细：行数、条件、耗时偏差
    overshoot = []
    for r in results:
        for run in ("cold", "warm"):
            x = r[run]
            if x["status"] == "TIMEOUT" or x["ms"] >= common.SLOW_MS:
                overshoot.append({
                    "case_id": r["case_id"], "run": run,
                    "total_rows": r["total_rows"],
                    "expected_matched_rows": r["expected_rows"],
                    "rows_fetched_before_timeout": x["rows"],
                    "condition": {"sql": r["sql"], "params": r["params"]},
                    "elapsed_ms": x["ms"], "status": x["status"],
                    "full_cold_ms_if_timeout": (
                        r.get("full_cold", {}).get("ms")
                        if run == "cold" and x["status"] == "TIMEOUT" else None),
                    "deviation_vs_slow_threshold_ms":
                        round(x["ms"] - common.SLOW_MS, 1),
                    "deviation_vs_timeout_ms":
                        (round(x["ms"] - common.TIMEOUT_MS, 1)
                         if x["status"] == "TIMEOUT" else None),
                })

    structures = {
        tag: {
            "file_gib": round(os.path.getsize(common.db_path(tag)) / 1e9, 2),
            "btree": common.btree_depth(common.db_path(tag)),
        } for tag in ("5M", "80M")
    }

    report = {
        "thresholds": {"slow_ms": common.SLOW_MS,
                       "timeout_ms": common.TIMEOUT_MS},
        "matrix_2x2": matrix,
        "controls": [
            {k: by_id[cid][k] for k in
             ("case_id", "total_rows", "expected_rows", "cold",
              "full_cold", "warm", "desc", "plan")}
            for cid in ("5M-C1", "80M-C1", "5M-C2", "80M-C2", "80M-C3")
            if cid in by_id
        ],
        "slowlog_reconciliation": reconciliation,
        "all_reconciled": all(x["match"] for x in reconciliation),
        "overshoot_detail": overshoot,
        "structures": structures,
    }
    out = os.path.join(common.ART, "phase4_reconcile.json")
    with open(out, "w", encoding="utf-8") as f:
        json.dump(report, f, ensure_ascii=False, indent=2)
    print(json.dumps(report, ensure_ascii=False, indent=2))
    print("PHASE4 DONE ->", out)


if __name__ == "__main__":
    main()
