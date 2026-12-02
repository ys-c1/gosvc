#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
评分翻页“第二页第一条 == 第一页最后一条”问题的可复现实验。

四个阶段（可单独运行：proof | log | analyze | bench | all）：
  proof   形式化记账恒等式 + 构造最大错位事故 + 随机配对分布校验
  log     按四组同值比例生成仿真服务访问日志（单键 / 复合键两套）+ scenarios.json
  analyze 只读访问日志与 scenarios.json，计算重复/漏读并与理论值对比，
          产出 comparison.csv / comparison.md / comparison_summary.json
  bench   真实 SQLite：单键索引 vs 扩展复合索引的稳定性、查询计划、写入吞吐与体积

口径约定（重要）：
  每页 p = 20；同值比例 r = g / p，g 为被 OFFSET=p 接缝穿过的同分分组 G 的大小。
  四组 r = 0.10 / 0.30 / 0.60 / 1.00 -> g = 2 / 6 / 12 / 20（均偶数，接缝对半切 k=g/2）。
  另加 r=0.00 无同值对照组。

纯标准库（bench 用标准库 sqlite3）。输出全部写入 ../artifacts/。
"""
from __future__ import annotations

import csv
import json
import math
import random
import sqlite3
import statistics
import sys
import time
from datetime import datetime, timedelta, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
ART = ROOT / "artifacts"
ART.mkdir(parents=True, exist_ok=True)

P = 20                       # 每页条数
RATIOS = [0.10, 0.30, 0.60, 1.00]   # 四组同值比例（含题目指定的一成、六成）
CONTROL_RATIO = 0.00
MC_SESSIONS = 1000           # 每个比例每组键集的随机会话数
FIXED_SESSIONS = 200
PROOF_TRIALS = 5000          # 证明阶段随机配对试验次数
SEED = 20261203
BASE_TS = datetime(2026, 12, 3, 8, 0, 0, tzinfo=timezone.utc)

SINGLE_KEYSET = ["score"]
COMPOSITE_KEYSET = ["score", "id"]


# ---------------------------------------------------------------------------
# 场景构造
# ---------------------------------------------------------------------------
def build_scenario(r: float) -> dict:
    """构造一个接缝被同分分组 G 穿过的翻页场景。

    分数布局（按 score DESC 排序后的结构）：
      高分组 HIGH：H = P - k 条，score=5，全部落在第 1 页；
      边界同分组 G：g 条，score=4，占据接缝两侧，第 1 页尾 k 条、第 2 页头 k 条
                    （取 k = g/2，g 为偶数；r=0 时 g=k=0，接缝恰在组界）；
      紧随组 L0：H 条，score=3，恰好填满第 2 页剩余 H 个槽；
      其余更低分记录：score=1/2，位于第 2 页之后，不参与前两页。
    id 为唯一键，按创建顺序递增；规范次序 (score DESC, id ASC) 下 G 的前 k 条
    在第 1 页、后 k 条在第 2 页，构成无争议的参考序列。
    """
    g = int(round(r * P))
    k = g // 2
    h = P - k

    rows: list[dict] = []
    next_id = 1

    high_ids = list(range(next_id, next_id + h))
    for i in range(h):
        rows.append({"id": next_id + i, "score": 5, "grp": "HIGH"})
    next_id += h

    g_ids = list(range(next_id, next_id + g))
    for gid in g_ids:
        rows.append({"id": gid, "score": 4, "grp": "G"})
    next_id += g

    l0_ids = list(range(next_id, next_id + h))
    for lid in l0_ids:
        rows.append({"id": lid, "score": 3, "grp": "L0"})
    next_id += h

    n_lower = 400
    lower_ids = []
    for i in range(n_lower):
        score = 1 if i % 3 == 0 else 2
        rows.append({"id": next_id, "score": score, "grp": "L"})
        lower_ids.append(next_id)
        next_id += 1

    canonical_top40 = [r["id"] for r in sorted(
        rows, key=lambda x: (-x["score"], x["id"]))[:P * 2]]

    # 随机独立切分下的理论值（对称对半切 k=g/2）：
    # A = 第 1 次查询中 G 落在第 1 页尾的 k 元子集；
    # C = 第 2 次查询中 G 落在其“未取回的第 1 页尾”的 k 元子集（均匀独立）；
    # 第 2 页拿到的 G 子集 = G \ C。重复 d = |A \ C|。
    if g > 0:
        e_dup = k * (g - k) / g                 # = g/4（k=g/2）
        var_dup = (k * k) / (4.0 * (g - 1)) if g > 1 else 0.25
        d_max = min(k, g - k)                   # = k
    else:
        e_dup = var_dup = d_max = 0.0

    return {
        "key": f"r{r:.2f}",
        "ratio": r,
        "g": g,
        "k": k,
        "H": h,
        "page_size": P,
        "boundary_score": 4,
        "rows": rows,
        "high_ids": high_ids,
        "g_ids": g_ids,
        "l0_ids": l0_ids,
        "lower_ids": lower_ids,
        "canonical_top40": canonical_top40,
        "theory": {"e_dup_per_session": e_dup,
                   "var_dup_per_session": var_dup,
                   "d_max_incident": d_max},
    }


def all_scenarios() -> list[dict]:
    return [build_scenario(CONTROL_RATIO)] + [build_scenario(r) for r in RATIOS]


# ---------------------------------------------------------------------------
# 查询执行模型：单键（同值次序由“数据库每次执行”随机给） vs 复合键（全序）
# ---------------------------------------------------------------------------
def execute_page(rows: list[dict], keyset: list[str], page: int,
                 limit: int, rng: random.Random | None = None):
    """执行一次分页查询，返回 (本页行, 完整有序序列)。

    keyset == ["score"]：只按评分排序；每个同值组内部用本次查询专属 RNG 随机
      排列——这正是 SQL 标准对 ORDER BY 同值行不保证次序时，数据库被允许产生
      的任意合法结果（不同执行/计划/并发状态可给出不同排列）。
    keyset == ["score","id"]：按 (score DESC, id ASC) 全序，结果逐次一致。
    """
    if keyset == COMPOSITE_KEYSET:
        ordered = sorted(rows, key=lambda x: (-x["score"], x["id"]))
    elif keyset == SINGLE_KEYSET:
        assert rng is not None
        groups: dict[int, list[dict]] = {}
        for row in rows:
            groups.setdefault(row["score"], []).append(row)
        ordered = []
        for score in sorted(groups, reverse=True):
            grp = groups[score][:]
            rng.shuffle(grp)
            ordered.extend(grp)
    else:
        raise ValueError(keyset)
    start = (page - 1) * limit
    return ordered[start:start + limit], ordered


def incident_pages(scn: dict) -> tuple[list[int], list[int], dict]:
    """构造“最大错位事故”的两次查询页面（确定性）。

    Q1（取第 1 页）G 内次序 X=G[:k] 在前、Y=G[k:] 在后 -> 第 1 页尾拿到 X；
    Q2（取第 2 页）G 内次序旋转为 Y 在前、X 在后 -> 第 2 页头拿到 X。
    于是 X 的 k 条在两页各出现一次（重复 k），Y 的 k 条两页都没读到（漏读 k）。
    """
    g_ids = scn["g_ids"]
    k = scn["k"]
    x, y = g_ids[:k], g_ids[k:]
    high, l0 = scn["high_ids"], scn["l0_ids"]
    lower = scn["lower_ids"]

    ord1 = high + x + y + l0 + lower          # Q1：G 序 X+Y
    ord2 = high + y + x + l0 + lower          # Q2：G 序 Y+X

    p1 = ord1[0:P]
    p2 = ord2[P:2 * P]
    assert len(p1) == P and len(p2) == P
    info = {
        "X_duplicated_ids": x,
        "Y_missed_ids": y,
        "page1_last_id": p1[-1],
        "page2_first_id": p2[0],
        "edge_duplicate": p1[-1] == p2[0],
    }
    return p1, p2, info


# ---------------------------------------------------------------------------
# 阶段 1：形式化恒等式的可执行证明
# ---------------------------------------------------------------------------
def stage_proof() -> dict:
    result: dict = {"page_size": P, "groups": [], "checks": []}
    checks = result["checks"]

    def check(name: str, ok: bool, detail: str = ""):
        checks.append({"name": name, "ok": bool(ok), "detail": detail})
        if not ok:
            raise AssertionError(f"证明校验失败: {name} :: {detail}")

    for scn in all_scenarios():
        r, g, k = scn["ratio"], scn["g"], scn["k"]
        g_ids = scn["g_ids"]
        g_out: dict = {"ratio": r, "g": g, "k": k}

        # --- A. 确定性最大错位事故：dup=k, miss=k, dup+miss=g ---
        p1, p2, info = incident_pages(scn)
        dup_ids = sorted(set(p1) & set(p2))
        union = set(p1) | set(p2)
        miss_ids = [gid for gid in g_ids if gid not in union]
        d_inc, m_inc = len(dup_ids), len(miss_ids)
        g_out["incident"] = {
            "duplicate_ids": dup_ids,
            "duplicate_count": d_inc,
            "missed_ids": miss_ids,
            "miss_count": m_inc,
            "dup_plus_miss": d_inc + m_inc,
            "page1_last_id": info["page1_last_id"],
            "page2_first_id": info["page2_first_id"],
            "edge_duplicate": info["edge_duplicate"],
            "literal_symptom": info["edge_duplicate"],
        }
        if g > 0:
            check(f"r={r:.2f} 事故重复数=k", d_inc == k, f"d={d_inc}, k={k}")
            check(f"r={r:.2f} 事故漏读数=k", m_inc == k, f"m={m_inc}, k={k}")
            check(f"r={r:.2f} 重复+漏读=同组大小g", d_inc + m_inc == g,
                  f"{d_inc}+{m_inc}={d_inc + m_inc} vs g={g}")
        else:
            check(f"r={r:.2f} 无同值对照组零异常",
                  d_inc == 0 and m_inc == 0, f"d={d_inc}, m={m_inc}")

        # --- B. 随机配对试验：恒有 d == m；分布均值收敛到 g/4；d <= k ---
        rng = random.Random(SEED + int(r * 1000))
        d_vals, m_vals = [], []
        d_max_seen = 0
        d_mismatch = 0
        for _ in range(PROOF_TRIALS):
            q1_rng = random.Random(rng.randrange(1 << 30))
            q2_rng = random.Random(rng.randrange(1 << 30))
            page1, _ = execute_page(scn["rows"], SINGLE_KEYSET, 1, P, q1_rng)
            page2, _ = execute_page(scn["rows"], SINGLE_KEYSET, 2, P, q2_rng)
            a = {row["id"] for row in page1 if row["grp"] == "G"}
            b = {row["id"] for row in page2 if row["grp"] == "G"}
            d = len(a & b)
            m = len(set(g_ids) - (a | b))
            d_vals.append(d)
            m_vals.append(m)
            d_max_seen = max(d_max_seen, d)
            if d != m:
                d_mismatch += 1
        check(f"r={r:.2f} 全部随机试验恒有 d==m", d_mismatch == 0,
              f"trials={PROOF_TRIALS}, mismatch={d_mismatch}")
        mean_d = statistics.fmean(d_vals)
        exp = scn["theory"]["e_dup_per_session"]
        tol = 0.06 * max(exp, 1.0) + 0.05
        check(f"r={r:.2f} 随机重复均值≈理论g/4", abs(mean_d - exp) <= tol,
              f"empirical={mean_d:.4f}, theory={exp:.4f}, trials={PROOF_TRIALS}")
        check(f"r={r:.2f} 随机重复不超过上界 min(k,g-k)=k",
              d_max_seen <= scn["theory"]["d_max_incident"],
              f"max_seen={d_max_seen}, bound={scn['theory']['d_max_incident']}")
        g_out["random_trials"] = {
            "trials": PROOF_TRIALS,
            "mean_dup": round(mean_d, 4),
            "mean_miss": round(statistics.fmean(m_vals), 4),
            "theory_mean_dup": exp,
            "empirical_max_dup": d_max_seen,
            "dup_gt0_rate": round(sum(1 for d in d_vals if d > 0) / len(d_vals), 4),
        }

        # --- C. 复合键全序：1000 次执行页面序列逐次相同 ---
        ref_p1, _ = execute_page(scn["rows"], COMPOSITE_KEYSET, 1, P)
        ref_p2, _ = execute_page(scn["rows"], COMPOSITE_KEYSET, 2, P)
        seq1 = [r["id"] for r in ref_p1]
        seq2 = [r["id"] for r in ref_p2]
        stable = True
        for t in range(1000):
            rp1, _ = execute_page(scn["rows"], COMPOSITE_KEYSET, 1, P)
            rp2, _ = execute_page(scn["rows"], COMPOSITE_KEYSET, 2, P)
            if [r["id"] for r in rp1] != seq1 or [r["id"] for r in rp2] != seq2:
                stable = False
                break
        check(f"r={r:.2f} 复合键1000次执行完全稳定", stable)
        # 复合键下两页零交集，且并集 == 规范前 40
        check(f"r={r:.2f} 复合键两页无重复",
              not (set(seq1) & set(seq2)), "composite pages intersect")
        check(f"r={r:.2f} 复合键覆盖规范前40条",
              set(seq1 + seq2) == set(scn["canonical_top40"]),
              "composite union != canonical top40")
        g_out["composite_stable"] = stable

        result["groups"].append(g_out)

    result["all_checks_passed"] = all(c["ok"] for c in checks)
    (ART / "proof_result.json").write_text(
        json.dumps(result, ensure_ascii=False, indent=2), encoding="utf-8")
    print(f"[proof] 全部 {len(checks)} 项校验通过 -> artifacts/proof_result.json")
    for g in result["groups"]:
        inc = g["incident"]
        rt = g["random_trials"]
        print(f"  r={g['ratio']:.2f} g={g['g']:>2} k={g['k']:>2} | "
              f"事故: 重{inc['duplicate_count']} 漏{inc['miss_count']} "
              f"重+漏={inc['dup_plus_miss']} (edge同={inc['edge_duplicate']}) | "
              f"随机均值重={rt['mean_dup']:.3f} (理论{rt['theory_mean_dup']:.2f}, "
              f"P(重>0)={rt['dup_gt0_rate']:.3f}) | 复合稳定={g['composite_stable']}")
    return result


# ---------------------------------------------------------------------------
# 阶段 2：生成访问日志
# ---------------------------------------------------------------------------
def _ts(idx: int) -> str:
    return (BASE_TS + timedelta(milliseconds=idx * 53)).isoformat().replace("+00:00", "Z")


def _log_record(idx: int, scn_key: str, ratio: float, keyset: list[str],
                 session_id: str, kind: str, page: int, rows_page: list[dict],
                 latency_ms: float) -> dict:
    order_by = "score DESC" if keyset == SINGLE_KEYSET else "score DESC, id ASC"
    return {
        "ts": _ts(idx),
        "request_id": f"req-{idx:07d}",
        "method": "GET",
        "path": "/api/feedback",
        "query": f"page={page}&page_size={P}&sort=" + ("score" if keyset == SINGLE_KEYSET else "score,id"),
        "status": 200,
        "latency_ms": round(latency_ms, 2),
        "scenario": scn_key,
        "tie_ratio": ratio,
        "keyset": keyset,
        "order_by": order_by,
        "session_id": session_id,
        "page": page,
        "offset": (page - 1) * P,
        "limit": P,
        "kind": kind,
        "returned_ids": [r["id"] for r in rows_page],
    }


def stage_logs() -> dict:
    scenarios = {s["key"]: {
        "ratio": s["ratio"], "g": s["g"], "k": s["k"], "H": s["H"],
        "page_size": P, "boundary_score": s["boundary_score"],
        "g_ids": s["g_ids"], "high_ids": s["high_ids"], "l0_ids": s["l0_ids"],
        "canonical_top40": s["canonical_top40"],
        "theory": s["theory"],
    } for s in all_scenarios()}
    (ART / "scenarios.json").write_text(
        json.dumps({"page_size": P, "seed": SEED,
                    "definition": "r=g/p, g=接缝穿过的同分分组大小",
                    "scenarios": scenarios}, ensure_ascii=False, indent=2),
        encoding="utf-8")

    single_path = ART / "access_log.jsonl"
    fixed_path = ART / "access_log_fixed.jsonl"
    idx = 0
    with single_path.open("w", encoding="utf-8") as f_single, \
         fixed_path.open("w", encoding="utf-8") as f_fixed:
        for scn in all_scenarios():
            key, r = scn["key"], scn["ratio"]

            # --- 单键：每个比例 1 条确定性最大错位事故 + MC_SESSIONS 场随机会话 ---
            p1_ids, p2_ids, _ = incident_pages(scn)
            incident_session = f"{key}-incident"
            for page, ids in ((1, p1_ids), (2, p2_ids)):
                rows_page = [{"id": i} for i in ids]
                idx += 1
                f_single.write(json.dumps(_log_record(
                    idx, key, r, SINGLE_KEYSET, incident_session,
                    "incident_maxshift", page, rows_page,
                    3.1 + (idx % 7) * 0.13), ensure_ascii=False) + "\n")

            for i in range(MC_SESSIONS):
                sid = f"{key}-mc-{i:05d}"
                seed = SEED + int(r * 100000) + i * 7919
                rng = random.Random(seed)
                p1, _ = execute_page(scn["rows"], SINGLE_KEYSET, 1, P, rng)
                p2, _ = execute_page(scn["rows"], SINGLE_KEYSET, 2, P, rng)
                for page, pg in ((1, p1), (2, p2)):
                    idx += 1
                    f_single.write(json.dumps(_log_record(
                        idx, key, r, SINGLE_KEYSET, sid, "monte_carlo",
                        page, pg, 2.4 + (idx % 11) * 0.17), ensure_ascii=False) + "\n")

            # --- 复合键：FIXED_SESSIONS 场（结果必然逐场相同） ---
            ref_p1, _ = execute_page(scn["rows"], COMPOSITE_KEYSET, 1, P)
            ref_p2, _ = execute_page(scn["rows"], COMPOSITE_KEYSET, 2, P)
            for i in range(FIXED_SESSIONS):
                sid = f"{key}-fixed-{i:05d}"
                for page, pg in ((1, ref_p1), (2, ref_p2)):
                    idx += 1
                    f_fixed.write(json.dumps(_log_record(
                        idx, key, r, COMPOSITE_KEYSET, sid, "composite_stable",
                        page, pg, 1.8 + (idx % 5) * 0.09), ensure_ascii=False) + "\n")

    n_single = sum(1 for _ in single_path.open(encoding="utf-8"))
    n_fixed = sum(1 for _ in fixed_path.open(encoding="utf-8"))
    print(f"[log] 单键日志 {n_single} 条 -> {single_path.name}")
    print(f"[log] 复合键日志 {n_fixed} 条 -> {fixed_path.name}")
    return {"single_records": n_single, "fixed_records": n_fixed}


# ---------------------------------------------------------------------------
# 阶段 3：只读访问日志做对比分析
# ---------------------------------------------------------------------------
def _read_log(path: Path) -> list[dict]:
    out = []
    with path.open(encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if line:
                out.append(json.loads(line))
    return out


def analyze_log_file(log_path: Path, scen_cfg: dict) -> list[dict]:
    records = _read_log(log_path)
    sessions: dict[str, list[dict]] = {}
    for rec in records:
        sessions.setdefault(rec["session_id"], []).append(rec)

    rows_out = []
    # 按 scenario × kind 聚合
    agg: dict[tuple, dict] = {}
    for sid, recs in sessions.items():
        pages = {r["page"]: r for r in recs}
        if 1 not in pages or 2 not in pages:
            continue
        r1, r2 = pages[1], pages[2]
        key_cfg = r1["scenario"]
        cfg = scen_cfg["scenarios"][key_cfg]
        kind = r1["kind"]
        keyset = tuple(r1["keyset"])
        ids1, ids2 = r1["returned_ids"], r2["returned_ids"]
        set1, set2 = set(ids1), set(ids2)
        dup_ids = sorted(set1 & set2)
        d = len(dup_ids)
        edge = ids1[-1] == ids2[0]
        g_ids = set(cfg["g_ids"])
        miss_g = len(g_ids - (set1 | set2))          # 接缝同分分组中两页都没出现的
        canon = set(cfg["canonical_top40"])
        miss_ref = len(canon - (set1 | set2))         # 相对规范前40的漏读

        ak = (key_cfg, r1["tie_ratio"], cfg["g"], keyset, kind)
        a = agg.setdefault(ak, {
            "scenario": key_cfg, "ratio": r1["tie_ratio"], "g": cfg["g"],
            "k": cfg["k"], "keyset": r1["keyset"], "kind": kind,
            "sessions": 0, "dup_total": 0, "miss_g_total": 0,
            "miss_ref_total": 0, "edge_sessions": 0, "dup_sessions": 0,
            "dup_max": 0, "dup_ids_examples": [],
        })
        a["sessions"] += 1
        a["dup_total"] += d
        a["miss_g_total"] += miss_g
        a["miss_ref_total"] += miss_ref
        a["edge_sessions"] += int(edge)
        a["dup_sessions"] += int(d > 0)
        a["dup_max"] = max(a["dup_max"], d)
        if d > 0 and len(a["dup_ids_examples"]) < 5:
            a["dup_ids_examples"].append({"session": sid, "dup_ids": dup_ids,
                                          "edge": edge})

    for a in agg.values():
        n = a["sessions"]
        if a["keyset"] == COMPOSITE_KEYSET:
            # 复合键是全序，逐次执行完全一致：理论重复/漏读均为 0
            theory_e, theory_var = 0.0, 0.0
        else:
            theory_e = scen_cfg["scenarios"][a["scenario"]]["theory"]["e_dup_per_session"]
            theory_var = scen_cfg["scenarios"][a["scenario"]]["theory"]["var_dup_per_session"]
        pred_total = theory_e * n
        delta = a["dup_total"] - pred_total
        se_total = math.sqrt(max(theory_var * n, 0.0))
        a["dup_mean"] = round(a["dup_total"] / n, 4)
        a["miss_g_mean"] = round(a["miss_g_total"] / n, 4)
        a["theory_dup_per_session"] = round(theory_e, 4)
        a["theory_dup_total"] = round(pred_total, 2)
        a["delta_total"] = round(delta, 2)
        a["delta_rel_pct"] = round(100.0 * delta / pred_total, 2) if pred_total > 0 else None
        a["z_score"] = round(delta / se_total, 2) if se_total > 0 else 0.0
        rows_out.append(a)

    order = {"incident_maxshift": 0, "monte_carlo": 1, "composite_stable": 2}
    rows_out.sort(key=lambda a: (a["ratio"], order.get(a["kind"], 9), a["keyset"]))
    return rows_out


def stage_analyze() -> dict:
    scen_cfg = json.loads((ART / "scenarios.json").read_text(encoding="utf-8"))
    single_rows = analyze_log_file(ART / "access_log.jsonl", scen_cfg)
    fixed_rows = analyze_log_file(ART / "access_log_fixed.jsonl", scen_cfg)
    all_rows = single_rows + fixed_rows

    csv_path = ART / "comparison.csv"
    fields = ["scenario", "ratio", "g", "k", "keyset", "kind", "sessions",
              "dup_sessions", "dup_total", "dup_mean", "dup_max",
              "theory_dup_per_session", "theory_dup_total",
              "delta_total", "delta_rel_pct", "z_score",
              "miss_g_total", "miss_g_mean", "miss_ref_total", "edge_sessions"]
    with csv_path.open("w", encoding="utf-8-sig", newline="") as f:
        w = csv.DictWriter(f, fieldnames=fields, extrasaction="ignore")
        w.writeheader()
        for r in all_rows:
            w.writerow({**r, "keyset": ",".join(r["keyset"])})

    summary = {"page_size": P, "rows": all_rows}
    (ART / "comparison_summary.json").write_text(
        json.dumps(summary, ensure_ascii=False, indent=2), encoding="utf-8")

    # Markdown 对比表（主表：单键 monte_carlo 四组 + 对照 + 事故 + 复合键）
    md = ["# 访问日志对比结果（每页 %d 条）\n" % P,
          "口径：`r = g / p`，`g` 为接缝同分分组大小；偏差 `Δ = 日志实测重复总数 − 理论期望重复总数`，",
          "理论期望（两次查询组内次序独立均匀）每场 `E[d] = k(g−k)/g = g/4`（对称切分 k=g/2）。\n",
          "## 主对比表：单键 `ORDER BY score`（蒙特卡洛随机会话）\n",
          "| 场景 | 同值比例 r | 分组 g | 键集 | 会话数 | 有重复会话 | 日志重复总条数 | 场均重复 | 理论场均 | 理论总条数 | 条数偏差 Δ | 相对偏差 | z | 日志漏读总条数(G) | 场均漏读 | 接缝边重复会话 |",
          "|---|---:|---:|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|"]
    for r in single_rows:
        if r["kind"] != "monte_carlo":
            continue
        rel = f"{r['delta_rel_pct']:+.2f}%" if r["delta_rel_pct"] is not None else "-"
        md.append(
            f"| {r['scenario']} | {r['ratio']:.2f} | {r['g']} | `{','.join(r['keyset'])}` | "
            f"{r['sessions']} | {r['dup_sessions']} | **{r['dup_total']}** | {r['dup_mean']} | "
            f"{r['theory_dup_per_session']} | {r['theory_dup_total']:.0f} | "
            f"**{r['delta_total']:+.1f}** | {rel} | {r['z_score']:+.2f} | "
            f"{r['miss_g_total']} | {r['miss_g_mean']} | {r['edge_sessions']} |")
    md.append("\n## 确定性最大错位事故（每比例 1 场，日志 kind=incident_maxshift）\n")
    md.append("| 场景 | r | g | 键集 | 事故重复条数 | 事故漏读条数 | 重复+漏读 | 首末条同ID(字面症状) |")
    md.append("|---|---:|---:|---|---:|---:|---:|:---:|")
    for r in single_rows:
        if r["kind"] != "incident_maxshift":
            continue
        ex = r["dup_ids_examples"][0] if r["dup_ids_examples"] else {}
        md.append(f"| {r['scenario']} | {r['ratio']:.2f} | {r['g']} | `{','.join(r['keyset'])}` | "
                  f"{r['dup_total']} | {r['miss_g_total']} | {r['dup_total'] + r['miss_g_total']} | "
                  f"{'是' if ex.get('edge') else '否（k>1 时为组级错位）'} |")
    md.append("\n## 修复后：复合键 `ORDER BY score DESC, id ASC`（access_log_fixed.jsonl）\n")
    md.append("| 场景 | r | g | 键集 | 会话数 | 重复总条数 | 漏读总条数 | 偏差 Δ |")
    md.append("|---|---:|---:|---|---:|---:|---:|---:|")
    for r in fixed_rows:
        md.append(f"| {r['scenario']} | {r['ratio']:.2f} | {r['g']} | `{','.join(r['keyset'])}` | "
                  f"{r['sessions']} | **{r['dup_total']}** | {r['miss_g_total']} | {r['delta_total']:+.1f} |")
    (ART / "comparison.md").write_text("\n".join(md) + "\n", encoding="utf-8")

    print("[analyze] -> artifacts/comparison.csv, comparison.md, comparison_summary.json")
    for r in all_rows:
        if r["kind"] == "monte_carlo":
            print(f"  {r['scenario']} r={r['ratio']:.2f} g={r['g']:>2} keyset={','.join(r['keyset']):<12} "
                  f"n={r['sessions']} dup_log={r['dup_total']:>5} mean={r['dup_mean']:.3f} "
                  f"theory={r['theory_dup_total']:>7.0f} Δ={r['delta_total']:+.1f} z={r['z_score']:+.2f} "
                  f"miss={r['miss_g_total']}")
    return {"rows": all_rows}


# ---------------------------------------------------------------------------
# 阶段 4：SQLite 真实索引 / 写入基准 / 稳定性
# ---------------------------------------------------------------------------
def _score_for(i: int) -> int:
    # 人为制造大量同值：约 30%/30%/20%/12%/8% 落在 5/4/3/2/1
    m = i % 10
    return 5 if m < 3 else 4 if m < 6 else 3 if m < 8 else 2 if m < 9 else 1


def stage_bench() -> dict:
    import tempfile
    import os
    n_rows = 100_000
    reps = 7
    rows = [(i + 1, _score_for(i), f"u{(i + 1):09d}-" + f"{(i * 2654435761) & 0xffffffff:08x}",
             f"feedback-note-{i + 1}") for i in range(n_rows)]

    configs = {
        "A_pk_only": {
            "ddl": ["CREATE TABLE fb (id INTEGER PRIMARY KEY, score INTEGER NOT NULL, "
                    "uid TEXT NOT NULL, note TEXT)"],
            "indexes": [],
            "target_order": "SELECT id FROM fb ORDER BY score DESC LIMIT 20 OFFSET ?",
            "target_args": (0,),
        },
        "B_idx_score": {
            "ddl": ["CREATE TABLE fb (id INTEGER PRIMARY KEY, score INTEGER NOT NULL, "
                    "uid TEXT NOT NULL, note TEXT)"],
            "indexes": ["CREATE INDEX idx_fb_score ON fb(score)"],
            "target_order": "SELECT id FROM fb ORDER BY score DESC LIMIT 20 OFFSET ?",
            "target_args": (0,),
        },
        "C_idx_score_id": {
            "ddl": ["CREATE TABLE fb (id INTEGER PRIMARY KEY, score INTEGER NOT NULL, "
                    "uid TEXT NOT NULL, note TEXT)"],
            "indexes": ["CREATE INDEX idx_fb_score_id ON fb(score DESC, id ASC)"],
            "target_order": "SELECT id FROM fb ORDER BY score DESC, id ASC LIMIT 20 OFFSET ?",
            "target_args": (0,),
        },
        "D_idx_score_uid": {
            "ddl": ["CREATE TABLE fb (id INTEGER PRIMARY KEY, score INTEGER NOT NULL, "
                    "uid TEXT NOT NULL, note TEXT)"],
            "indexes": ["CREATE INDEX idx_fb_score_uid ON fb(score DESC, uid ASC)"],
            "target_order": "SELECT id FROM fb ORDER BY score DESC, uid ASC LIMIT 20 OFFSET ?",
            "target_args": (0,),
        },
        "E_score_plus_unique_uid": {
            "ddl": ["CREATE TABLE fb (id INTEGER PRIMARY KEY, score INTEGER NOT NULL, "
                    "uid TEXT NOT NULL, note TEXT)"],
            "indexes": ["CREATE INDEX idx_fb_score ON fb(score)",
                        "CREATE UNIQUE INDEX uq_fb_uid ON fb(uid)"],
            "target_order": "SELECT id FROM fb ORDER BY score DESC, id ASC LIMIT 20 OFFSET ?",
            "target_args": (0,),
        },
    }

    result: dict = {"engine": f"sqlite {sqlite3.sqlite_version}", "n_rows": n_rows,
                    "insert_reps": reps, "configs": {}}
    keep_db: dict[str, str] = {}
    tmpdir = Path(tempfile.mkdtemp(prefix="pagbench_"))

    for name, cfg in configs.items():
        timings, sizes, page_counts = [], [], []
        db_path = tmpdir / f"{name}.db"
        for rep in range(reps):
            if db_path.exists():
                db_path.unlink()
            conn = sqlite3.connect(str(db_path), isolation_level=None)
            conn.execute("PRAGMA synchronous=NORMAL")
            for ddl in cfg["ddl"]:
                conn.execute(ddl)
            for idx_ddl in cfg["indexes"]:
                conn.execute(idx_ddl)
            t0 = time.perf_counter()
            conn.execute("BEGIN")
            conn.executemany(
                "INSERT INTO fb(id, score, uid, note) VALUES (?,?,?,?)", rows)
            conn.commit()
            dt = time.perf_counter() - t0
            timings.append(dt)
            conn.close()
            sizes.append(db_path.stat().st_size)
            c = sqlite3.connect(str(db_path))
            page_counts.append(c.execute("PRAGMA page_count").fetchone()[0])
            c.close()
        keep_db[name] = str(db_path)

        med = statistics.median(timings)
        t_min = min(timings)
        # 查询计划与查询时延（在最后一次的库上）
        conn = sqlite3.connect(str(db_path))
        eqp_single = conn.execute(
            "EXPLAIN QUERY PLAN SELECT id FROM fb ORDER BY score DESC LIMIT 20 OFFSET 0"
        ).fetchall()
        eqp_composite = conn.execute(
            "EXPLAIN QUERY PLAN SELECT id FROM fb ORDER BY score DESC, id ASC LIMIT 20 OFFSET 0"
        ).fetchall()
        eqp = {"single_score": [" ".join(str(x) for x in row[1:]) for row in eqp_single],
               "composite_score_id": [" ".join(str(x) for x in row[1:]) for row in eqp_composite]}

        # 分页对查询时延（page1+page2，各 30 轮，取中位数 ms）
        qtimes = []
        q_sql = cfg["target_order"]
        for _ in range(30):
            t0 = time.perf_counter()
            conn.execute(q_sql, (0,)).fetchall()
            conn.execute(q_sql.replace("OFFSET ?", "OFFSET 20"), ()).fetchall() \
                if "?" in q_sql else conn.execute(q_sql).fetchall()
            qtimes.append((time.perf_counter() - t0) * 1000)
        q_med = statistics.median(qtimes)

        # 同一“修复后全序查询” ORDER BY score DESC, id ASC 在每种索引配置下的直接时延
        fixed_comp_sql = ("SELECT id FROM fb ORDER BY score DESC, id ASC "
                          "LIMIT 20 OFFSET ?")
        fc_times = []
        for _ in range(30):
            t0 = time.perf_counter()
            conn.execute(fixed_comp_sql, (0,)).fetchall()
            conn.execute(fixed_comp_sql, (20,)).fetchall()
            fc_times.append((time.perf_counter() - t0) * 1000)
        fixed_comp_med = statistics.median(fc_times)

        # 稳定性：复合键重复 10 次序列一致；单键在 SQLite 上也记录（预期因 rowid 隐式 tiebreak 而一致）
        def seq(sql, off):
            return [r[0] for r in conn.execute(sql, (off,)).fetchall()] if "?" in sql \
                else [r[0] for r in conn.execute(sql).fetchall()]
        comp_sql = "SELECT id FROM fb ORDER BY score DESC, id ASC LIMIT 20 OFFSET ?"
        ref = seq(comp_sql, 0) + seq(comp_sql, 20)
        comp_stable = all(
            seq(comp_sql, 0) + seq(comp_sql, 20) == ref for _ in range(10))
        single_sql = "SELECT id FROM fb ORDER BY score DESC LIMIT 20 OFFSET ?"
        sref = seq(single_sql, 0) + seq(single_sql, 20)
        single_stable_sqlite = all(
            seq(single_sql, 0) + seq(single_sql, 20) == sref for _ in range(10))
        conn.close()

        result["configs"][name] = {
            "indexes": cfg["indexes"],
            "insert_seconds_reps": [round(t, 4) for t in timings],
            "insert_seconds_median": round(med, 4),
            "insert_seconds_min": round(t_min, 4),
            "insert_rows_per_sec_median": round(n_rows / med, 1),
            "insert_rows_per_sec_min_run": round(n_rows / t_min, 1),
            "db_bytes_median": int(statistics.median(sizes)),
            "db_mib_median": round(statistics.median(sizes) / 1024 / 1024, 2),
            "page_count_median": int(statistics.median(page_counts)),
            "query_pair_ms_median": round(q_med, 3),
            "composite_fixed_query_pair_ms_median": round(fixed_comp_med, 3),
            "eqp": eqp,
            "composite_10_runs_identical": comp_stable,
            "single_key_10_runs_identical_in_sqlite": single_stable_sqlite,
        }

    b = result["configs"]["B_idx_score"]["insert_seconds_median"]
    result["write_cost_vs_B_idx_score"] = {
        "C_idx_score_id_insert_pct": round(
            100 * (result["configs"]["C_idx_score_id"]["insert_seconds_median"] / b - 1), 2),
        "D_idx_score_uid_insert_pct": round(
            100 * (result["configs"]["D_idx_score_uid"]["insert_seconds_median"] / b - 1), 2),
        "E_score_plus_unique_uid_insert_pct": round(
            100 * (result["configs"]["E_score_plus_unique_uid"]["insert_seconds_median"] / b - 1), 2),
        "A_pk_only_insert_pct_vs_B": round(
            100 * (result["configs"]["A_pk_only"]["insert_seconds_median"] / b - 1), 2),
        "C_db_size_pct_vs_B": round(
            100 * (result["configs"]["C_idx_score_id"]["db_bytes_median"]
                   / result["configs"]["B_idx_score"]["db_bytes_median"] - 1), 2),
        "D_db_size_pct_vs_B": round(
            100 * (result["configs"]["D_idx_score_uid"]["db_bytes_median"]
                   / result["configs"]["B_idx_score"]["db_bytes_median"] - 1), 2),
        "E_db_size_pct_vs_B": round(
            100 * (result["configs"]["E_score_plus_unique_uid"]["db_bytes_median"]
                   / result["configs"]["B_idx_score"]["db_bytes_median"] - 1), 2),
        # 以各配置最快一轮（min）口径再算一次，排除调度噪声
        "min_run_C_vs_B_pct": round(
            100 * (result["configs"]["C_idx_score_id"]["insert_seconds_min"]
                   / result["configs"]["B_idx_score"]["insert_seconds_min"] - 1), 2),
        "min_run_D_vs_B_pct": round(
            100 * (result["configs"]["D_idx_score_uid"]["insert_seconds_min"]
                   / result["configs"]["B_idx_score"]["insert_seconds_min"] - 1), 2),
        "min_run_E_vs_B_pct": round(
            100 * (result["configs"]["E_score_plus_unique_uid"]["insert_seconds_min"]
                   / result["configs"]["B_idx_score"]["insert_seconds_min"] - 1), 2),
    }
    result["note"] = (
        "SQLite 中 INTEGER PRIMARY KEY 即 rowid，单列索引 (score) 的叶子键已隐式附带 rowid，"
        "因此 C 与 B 的写入/体积差可能很小；这是引擎特定的隐式 tiebreak，"
        "SQL 标准不保证、跨引擎(MySQL/PostgreSQL 计划/并行)不可依赖。"
        "D 用宽唯一键 uid 显式扩展、E 维持两个索引，更能体现‘索引跟着扩展/唯一键另建索引’的写入成本。")
    (ART / "bench_result.json").write_text(
        json.dumps(result, ensure_ascii=False, indent=2), encoding="utf-8")
    print("[bench] -> artifacts/bench_result.json")
    for name, c in result["configs"].items():
        print(f"  {name:<26} insert中位 {c['insert_seconds_median']:>6.3f}s "
              f"(min {c['insert_seconds_min']:>6.3f}, {c['insert_rows_per_sec_median']:>9.0f} rows/s) "
              f"db={c['db_mib_median']:>6.2f}MiB 目标查询对={c['query_pair_ms_median']:>7.3f}ms "
              f"固定复合查询对={c['composite_fixed_query_pair_ms_median']:>7.3f}ms "
              f"复合稳定={c['composite_10_runs_identical']}")
    print("  写入相对 B 的变化:", json.dumps(result["write_cost_vs_B_idx_score"], ensure_ascii=False))
    return result


# ---------------------------------------------------------------------------
def main() -> int:
    stage = sys.argv[1] if len(sys.argv) > 1 else "all"
    if stage in ("proof", "all"):
        stage_proof()
    if stage in ("log", "all"):
        stage_logs()
    if stage in ("analyze", "all"):
        stage_analyze()
    if stage in ("bench", "all"):
        stage_bench()
    if stage == "all":
        print("\n全部阶段完成。关键产物：")
        for name in ["proof_result.json", "scenarios.json", "access_log.jsonl",
                     "access_log_fixed.jsonl", "comparison.csv", "comparison.md",
                     "comparison_summary.json", "bench_result.json"]:
            p = ART / name
            print(f"  artifacts/{name}  ({p.stat().st_size if p.exists() else 'MISSING'} bytes)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
