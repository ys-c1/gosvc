# -*- coding: utf-8 -*-
"""阶段三：归档边界的条件集合。

原则：边界条件的个数 = 决定查询范围的维度个数（不多不少）。
范围维度（range predicate，决定扫哪段 B-tree）才进入边界；
仅做行内过滤的等值列不进入边界，否则会破坏数据并制造永远无法归档的行。

本基准查询形态有两种：
  形态 1（全局按时间）：范围维度只有 created_at        -> 边界条件数 = 1
  形态 2（多租户按时间）：范围维度为 tenant_id,created_at -> 边界条件数 = 2
并演示一个错误形态（把 status 误当边界维度，条件数=3）及其后果。
"""
from __future__ import annotations

import json
import os
import sqlite3
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import common  # noqa: E402

BOUNDARY_TS = int(__import__("datetime").datetime(
    2026, 1, 1, tzinfo=__import__("datetime").timezone.utc).timestamp())
TENANT_WATERMARK = 42  # 示例租户水位（生产中按租户逐户维护）

# 正确边界 1：单维度（created_at）
B1 = {
    "dimensions": ["created_at"],
    "condition_count": 1,
    "predicate": "created_at < :watermark_ts",
    "watermark": {"watermark_ts": BOUNDARY_TS},
    "watermark_ddl": (
        "CREATE TABLE archive_watermark ("
        "scope TEXT PRIMARY KEY, watermark_ts INTEGER NOT NULL)"
    ),
}

# 正确边界 2：两维度（tenant_id, created_at）
B2 = {
    "dimensions": ["tenant_id", "created_at"],
    "condition_count": 2,
    "predicate": "tenant_id = :tenant AND created_at < :watermark_ts",
    "watermark": {"tenant": TENANT_WATERMARK, "watermark_ts": BOUNDARY_TS},
    "watermark_ddl": (
        "CREATE TABLE archive_watermark ("
        "tenant_id INTEGER PRIMARY KEY, watermark_ts INTEGER NOT NULL)"
    ),
}

# 错误形态：把非范围维度 status 纳入边界（条件数=3）
BAD = {
    "dimensions": ["tenant_id", "created_at", "status"],
    "condition_count": 3,
    "predicate": ("tenant_id=:tenant AND created_at<:watermark_ts "
                  "AND status IN ('DONE','CANCELLED')"),
}


def count(cur, sql: str, params: tuple) -> int:
    return cur.execute(sql, params).fetchone()[0]


def main() -> None:
    path = common.db_path("80M")
    con = sqlite3.connect(path)
    total = count(con, "SELECT count(*) FROM orders", ())

    # 正确 B1：恰好切出 2024+2025，与热表互斥且并集=全表
    archived_b1 = count(
        con, "SELECT count(*) FROM orders WHERE created_at < ?",
        (BOUNDARY_TS,))
    hot_b1 = count(
        con, "SELECT count(*) FROM orders WHERE created_at >= ?",
        (BOUNDARY_TS,))

    # 正确 B2：租户 42 的两维边界，覆盖率与 B1 在该租户内一致
    arch_b2 = count(
        con,
        "SELECT count(*) FROM orders WHERE tenant_id=? AND created_at<?",
        (TENANT_WATERMARK, BOUNDARY_TS))
    tenant_total = count(
        con, "SELECT count(*) FROM orders WHERE tenant_id=?",
        (TENANT_WATERMARK,))

    # 错误 BAD：status 进入边界 -> 老订单中的 CREATED/PAID/SHIPPED 永远无法归档
    bad_archived = count(
        con,
        "SELECT count(*) FROM orders WHERE tenant_id=? AND created_at<? "
        "AND status IN ('DONE','CANCELLED')",
        (TENANT_WATERMARK, BOUNDARY_TS))
    stranded = count(
        con,
        "SELECT count(*) FROM orders WHERE tenant_id=? AND created_at<? "
        "AND status NOT IN ('DONE','CANCELLED')",
        (TENANT_WATERMARK, BOUNDARY_TS))

    # 维度识别依据：EXPLAIN 中作为索引驱动列出现的才是范围维度
    plan_global = common.explain(
        con,
        "SELECT * FROM orders WHERE created_at>=? AND created_at<?",
        common.W_1M)
    plan_tenant = common.explain(
        con,
        "SELECT * FROM orders WHERE tenant_id=? AND created_at>=? AND created_at<?",
        (TENANT_WATERMARK, *common.W_1M))
    plan_status = common.explain(
        con,
        "SELECT * FROM orders WHERE tenant_id=? AND created_at>=? AND created_at<? AND status='DONE'",
        (TENANT_WATERMARK, *common.W_1M))
    con.close()

    report = {
        "total_rows": total,
        "boundary_B1_1dim": {
            **B1,
            "archived_rows": archived_b1,
            "hot_rows": hot_b1,
            "partition_exhaustive": archived_b1 + hot_b1 == total,
            "plan_evidence": plan_global,
        },
        "boundary_B2_2dim": {
            **B2,
            "tenant_total_rows": tenant_total,
            "archived_rows": arch_b2,
            "plan_evidence": plan_tenant,
        },
        "bad_B3_3dim": {
            **BAD,
            "archived_rows": bad_archived,
            "stranded_old_rows": stranded,
            "plan_evidence": plan_status,
            "why_wrong": "status 是行内过滤列而非范围维度，纳入边界会把"
                         "历史未终态订单永久留在热表，条件数 3 ≠ 范围维度数 2",
        },
        "rule": "归档边界条件集合的基数 = 查询范围维度数；"
                "本系统全局查询为 1（created_at），租户查询为 2（tenant_id, created_at）",
    }
    out = os.path.join(common.ART, "phase3.json")
    with open(out, "w", encoding="utf-8") as f:
        json.dump(report, f, ensure_ascii=False, indent=2)
    print(json.dumps(report, ensure_ascii=False, indent=2))
    print("PHASE3 DONE ->", out)


if __name__ == "__main__":
    main()
