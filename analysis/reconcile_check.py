#!/usr/bin/env python3
"""独立复核脚本：不调用 Go 代码，只用 stdlib 从输入记录重新推导四组结果，
再与 cmd/probeaudit 写出的 artifacts/probe-results.json 逐项对账。

两层独立核对：
  1. 时序模型：按 scenario.json 的相位/坏区间/预热窗口重新生成全部探针结果，
     与 artifacts/probe-outcomes.jsonl 的每条 fail/incident 比对；
  2. 判定与闸门：从原始探针结果出发，独立实现 F 连失败状态机与配额闸门，
     复算 J1（抖动误摘）/J2（持续故障正确摘除）的候选、放行、暂扣数与偏差。

用法（仓库根目录）：
  python3 -I analysis/reconcile_check.py --data analysis/data --artifacts artifacts
任一不一致即退出码 1。
"""

import argparse
import json
import math
import sys
from pathlib import Path


def load_json(path):
    with open(path, "r", encoding="utf-8") as f:
        return json.load(f)


def overlap_incident(events, issue, timeout_ms):
    """半开区间相交模型：[issue, issue+T) 与坏区间 [start,end)。"""
    check_end = issue + timeout_ms
    for e in events:
        if issue < e["end_ms"] and check_end > e["start_ms"]:
            return e["id"]
    return None


def derive_all_outcomes(sc, led):
    """独立生成四组 × 24 槽位新代实例的全部探针结果。"""
    n = sc["fleet"]["instances"]
    timeout = sc["probe"]["timeout_ms"]
    horizon = sc["clock"]["horizon_ms"]
    events = sc["dependency_events"]
    add_by_slot = {a["slot"]: a for a in led["add_events"]}
    expected = {}
    for gi, period in enumerate(sc["probe"]["periods_ms"]):
        gid = sc["probe"]["group_ids"][gi]
        for i in range(n):
            slot = "%s" % (sc["fleet"]["slot_id_pattern"] % i)
            add = add_by_slot[slot]
            born, warm_until = add["born_at_ms"], add["warm_until_ms"]
            phi = (i * period) // n  # 均匀相位（整数毫秒，与 Go 同一显式口径）
            k = 0 if phi >= born else math.ceil((born - phi) / period)
            while True:
                issue = phi + k * period
                if issue >= horizon:
                    break
                if issue < born:
                    k += 1
                    continue
                if issue < warm_until:
                    fail, incident, done = True, "warmup", issue + 100
                else:
                    inc = overlap_incident(events, issue, timeout)
                    if inc is not None:
                        fail, incident, done = True, inc, issue + timeout
                    else:
                        fail, incident, done = False, None, issue + 50
                expected[(gid, slot, issue)] = {
                    "fail": fail, "incident": incident, "done_at_ms": done,
                }
                k += 1
    return expected


class SlotMachine:
    """独立实现的单实例三态机（语义对齐 internal/health.ProbeState，代码独立）。"""

    def __init__(self, f_threshold, s_threshold):
        self.F = f_threshold
        self.S = s_threshold
        self.state = "unknown"
        self.fail_streak = 0
        self.ok_streak = 0
        self.member = False

    def observe(self, ok):
        """返回迁移类型：'candidate'（Ready->NotReady 摘除候选）、'ready'、None。"""
        if not ok:
            self.fail_streak += 1
            self.ok_streak = 0
            if self.state == "ready" and self.fail_streak >= self.F:
                self.state = "not_ready"
                return "candidate"
            if self.state == "unknown" and self.fail_streak >= self.F:
                self.state = "not_ready"
            return None
        self.ok_streak += 1
        self.fail_streak = 0
        if self.state in ("not_ready", "unknown") and self.ok_streak >= self.S:
            self.state = "ready"
            self.member = True
            return "ready"
        return None


def replay_group(gid, period_ms, outcomes, sc):
    n = sc["fleet"]["instances"]
    f = sc["fleet"]["failure_threshold"]
    s = sc["fleet"]["success_threshold"]
    timeout = sc["probe"]["timeout_ms"]
    rho = timeout / period_ms
    hi = min(sc["fleet"]["hard_cap_ratio"], f * rho)
    quota = math.floor(hi * n)

    machines = {i: SlotMachine(f, s) for i in range(n)}
    # 全局按结果就绪时刻排序（同刻按槽位号，保证确定性）。
    obs = sorted(outcomes, key=lambda o: (o["done_at_ms"], o["slot_index"]))

    admitted = 0
    nr_count = 0
    stats = {
        "quota": quota, "rho": rho, "hi": hi,
        "jitter-1": {"cand": 0, "admit": 0, "hold": 0},
        "outage-1": {"cand": 0, "admit": 0, "hold": 0},
    }
    for o in obs:
        m = machines[o["slot_index"]]
        before = m.state
        transition = m.observe(not o["fail"])
        # 维护 NotReady 计数
        if before != "not_ready" and m.state == "not_ready":
            nr_count += 1
        elif before == "not_ready" and m.state == "ready":
            nr_count -= 1
        if transition == "candidate":
            incident = o.get("incident") or ""
            bucket = stats.get(incident)
            if bucket is None:
                raise AssertionError("未归类 incident: %r" % incident)
            bucket["cand"] += 1
            if admitted < quota:
                bucket["admit"] += 1
                admitted += 1
            else:
                bucket["hold"] += 1
        if nr_count == 0:
            admitted = 0  # 舰队全恢复，闸门进入下一事件簇
    return stats


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--data", default="analysis/data")
    ap.add_argument("--artifacts", default="artifacts")
    args = ap.parse_args()
    data_dir = Path(args.data)
    art_dir = Path(args.artifacts)

    sc = load_json(data_dir / "scenario.json")
    led = load_json(data_dir / "release-records.json")
    go_results = load_json(art_dir / "probe-results.json")
    recon = load_json(art_dir / "reconciliation.json")

    errors = []
    checks = []

    # 0) 发布台账自身完整性
    n = sc["fleet"]["instances"]
    if len(led["drain_events"]) != n or len(led["add_events"]) != n:
        errors.append("发布台账 drain/add 数量不是 N=%d" % n)
    if len(led["batches"]) != led["total_batches"]:
        errors.append("发布批次数量不一致")

    # 1) 时序模型独立复算 vs Go 写出的原始结果
    expected = derive_all_outcomes(sc, led)
    emitted = {}
    outcome_path = art_dir / "probe-outcomes.jsonl"
    if not outcome_path.exists():
        errors.append("缺少 %s" % outcome_path)
    else:
        with open(outcome_path, "r", encoding="utf-8") as f:
            for line in f:
                line = line.strip()
                if line:
                    o = json.loads(line)
                    emitted[(o["group_id"], o["slot"], o["issue_at_ms"])] = o
        if set(emitted.keys()) != set(expected.keys()):
            missing = list(set(expected.keys()) - set(emitted.keys()))[:5]
            extra = list(set(emitted.keys()) - set(expected.keys()))[:5]
            errors.append("探针集合不一致：缺 %d 条（例 %s），多 %d 条（例 %s）"
                          % (len(set(expected) - set(emitted)), missing,
                             len(set(emitted) - set(expected)), extra))
        for key, exp in expected.items():
            o = emitted.get(key)
            if o is None:
                continue
            if bool(o["fail"]) != exp["fail"] or (o.get("incident") or None) != exp["incident"]:
                errors.append("探针结果不一致 %s: Go=(fail=%s,inc=%s) Python=(fail=%s,inc=%s)"
                              % (key, o["fail"], o.get("incident"), exp["fail"], exp["incident"]))

    # 2) 状态机 + 闸门独立复算 vs Go 汇总
    by_group = {}
    for o in emitted.values():
        by_group.setdefault(o["group_id"], []).append(o)

    go_by_gid = {g["group_id"]: g for g in go_results["groups"]}
    for gid in sc["probe"]["group_ids"]:
        period = sc["probe"]["periods_ms"][sc["probe"]["group_ids"].index(gid)]
        stats = replay_group(gid, period, by_group.get(gid, []), sc)
        go = go_by_gid.get(gid)
        if go is None:
            errors.append("Go 结果缺少组 %s" % gid)
            continue
        rho = sc["probe"]["timeout_ms"] / period
        mis_ratio = stats["jitter-1"]["admit"] / n
        dev_pp = (mis_ratio - rho) * 100
        pair = {
            "group": gid,
            "python": {
                "quota": stats["quota"], "rho": round(rho, 6),
                "j1_cand": stats["jitter-1"]["cand"],
                "j1_mis": stats["jitter-1"]["admit"],
                "j1_hold": stats["jitter-1"]["hold"],
                "j2_cand": stats["outage-1"]["cand"],
                "j2_admit": stats["outage-1"]["admit"],
                "j2_hold": stats["outage-1"]["hold"],
                "mis_ratio": round(mis_ratio, 6),
                "dev_pp": round(dev_pp, 2),
            },
            "go": {
                "quota": go["guard_quota"], "rho": round(go["rho"], 6),
                "j1_cand": go["j1_candidate_transitions"],
                "j1_mis": go["j1_admitted_misremoved"],
                "j1_hold": go["j1_guard_held"],
                "j2_cand": go["j2_candidate_transitions"],
                "j2_admit": go["j2_admitted_correct_removals"],
                "j2_hold": go["j2_guard_held"],
                "mis_ratio": round(go["misremove_ratio"], 6),
                "dev_pp": go["timing_deviation_pp"],
            },
            "match": True,
        }
        for k in ("quota", "j1_cand", "j1_mis", "j1_hold", "j2_cand", "j2_admit", "j2_hold"):
            if pair["python"][k] != pair["go"][k]:
                pair["match"] = False
                errors.append("%s 计数不一致 %s: py=%s go=%s"
                              % (gid, k, pair["python"][k], pair["go"][k]))
        if abs(pair["python"]["rho"] - pair["go"]["rho"]) > 1e-6:
            pair["match"] = False
            errors.append("%s rho 不一致" % gid)
        if abs(pair["python"]["mis_ratio"] - pair["go"]["mis_ratio"]) > 1e-6:
            pair["match"] = False
            errors.append("%s 误摘比例不一致" % gid)
        if abs(pair["python"]["dev_pp"] - pair["go"]["dev_pp"]) > 0.011:
            pair["match"] = False
            errors.append("%s 偏差不一致 py=%s go=%s" % (gid, pair["python"]["dev_pp"], pair["go"]["dev_pp"]))
        checks.append(pair)

    # 3) 核对结论与题面必报组
    if not recon.get("reconciled"):
        errors.append("reconciliation.json 未通过：%s" % recon.get("errors"))
    flagged = [r["group_id"] for r in recon["groups"] if r.get("misremove_gt_one")]
    if flagged != ["P5", "P10"]:
        errors.append("误摘>1 的组应为 [P5,P10]，实为 %s" % flagged)
    for r in recon["groups"]:
        if r["drain_match"]["matched"] != n:
            errors.append("%s 发布摘除匹配数=%s" % (r["group_id"], r["drain_match"]["matched"]))

    report = {"match": not errors, "checks": checks, "errors": errors}
    out_path = art_dir / "independent-check.json"
    with open(out_path, "w", encoding="utf-8") as f:
        json.dump(report, f, ensure_ascii=False, indent=2)
        f.write("\n")

    print("independent check: %s" % ("MATCH" if not errors else "MISMATCH"))
    for c in checks:
        p, g = c["python"], c["go"]
        print("  %s P=%5dms rho=%.4f quota=%2d | J1 cand=%2d mis=%2d hold=%2d r=%.2f%% dev=%+.2fpp | J2 cand=%2d admit=%2d hold=%2d | %s"
              % (c["group"], sc["probe"]["periods_ms"][sc["probe"]["group_ids"].index(c["group"])],
                 p["rho"], p["quota"], p["j1_cand"], p["j1_mis"], p["j1_hold"],
                 p["mis_ratio"] * 100, p["dev_pp"],
                 p["j2_cand"], p["j2_admit"], p["j2_hold"], "OK" if c["match"] else "DIFF"))
    if errors:
        for e in errors:
            print("  ERROR:", e, file=sys.stderr)
        sys.exit(1)
    print("all four groups reproduced independently; wrote %s" % out_path)


if __name__ == "__main__":
    main()
