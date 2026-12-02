#!/usr/bin/env python3
"""交叉核对：Go 唯一键模型、真实 SQLite、操作日志三者必须一致。

检查项：
1. 组合集合大小 = 2^字段数；可用组合数 = 2（带 tenant 与不带 tenant）。
2. 每个方案 × K，模型与 SQLite 的创建冲突次数、冲突率逐项相等。
3. 操作日志（业务意图）预期冲突率恒为 0；凡实测冲突率 > 0 的组，
   逐名字记录方案、名字、冲突率与偏差。
4. 冲突曲线：UNIQUE(name) 下 K 次创建恰好 K-1 次冲突。
5. 历史保留：del_flag 方案上限 1 条，FILTERED 与时间戳方案可留多条。
"""
import json
import sys

MODEL = "exp/softdel/model-results.json"
SQLITE = "exp/softdel/sqlite-results.json"


def load(path):
    with open(path, encoding="utf-8") as f:
        return json.load(f)


def main():
    m = load(sys.argv[1] if len(sys.argv) > 1 else MODEL)
    s = load(sys.argv[2] if len(sys.argv) > 2 else SQLITE)
    bad = []

    print("== 1. 字段组合集合 ==")
    nfields = len(m["foldable_fields"])
    want = 1 << nfields
    got = len(m["combinations"])
    print(f"  字段数={nfields} ⇒ 组合数={got}（期望 {want}）")
    if got != want:
        bad.append(f"组合数 {got} != {want}")
    print(f"  可用组合数={m['viable_combination_count']}")
    viable = [c for c in m["combinations"] if c["verdict"] == "可用"]
    for c in viable:
        print(f"    可用: {c['key']}")
    if m["viable_combination_count"] != 2:
        bad.append("可用组合数应为 2")
    for c in m["combinations"]:
        if c["verdict"] == "可用" and "del_flag" not in c["fields"]:
            bad.append(f"{c['key']} 无 del_flag 却被判可用")

    print("\n== 2. 四组（8 行）：模型 vs SQLite vs 操作日志 ==")
    smap = {g["group"]: g for g in s["groups"]}
    print(f"  {'组':32s} {'模型冲突':>8s} {'SQLite':>7s} {'冲突率%':>8s} {'日志%':>6s} {'偏差pp':>7s}")
    for g in m["groups"]:
        key = g["group"].split("/", 1)[1]
        sq = next((x for x in s["groups"] if x["group"] == key), None)
        if sq is None:
            bad.append(f"SQLite 缺少组 {key}")
            continue
        same = (g["create_attempts"], g["create_conflicts"]) == (sq["create_attempts"], sq["create_conflicts"])
        rate = g["conflict_rate_pct"]
        log = g["log_expected_pct"]
        print(f"  {g['group']:32s} {g['create_conflicts']:8d} {sq['create_conflicts']:7d} "
              f"{rate:8.2f} {log:6.2f} {g['deviation_pp']:7.2f}  {'一致' if same else '不一致!'}")
        if not same:
            bad.append(f"{g['group']}: 模型 {g['create_conflicts']} vs SQLite {sq['create_conflicts']}")
        if abs(rate - log) > 0.01:
            for d in g.get("deviating", []):
                print(f"      偏差记录: 名字={d['name']} 方案={d['scheme']} "
                      f"实测={d['measured_pct']:.2f}% 日志={d['log_pct']:.2f}% "
                      f"偏差={d['deviation_pp']:+.2f}pp")
            for d in sq.get("deviating", [])[:2]:
                if d["measured_pct"] == 0:
                    continue
            # 模型与 SQLite 的逐名字偏差也应一致
            for pm, ps in zip(g["per_name"], sq["per_name"]):
                if pm["name"] != ps["name"] or pm["create_conflicts"] != ps["create_conflicts"]:
                    bad.append(f"{g['group']} 名字 {pm['name']} 次/模型 {pm['create_conflicts']} vs {ps['create_conflicts']}")

    print("\n== 3. 冲突曲线（UNIQUE(name)，K 次创建） ==")
    curve = s["conflict_curve_unique_name"]
    print(f"  {'K':>3s} {'实测冲突':>8s} {'理论 K-1':>8s}")
    for p in curve:
        ok = p["conflicts"] == p["repeat_creates"]
        print(f"  {p['k']:3d} {p['conflicts']:8d} {p['repeat_creates']:8d}  {'是' if ok else '否!'}")
        if not ok:
            bad.append(f"K={p['k']} 冲突 {p['conflicts']} != {p['repeat_creates']}")

    print("\n== 4. 活行唯一性探针（同名连续创建两次） ==")
    for p in s["probes"]["live_uniqueness"]:
        note = "活行唯一" if p["live_rows_after_two_creates"] == 1 else "活行重复!"
        print(f"  {p['scheme']:32s} 活行={p['live_rows_after_two_creates']}  {note}")
        # 模型侧对照
        mp = next((x for x in m["probes"] if x["scheme"] == p["scheme"]), None)
        if mp and mp["live_rows_after_two_creates"] != p["live_rows_after_two_creates"]:
            bad.append(f"探针不一致: {p['scheme']}")
        if p["scheme"].startswith(("A/", "C/", "D/")) and p["live_rows_after_two_creates"] != 1:
            bad.append(f"{p['scheme']} 放行了多条活行")

    print("\n== 5. 历史保留（业务想留 2 条） ==")
    def norm(name):
        return name.split("/", 1)[-1].replace(" ", "").lower()

    mp_by = {norm(p["scheme"]): p for p in m["probes"]}
    for p in s["probes"]["history_cap"]:
        mp = mp_by.get(norm(p["scheme"]))
        agree = mp is not None and (mp["history_rows_at_retention_2"] == p["history_rows_kept"]
                                    and mp["delete_conflicts_at_retention_2"] == p["delete_conflicts"])
        print(f"  {p['scheme']:32s} 实际保留={p['history_rows_kept']} "
              f"删除冲突={p['delete_conflicts']} 活行={p['live_rows']}  "
              f"{'模型一致' if agree else '模型不一致!'}")
        if mp is None or not agree:
            bad.append(f"历史探针不一致: {p['scheme']}")
    hist_by = {p["scheme"].split("/")[0]: p for p in s["probes"]["history_cap"]}
    if hist_by["C"]["history_rows_kept"] != 1:
        bad.append("del_flag 方案应只能留 1 条历史")
    if hist_by["D"]["history_rows_kept"] != 2:
        bad.append("FILTERED 方案应能留 2 条历史")

    if bad:
        print("\n不一致：")
        for x in bad:
            print("  -", x)
        sys.exit(1)
    print("\n全部一致。")


if __name__ == "__main__":
    main()
