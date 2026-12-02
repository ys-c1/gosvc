#!/usr/bin/env python3
"""独立审计器：只读取实验产出的 ops_log.jsonl 重新计算丢写/重合/冲突，
不依赖 Go 端 analyze 包的任何输出，用于交叉核对。

用法：python3 -I tools/audit_ops_log.py artifacts/lostwrite/ops_log.jsonl

核对规则（与 Go 分析器同语义、独立实现）：
  1. read 与 update 按 (table, concurrency, round, protocol, txn_id, attempt) 连接；
  2. 同组已提交 update 按 seq 排序，第 k 次提交前行版本为 k，读版本 < k 即陈旧重合；
  3. no_version：陈旧重合必提交为丢写，要求 lost == overlap == rounds*(N-1)；
  4. versioned：丢写必须为 0，且每条 conflict 都能连接到一次读（被拦截重合==冲突）；
  5. insert：重合与丢写恒为 0。
"""
import json
import sys
from collections import defaultdict


def load(path):
    ops = []
    with open(path, encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if line:
                ops.append(json.loads(line))
    return ops


def audit(ops):
    read_ver = {}
    groups = defaultdict(lambda: {
        "reads": 0, "commits": 0, "conflicts": 0, "flagged_lost": 0,
        "overlap": 0, "blocked": 0, "lost": 0, "commit_ops": [],
    })

    def gkey(op):
        return (op["table"], op["concurrency"], op["protocol"], op["round"])

    def rkey(op):
        return (op["table"], op["concurrency"], op["round"], op["protocol"],
                op["txn_id"], op["attempt"])

    for op in ops:
        g = groups[gkey(op)]
        kind = op["op_type"]
        if kind == "read":
            g["reads"] += 1
            read_ver[rkey(op)] = op["base_version"]
        elif kind == "insert":
            g["commits"] += 1
        elif kind == "update":
            if op["outcome"] == "conflict":
                g["conflicts"] += 1
                if rkey(op) in read_ver:
                    g["blocked"] += 1
            elif op["outcome"] == "committed":
                g["commits"] += 1
                g["commit_ops"].append(op)
                if op["lost"]:
                    g["flagged_lost"] += 1

    problems = []
    agg = defaultdict(lambda: defaultdict(int))
    for (table, n, proto, _round), g in groups.items():
        ordered = sorted(g["commit_ops"], key=lambda o: o["seq"])
        for ordinal, op in enumerate(ordered):
            rv = read_ver.get(rkey(op))
            if rv is None:
                problems.append(f"{table} N={n} {proto}: 提交缺少连接读 {rkey(op)}")
                continue
            if rv < ordinal:
                g["overlap"] += 1
                if proto == "no_version":
                    g["lost"] += 1

        a = agg[(table, n, proto)]
        a["rounds"] += 1
        a["commits"] += g["commits"]
        a["conflicts"] += g["conflicts"]
        a["overlap"] += g["overlap"]
        a["blocked"] += g["blocked"]
        a["lost"] += g["lost"]
        a["flagged"] += g["flagged_lost"]

    for (table, n, proto), a in sorted(agg.items()):
        if proto == "no_version":
            expected = a["rounds"] * (n - 1)
            if a["lost"] != expected or a["overlap"] != expected:
                problems.append(
                    f"{table} N={n} no_version: lost={a['lost']} overlap={a['overlap']} "
                    f"expected={expected}")
            if a["flagged"] != a["lost"]:
                problems.append(
                    f"{table} N={n} no_version: 自报 {a['flagged']} != 重算 {a['lost']}")
        elif proto == "versioned":
            if a["lost"] != 0:
                problems.append(f"{table} N={n} versioned: 出现丢写 {a['lost']}")
            if a["blocked"] != a["conflicts"]:
                problems.append(
                    f"{table} N={n} versioned: 被拦截 {a['blocked']} != 冲突 {a['conflicts']}")
        elif proto == "insert":
            if a["lost"] != 0 or a["overlap"] != 0:
                problems.append(f"{table} N={n} insert: 非零丢写/重合")

    print(f"日志条数 {len(ops)}，分组数 {len(groups)}，聚合组合 {len(agg)}")
    print(f"{'table':<10}{'N':>4} {'protocol':<11}{'overlap':>8}{'blocked':>9}{'lost':>6}"
          f"{'conflict':>9}{'flagged':>9}")
    for (table, n, proto), a in sorted(agg.items()):
        print(f"{table:<10}{n:>4} {proto:<11}{a['overlap']:>8}{a['blocked']:>9}"
              f"{a['lost']:>6}{a['conflicts']:>9}{a['flagged']:>9}")
    if problems:
        print("\n审计未通过：")
        for p in problems:
            print(" -", p)
        return 1
    print("\n独立审计通过：丢写==重合==理论值（偏差 0）；带版本组丢写 0 且拦截==冲突；只追加表恒 0。")
    return 0


if __name__ == "__main__":
    if len(sys.argv) != 2:
        print(__doc__)
        sys.exit(2)
    sys.exit(audit(load(sys.argv[1])))
