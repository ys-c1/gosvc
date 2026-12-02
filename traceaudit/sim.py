# -*- coding: utf-8 -*-
"""三服务调用链追踪号断裂排查模拟器（确定性，可复现）。

模型：
  服务 A / B / C 三个进程；跨进程调用边（出口）：
      A->B, B->C, C->A, A->C 共 4 条。
  基线缺陷：
    1. B 的入口中间件无条件重新生成追踪号（对应 mw.RequestID 反模式：从不读入站头）；
    2. C->A 出口有 10% 概率把 X-Trace-Id 头丢掉（代表“没透传/下游收不到”）。
  入口 A 对首个 span 生成初始追踪号；其后每个进程入口：
    - 策略 accept     : 有入站头就沿用，没有才生成；
    - 策略 regenerate : 无论有没有入站头都重新生成。
  一次“断裂”定义为相邻两个 span 的追踪号不同；段数 = 断点数 + 1。
"""
from __future__ import annotations

import itertools
import json
import random
from collections import Counter, defaultdict
from dataclasses import dataclass, field

BASE_SEED = 20261203
HEADER = "X-Trace-Id"
SERVICES = ("A", "B", "C")
DEPTHS = (2, 4, 6, 8)          # 四组调用深度
N_PER_GROUP = 1000             # 每组请求数
P_SHARE = 0.70                 # 命中 B 的路径模板占比
STRIP_P = 0.10                 # C->A 出口丢头概率


def build_path(template: str, d: int) -> list[str]:
    """构造长度为 d 个 span 的调用路径（d-1 条跨进程边）。"""
    if template == "P":          # 经过 B：A,B,C,A,C,A,...
        seq = ["A", "B"]
        cyc = itertools.cycle(["C", "A"])
    else:                        # 不经过 B：A,C,A,C,...
        seq = ["A"]
        cyc = itertools.cycle(["C", "A"])
    while len(seq) < d:
        seq.append(next(cyc))
    return seq


@dataclass
class Span:
    trace_id: str
    service: str
    hop: int


@dataclass
class TraceResult:
    trace_no: int
    template: str
    depth: int
    path: list[str]
    spans: list[Span] = field(default_factory=list)
    breaks: list[tuple[tuple[str, str], str]] = field(default_factory=list)
    # 断点按成因分两类
    regen_breaks: list[tuple[str, str]] = field(default_factory=list)
    missing_breaks: list[tuple[str, str]] = field(default_factory=list)

    @property
    def segments(self) -> int:
        ids = [s.trace_id for s in self.spans]
        return 1 + sum(1 for x, y in zip(ids, ids[1:]) if x != y)


def run_trace(trace_no: int, template: str, d: int,
              ingress: dict[str, str], strip_p: float) -> TraceResult:
    rng = random.Random(BASE_SEED + trace_no)   # 各场景同一请求使用同一随机序列
    path = build_path(template, d)
    res = TraceResult(trace_no, template, d, path)

    root = f"T{trace_no:05d}"
    tid = root                                  # 入口 A 生成初始追踪号
    res.spans.append(Span(tid, path[0], 0))

    for i in range(d - 1):
        edge = (path[i], path[i + 1])
        # ---- 出口侧：是否注入透传头 ----
        injected = True
        if edge == ("C", "A") and rng.random() < strip_p:
            injected = False
        inbound = tid if injected else None
        # ---- 入口侧：accept 还是 regenerate ----
        dst = path[i + 1]
        if ingress[dst] == "regenerate":
            tid = f"{root}-r{i + 1}"
            res.breaks.append((edge, "regenerate"))
            res.regen_breaks.append(edge)
        elif inbound is None:
            tid = f"{root}-g{i + 1}"
            res.breaks.append((edge, "missing-header-generate"))
            res.missing_breaks.append(edge)
        # accept 且有头：tid 不变，链路连续
        res.spans.append(Span(tid, dst, i + 1))

    assert res.segments == 1 + len(res.breaks)  # 恒等式：段数=断点数+1
    return res


def run_scenario(name: str, ingress: dict[str, str], strip_p: float) -> dict:
    groups: dict[int, list[TraceResult]] = {}
    no = 0
    for d in DEPTHS:
        bucket = []
        for k in range(N_PER_GROUP):
            template = "P" if k < round(N_PER_GROUP * P_SHARE) else "Q"
            bucket.append(run_trace(no, template, d, ingress, strip_p))
            no += 1
        groups[d] = bucket
    return {"name": name, "ingress": ingress, "strip_p": strip_p, "groups": groups}


def ca_crossings(d: int) -> int:
    """两条模板在深度 d 下经过 C->A 出口的次数（相等）。"""
    return d // 2 - 1


def summarize(scn: dict) -> list[dict]:
    rows = []
    for d in DEPTHS:
        bucket = scn["groups"][d]
        n = len(bucket)
        edges = sorted({(tr.path[i], tr.path[i + 1])
                        for tr in bucket for i in range(d - 1)})
        regen = sum(len(tr.regen_breaks) for tr in bucket)
        missing = sum(len(tr.missing_breaks) for tr in bucket)
        broken = sum(1 for tr in bucket if tr.breaks)
        spans_emitted = n * d
        segments_total = sum(tr.segments for tr in bucket)
        # 期望：Q 模板在 m 次 C->A 中至少丢一次头即断；P 必被 B 重建一次
        m = ca_crossings(d)
        q_broken_exp = (n - round(n * P_SHARE)) * (1 - (1 - STRIP_P) ** m)
        broken_exp = round(n * P_SHARE) + q_broken_exp
        rate_exp = broken_exp / n
        rows.append({
            "depth": d,
            "traces": n,
            "propagation_points": d - 1,
            "edges": [f"{a}->{b}" for a, b in edges],
            "regen_breaks": regen,
            "missing_breaks": missing,
            "broken_observed": broken,
            "broken_expected": round(broken_exp, 1),
            "rate_observed": round(broken / n, 4),
            "rate_expected": round(rate_exp, 4),
            "baseline_rate": P_SHARE,
            "deviation_pp_vs_baseline": round((broken / n - P_SHARE) * 100, 2),
            "spans_emitted": spans_emitted,
            "segments_total": segments_total,
            "identity_check": segments_total == n + regen + missing,
        })
    return rows


def lemma1(scn: dict) -> dict:
    """命题一：断裂点 == 重新生成追踪号的位置，断点数 == 重建次数。"""
    regen_breakpoints = 0
    locations = Counter()
    for bucket in scn["groups"].values():
        for tr in bucket:
            for edge, kind in tr.breaks:
                if kind == "regenerate":
                    regen_breakpoints += 1
                    locations[f"{edge[0]}->{edge[1]}"] += 1
    # B 的入口 span 数（根 span 除外）即追踪号重建事件数
    b_ingress = sum(1 for bucket in scn["groups"].values() for tr in bucket
                    for s in tr.spans if s.service == "B" and s.hop > 0)
    return {
        "regenerate_events_at_B": b_ingress,
        "breakpoints_attributed_to_regenerate": regen_breakpoints,
        "equal": b_ingress == regen_breakpoints,
        "breakpoint_locations": dict(locations),
    }


def boundary_set(scn: dict) -> dict:
    """命题三：必须透传的边界集合 == 跨进程调用出口集合。"""
    egresses = sorted({f"{a}->{b}" for bucket in scn["groups"].values()
                       for tr in bucket for a, b in
                       [(tr.path[i], tr.path[i + 1]) for i in range(tr.depth - 1)]})
    per_depth = {d: d - 1 for d in DEPTHS}
    return {"egress_boundaries": egresses, "cardinality": len(egresses),
            "propagation_points_per_trace": per_depth}


def main() -> None:
    baseline_ingress = {"A": "accept", "B": "regenerate", "C": "accept"}
    scenarios = [
        run_scenario("基线：B 重建 + C->A 10%丢头",
                     dict(baseline_ingress), STRIP_P),
        run_scenario("只强制出口透传（头全发），但 B 仍不接受",
                     dict(baseline_ingress), 0.0),
        run_scenario("入口全接受，但 C->A 仍 10%丢头",
                     {"A": "accept", "B": "accept", "C": "accept"}, STRIP_P),
        run_scenario("全量修复：出口全注入 + 入口全接受",
                     {"A": "accept", "B": "accept", "C": "accept"}, 0.0),
        run_scenario("缺一个边界：A 改为入口重建（其余全透传）",
                     {"A": "regenerate", "B": "accept", "C": "accept"}, 0.0),
    ]
    base = scenarios[0]
    out = {
        "header": HEADER,
        "services": list(SERVICES),
        "depths": list(DEPTHS),
        "n_per_group": N_PER_GROUP,
        "p_share": P_SHARE,
        "strip_p": STRIP_P,
        "lemma1": lemma1(base),
        "boundary": boundary_set(base),
        "scenarios": [],
        "examples": {},
    }
    for scn in scenarios:
        out["scenarios"].append({
            "name": scn["name"], "ingress": scn["ingress"],
            "strip_p": scn["strip_p"], "summary": summarize(scn),
            "total_broken": sum(1 for bucket in scn["groups"].values()
                                for tr in bucket if tr.breaks),
            "total_segments": sum(tr.segments for bucket in scn["groups"].values()
                                  for tr in bucket),
        })

    # ---- 示例：深度 2 与深度 6，服务 A/B/C ----
    def first(template: str, d: int, pred=lambda tr: True):
        return next(tr for tr in base["groups"][d]
                    if tr.template == template and pred(tr))

    ex2 = first("P", 2)
    ex6_regen = first("P", 6, lambda tr: not tr.missing_breaks)
    ex6_strip = first("Q", 6, lambda tr: tr.missing_breaks)

    def render(tr: TraceResult) -> dict:
        return {
            "trace": tr.trace_no, "template": tr.template, "depth": tr.depth,
            "path": tr.path,
            "spans": [{"hop": s.hop, "service": s.service,
                       "trace_id": s.trace_id} for s in tr.spans],
            "breaks": [{"edge": f"{a}->{b}", "reason": k}
                       for (a, b), k in tr.breaks],
            "segments": tr.segments,
        }

    out["examples"] = {
        "depth2_P_through_B": render(ex2),
        "depth6_P_regen_only": render(ex6_regen),
        "depth6_Q_strip_at_CA": render(ex6_strip),
    }
    # 同一条 d=2 追踪在四个场景下的段数，直观证明命题二
    ex2_across = []
    for scn in scenarios:
        tr = next(t for t in scn["groups"][2] if t.trace_no == ex2.trace_no)
        ex2_across.append({"scenario": scn["name"], "segments": tr.segments,
                           "breaks": [f"{a}->{b}:{k}" for (a, b), k in tr.breaks]})
    out["examples"]["same_trace_depth2_across_scenarios"] = ex2_across

    with open("artifacts/trace_audit.json", "w", encoding="utf-8") as f:
        json.dump(out, f, ensure_ascii=False, indent=2)

    # ---- 控制台输出 ----
    print("== 命题一：断点 == 重建位置 ==")
    print(json.dumps(out["lemma1"], ensure_ascii=False, indent=2))
    print("\n== 命题三：边界集合 ==")
    print(json.dumps(out["boundary"], ensure_ascii=False, indent=2))
    for s in out["scenarios"]:
        print(f"\n== {s['name']} | 断链请求总数={s['total_broken']} 段总数={s['total_segments']} ==")
        for r in s["summary"]:
            print(f"d={r['depth']} 边界点={r['propagation_points']} "
                  f"重建断点={r['regen_breaks']} 丢头断点={r['missing_breaks']} "
                  f"断链={r['broken_observed']}(期望{r['broken_expected']}) "
                  f"占比={r['rate_observed']:.3f}(期望{r['rate_expected']:.3f}) "
                  f"偏差={r['deviation_pp_vs_baseline']:+.2f}pp "
                  f"记录核对={r['identity_check']} 边={r['edges']}")
    print("\n== 示例 ==")
    print(json.dumps(out["examples"], ensure_ascii=False, indent=2))


if __name__ == "__main__":
    main()
