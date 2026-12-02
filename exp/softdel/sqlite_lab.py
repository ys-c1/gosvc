#!/usr/bin/env python3
"""用真实 SQLite 复现软删与唯一索引的冲突，并跑四组同名创建。

四个受测方案各自建一套表与索引（DDL 写在输出的 ddl 字段里）：

  A  UNIQUE(name)                        删除标记不参与键
  B  UNIQUE(name, deleted_at)            时间戳并入键，活行为 NULL
  C  UNIQUE(name, del_flag)              0/1 常量标记并入键，删除时必须清历史
  D  UNIQUE(name) WHERE deleted_at IS NULL + 历史部分索引

工作负载：对每个名字重复 K 次“创建 → 软删”，即同名重建 K 次。
操作日志（业务意图）认为这些创建全部合法，预期冲突为 0。
C 方案按“只保留一条历史”的约束在删除前清理历史，因此 DDL 能持续工作。

输出与 Go 模型 cmd/softdelcompare 同构，用 check.py 交叉核对。
"""
import argparse
import json
import sqlite3

TENANT = "acme"
NAMES = [
    "春季限定礼盒",
    "经典帆布托特包",
    "城市通勤双肩包",
    "户外折叠水壶",
    "家居香薰套装",
    "轻量跑步鞋",
]

SCHEMES = {
    "A/UNIQUE(name)": {
        "ddl": ["CREATE UNIQUE INDEX ux_name ON products(name)"],
    },
    "B/UNIQUE(name,deleted_at)": {
        "ddl": [
            "CREATE UNIQUE INDEX ux_name_ts ON products(name, deleted_at)",
        ],
    },
    "C/UNIQUE(name,del_flag)": {
        "ddl": [
            "CREATE UNIQUE INDEX ux_name_flag ON products(name, del_flag)",
        ],
        "purge_before_delete": True,
        "max_history": 1,
    },
    "D/UNIQUE(name) WHERE deleted_at IS NULL": {
        "ddl": [
            "CREATE UNIQUE INDEX ux_name_live ON products(name) WHERE deleted_at IS NULL",
            "CREATE UNIQUE INDEX ux_name_dead ON products(name, deleted_at) WHERE deleted_at IS NOT NULL",
        ],
    },
}

COMMON_DDL = """
CREATE TABLE products (
    id         INTEGER PRIMARY KEY,
    tenant     TEXT    NOT NULL,
    name       TEXT    NOT NULL,
    deleted_at INTEGER,          -- NULL = 活行
    del_flag   INTEGER NOT NULL DEFAULT 0
)
"""


def new_db(scheme):
    cfg = SCHEMES[scheme]
    c = sqlite3.connect(":memory:")
    c.execute(COMMON_DDL)
    for stmt in cfg["ddl"]:
        c.execute(stmt)
    return c


class Clock:
    def __init__(self):
        self.t = 0

    def tick(self):
        self.t += 1
        return self.t


def live_count(c, name):
    return c.execute(
        "SELECT COUNT(*) FROM products WHERE tenant=? AND name=? AND deleted_at IS NULL",
        (TENANT, name),
    ).fetchone()[0]


def history_count(c, name):
    return c.execute(
        "SELECT COUNT(*) FROM products WHERE tenant=? AND name=? AND deleted_at IS NOT NULL",
        (TENANT, name),
    ).fetchone()[0]


def purge_history(c, name, keep):
    hist = c.execute(
        "SELECT id FROM products WHERE tenant=? AND name=? AND deleted_at IS NOT NULL "
        "ORDER BY deleted_at",
        (TENANT, name),
    ).fetchall()
    drop = len(hist) - keep
    for (rid,) in hist[: max(0, drop)]:
        c.execute("DELETE FROM products WHERE id=?", (rid,))


def soft_delete(c, scheme, name, clock):
    cfg = SCHEMES[scheme]
    if cfg.get("purge_before_delete"):
        purge_history(c, name, cfg["max_history"] - 1)
    ts = clock.tick()
    try:
        c.execute(
            "UPDATE products SET deleted_at=?, del_flag=1 "
            "WHERE tenant=? AND name=? AND deleted_at IS NULL",
            (ts, TENANT, name),
        )
    except sqlite3.IntegrityError:
        return 0, False
    return 1, True


def run_group(scheme, k):
    c = new_db(scheme)
    clock = Clock()
    per_name = []
    create_attempts = create_conflicts = delete_conflicts = delete_attempts = 0

    for name in NAMES:
        nc = nd = 0
        conflicts = []
        for i in range(k):
            create_attempts += 1
            try:
                c.execute(
                    "INSERT INTO products(tenant,name,deleted_at,del_flag) VALUES(?,?,NULL,0)",
                    (TENANT, name),
                )
            except sqlite3.IntegrityError:
                nc += 1
                create_conflicts += 1
                conflicts.append(
                    {
                        "op": "create",
                        "scheme": scheme,
                        "tenant": TENANT,
                        "name": name,
                        "attempt": i + 1,
                        "prior_live": live_count(c, name),
                        "prior_history": history_count(c, name),
                    }
                )
                continue
            delete_attempts += 1
            _, ok = soft_delete(c, scheme, name, clock)
            if not ok:
                nd += 1
                delete_conflicts += 1
                conflicts.append(
                    {
                        "op": "soft_delete",
                        "scheme": scheme,
                        "tenant": TENANT,
                        "name": name,
                        "attempt": i + 1,
                    }
                )

        per_name.append(
            {
                "name": name,
                "create_attempts": k,
                "create_conflicts": nc,
                "delete_conflicts": nd,
                "conflict_rate_pct": 100.0 * nc / k,
                "log_expected_pct": 0.0,
                "deviation_pp": 100.0 * nc / k,
                "live_rows": live_count(c, name),
                "history_rows": history_count(c, name),
                "conflicts": conflicts,
            }
        )

    rate = 100.0 * create_conflicts / create_attempts if create_attempts else 0.0
    deviating = [
        {
            "name": p["name"],
            "scheme": scheme,
            "measured_pct": p["conflict_rate_pct"],
            "log_pct": p["log_expected_pct"],
            "deviation_pp": p["deviation_pp"],
            "note": f"{p['create_conflicts']} 次同名重建被软删行/活行占用拒绝"
            if p["create_conflicts"]
            else "无冲突",
        }
        for p in per_name
        if p["create_conflicts"]
    ]
    return {
        "group": f"{scheme.split('/', 1)[1]}/k={k}",
        "scheme": scheme,
        "creates_per_name": k,
        "history_retention": 1,
        "names": NAMES,
        "create_attempts": create_attempts,
        "create_conflicts": create_conflicts,
        "delete_attempts": delete_attempts,
        "delete_conflicts": delete_conflicts,
        "conflict_rate_pct": rate,
        "log_expected_pct": 0.0,
        "deviation_pp": rate,
        "per_name": per_name,
        "deviating": deviating,
    }


def probe_live_uniqueness():
    """同名连续创建两次：能放行几条活行？"""
    out = []
    for scheme in SCHEMES:
        c = new_db(scheme)
        inserted = 0
        for _ in range(2):
            try:
                c.execute(
                    "INSERT INTO products(tenant,name,deleted_at,del_flag) VALUES(?,?,NULL,0)",
                    (TENANT, "探针商品"),
                )
                inserted += 1
            except sqlite3.IntegrityError:
                pass
        out.append(
            {
                "scheme": scheme,
                "live_rows_after_two_creates": live_count(c, "探针商品"),
                "inserted": inserted,
            }
        )
    return out


def probe_history_cap():
    """业务想留两条历史时，各方案最多能留几条。"""
    out = []
    for scheme in SCHEMES:
        c = new_db(scheme)
        clock = Clock()
        cfg = SCHEMES[scheme]
        delete_conflicts = 0
        for _ in range(2):
            try:
                c.execute(
                    "INSERT INTO products(tenant,name,deleted_at,del_flag) VALUES(?,?,NULL,0)",
                    (TENANT, "历史探针"),
                )
            except sqlite3.IntegrityError:
                break
            if cfg.get("purge_before_delete"):
                purge_history(c, "历史探针", 2)  # 业务想留两条
            ts = clock.tick()
            try:
                c.execute(
                    "UPDATE products SET deleted_at=?, del_flag=1 "
                    "WHERE tenant=? AND name=? AND deleted_at IS NULL",
                    (ts, TENANT, "历史探针"),
                )
            except sqlite3.IntegrityError:
                delete_conflicts += 1
                # 回滚该次删除，行保持活行
                c.execute(
                    "UPDATE products SET deleted_at=NULL, del_flag=0 "
                    "WHERE tenant=? AND name=? AND deleted_at=?",
                    (TENANT, "历史探针", ts),
                )
                break
        out.append(
            {
                "scheme": scheme,
                "history_rows_wanted": 2,
                "history_rows_kept": history_count(c, "历史探针"),
                "live_rows": live_count(c, "历史探针"),
                "delete_conflicts": delete_conflicts,
            }
        )
    return out


def probe_conflict_curve():
    """UNIQUE(name)：冲突次数 = 软删后的重复创建次数 K-1。"""
    c = new_db("A/UNIQUE(name)")
    clock = Clock()
    out = []
    for k in range(2, 13):
        c.execute("DELETE FROM products")
        conflicts = 0
        for i in range(k):
            try:
                c.execute(
                    "INSERT INTO products(tenant,name,deleted_at,del_flag) VALUES(?,?,NULL,0)",
                    (TENANT, "曲线商品"),
                )
            except sqlite3.IntegrityError:
                conflicts += 1
                continue
            ts = clock.tick()
            c.execute(
                "UPDATE products SET deleted_at=?, del_flag=1 "
                "WHERE tenant=? AND name=? AND deleted_at IS NULL",
                (ts, TENANT, "曲线商品"),
            )
        out.append({"k": k, "conflicts": conflicts, "repeat_creates": k - 1})
    return out


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("-out", default="exp/softdel/sqlite-results.json")
    args = ap.parse_args()

    groups = []
    for scheme in SCHEMES:
        for k in (3, 10):
            groups.append(run_group(scheme, k))

    doc = {
        "tenant": TENANT,
        "names": NAMES,
        "history_retention": 1,
        "sqlite_version": sqlite3.sqlite_version,
        "ddl": {s: {"ddl": COMMON_DDL.strip().splitlines() + v["ddl"],
                    "purge_before_delete": bool(v.get("purge_before_delete"))}
                for s, v in SCHEMES.items()},
        "probes": {
            "live_uniqueness": probe_live_uniqueness(),
            "history_cap": probe_history_cap(),
        },
        "conflict_curve_unique_name": probe_conflict_curve(),
        "groups": groups,
    }
    with open(args.out, "w", encoding="utf-8") as f:
        json.dump(doc, f, ensure_ascii=False, indent=2)
        f.write("\n")
    print(f"wrote {args.out}: {len(groups)} groups, sqlite {sqlite3.sqlite_version}")


if __name__ == "__main__":
    main()
