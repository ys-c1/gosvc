#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""独立校验：不 import sim，只消费 logs/ 与 tables/，逐条证明三个命题。"""
import csv
import json
import os
import sys

ROOT = os.path.dirname(os.path.abspath(__file__))
LOG_DIR = os.path.join(ROOT, "logs")
TAB_DIR = os.path.join(ROOT, "tables")
FAILS = []


def check(cond, msg):
    print(("PASS" if cond else "FAIL"), "-", msg)
    if not cond:
        FAILS.append(msg)


def load(run):
    with open(os.path.join(LOG_DIR, run + ".jsonl")) as f:
        return [json.loads(x) for x in f]


def failover_segments(logs):
    """从日志重建：每次 failover 之后到下一次 dial_ok 之间的 dial_fail 序列。
    首个 dial_ok 即关闭故障段，忽略恢复期之后的正常拨号事件。"""
    segs, cur = [], None
    for r in logs:
        if r["event"] == "failover":
            cur = {"f": r["t"], "fails": [], "recover": None,
                   "primary": r["primary"]}
            segs.append(cur)
        elif r["event"] == "dial_fail" and cur is not None and cur["recover"] is None:
            cur["fails"].append(r)
        elif r["event"] == "dial_ok" and cur is not None and cur["recover"] is None:
            cur["recover"] = r["t"]
    return segs


def main():
    # ---------- P1 写死地址：必然中断，时长 == L，零 DNS 查询 ----------
    hc = load("hardcoded")
    q = [r for r in hc if r["event"] == "dns_query"]
    check(len(q) == 0, "P1.1 写死地址模式全程 DNS 查询数=0（实际 %d）" % len(q))
    segs = failover_segments(hc)
    check(len(segs) == 2, "P1.2 两次切换各产生一个故障段（实际 %d 个）" % len(segs))
    for i, (seg, L) in enumerate(zip(segs, (120, 300)), 1):
        outage = seg["recover"] - seg["f"]
        check(outage == L and len(seg["fails"]) == L,
              f"P1.3 切换#{i} 中断时长={outage}s == 配置延迟 L={L}s，"
              f"失败拨号={len(seg['fails'])} == {L}")
        # 所有失败拨号目标都不是当前主库
        stale = {r["target"] for r in seg["fails"]}
        check(stale == {"10.0.0.10"} or stale == {"10.0.0.20"},
              f"P1.4 切换#{i} 全部 {len(seg['fails'])} 次拨号打向旧地址 {stale}")
        check(all(r["target"] != seg["primary"] for r in seg["fails"]),
              f"P1.5 切换#{i} 故障期无一次拨号命中新主库 {seg['primary']}")

    # ---------- P2 域名：自动跟上，但 0 < W <= TTL，残留期连旧地址 ----------
    for run, ttl in (("domain_ttl5", 5), ("domain_ttl30", 30),
                     ("domain_ttl300", 300), ("domain_ttl600", 600)):
        logs = load(run)
        segs = failover_segments(logs)
        check(len(segs) == 2, f"P2.1 {run} 两次切换均有故障段（实际 {len(segs)}）")
        for i, seg in enumerate(segs, 1):
            w = seg["recover"] - seg["f"]
            check(0 < w <= ttl,
                  f"P2.2 {run} 切换#{i} 残留窗口 W={w}s 满足 0<W<=TTL={ttl}")
            check(len(seg["fails"]) == w,
                  f"P2.3 {run} 切换#{i} 失败数={len(seg['fails'])} == W={w}")
            check(all(r["target"] != seg["primary"] for r in seg["fails"]),
                  f"P2.4 {run} 切换#{i} 残留期 {len(seg['fails'])} 次拨号全部指向旧地址")
        # 恢复后首个 dial_ok 目标 == 当前主库，且该次解析由 E5 触发
        ok = [r for r in logs if r["event"] == "dial_ok"]
        check(ok and ok[-1]["target"] == ok[-1]["primary"],
              f"P2.5 {run} 最终连接池落在新主库 {ok[-1]['primary']}，自动跟上切换")
        e5 = [r for r in logs if r["event"] == "dns_query" and r["trigger"] == "E5"]
        check(len(e5) >= 1, f"P2.6 {run} 恢复依赖 TTL 到期事件 E5（观测 {len(e5)} 次）")

    # ---------- P3 重连条件集合 == 可触发重解析的事件集合，|R|=5 ----------
    with open(os.path.join(TAB_DIR, "trigger_events.csv")) as f:
        rows = list(csv.DictReader(f))
    events = {r["event"] for r in rows if r["run"] == "domain_ttl600_hardened"}
    check(events == {"E1", "E2", "E3", "E4", "E5"},
          "P3.1 重解析事件集合 R={E1..E5}，基数 |R|=%d（要求 5）" % len(events))

    # 5 个事件的有效性由主加固 Run（E1/E2/E3/E5）与 E4 微场景（E4）联合覆盖
    eff = {}
    for r in rows:
        if r["run"] in ("domain_ttl600_hardened", "domain_e4_micro"):
            eff[r["event"]] = eff.get(r["event"], 0) + int(r["effective"])
    check(all(v >= 1 for v in eff.values()) and len(eff) == 5,
          "P3.2 五个事件均至少有效触发一次重解析（联合两 Run）：" + str(eff))

    base = {}
    for r in rows:
        if r["run"] == "domain_ttl600":
            base[r["event"]] = (int(r["observed"]), int(r["effective"]))
    check(base["E1"][1] == 0 and base["E2"][1] == 0 and base["E4"][1] == 0
          and base["E3"][1] >= 1 and base["E5"][1] >= 1
          and base["E1"][0] > 0 and base["E4"][0] > 0,
          "P3.3 基线组仅 {E3,E5} 有效；E1/E2/E4 effective=0，"
          f"但 E1 observed={base['E1'][0]}、E4 observed={base['E4'][0]} "
          "（事件在发生，只是策略没接入）")

    # 写死地址：E1 事件实际在发生（420 次拨号黑洞），但零有效重解析
    hc_e1 = next(r for r in rows if r["run"] == "hardcoded" and r["event"] == "E1")
    check(int(hc_e1["observed"]) == 420 and int(hc_e1["effective"]) == 0,
          f"P3.4 写死地址组 E1 observed={hc_e1['observed']}（故障客观存在），"
          "effective=0（无重解析路径，事件被静默丢弃）")

    # E4 微场景：E4 必须是唯一的恢复触发，E1 不得生效
    micro = {r["event"]: (int(r["observed"]), int(r["effective"]))
             for r in rows if r["run"] == "domain_e4_micro"}
    check(micro["E4"][1] == 1 and micro["E1"][1] == 0 and micro["E2"][1] == 0,
          f"P3.5 E4微场景中 E4 effective=1 且 E1/E2 effective=0：{micro}")

    # ---------- 加固对照：同 TTL=600 下 W 从数百秒坍缩到 <= D=3 ----------
    hlogs = load("domain_ttl600_hardened")
    for i, seg in enumerate(failover_segments(hlogs), 1):
        w = seg["recover"] - seg["f"]
        check(w <= 3 and len(seg["fails"]) <= 3,
              f"P3.6 加固组切换#{i} W={w}s 失败={len(seg['fails'])}，"
              "坍缩到拨号超时 D=3s 量级（基线同 TTL 为 189/432s）")

    # ---------- 台账与日志一致性（防手工表与原始日志脱节）----------
    with open(os.path.join(TAB_DIR, "failure_ledger.csv")) as f:
        ledger = list(csv.DictReader(f))
    check(len(ledger) == 13,
          f"台账行数=13（4组TTL×2 + 写死×2 + 加固×2 + E4微场景×1，实际 {len(ledger)}）")
    for row in ledger:
        check(int(row["failures"]) == int(row["expected_failures"]),
              f"台账 {row['run']}#{row['failover']} 失败数与期望值一致")

    print()
    if FAILS:
        print(f"== {len(FAILS)} 项断言失败 ==")
        sys.exit(1)
    print("== 全部断言通过 ==")


if __name__ == "__main__":
    main()
