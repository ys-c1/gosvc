#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
熔断粒度影响面模型（可复算）
============================

任务：一个下游(pay-svc)变慢，服务级单熔断把全部 20 个接口一起切断，
连不依赖该下游的接口也被牵连。本脚本：

  1. 固定 20 个接口 / 4 个下游依赖 / 依赖矩阵（含仓库骨架中真实路由）；
  2. 构造事故 INC-2026-1203 的故障记录（依赖层真实传导集合 R）；
  3. 对 4 个可选聚合维度（服务 / 依赖 / 接口 / 接口×依赖）做熔断影响模拟；
  4. 按题目公式 影响面 B = N * p 计算依赖加权影响面，并与故障记录核对，
     输出牵连集合、占比偏差、混淆矩阵；
  5. 计算各粒度配置成本，验证 C = D * I 的增长律；
  6. 落盘 CSV / JSON，并向 stdout 打印 Markdown 表格供报告引用。

只使用标准库；可用 `python3 -I analysis/cb_granularity_model.py` 运行。
所有数字均由本文件确定性生成，无随机数、无外部数据。
"""

from __future__ import annotations

import csv
import json
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
OUT = ROOT / "artifacts" / "circuit-granularity"
OUT.mkdir(parents=True, exist_ok=True)

# ---------------------------------------------------------------------------
# 1. 领域数据：20 个接口 + 4 个下游依赖
# ---------------------------------------------------------------------------

DEPENDENCIES = [
    ("user-svc",  "用户服务"),
    ("order-svc", "订单服务"),
    ("pay-svc",   "支付服务（本次变慢的下游）"),
    ("stock-svc", "库存服务"),
]
DEP_IDS = [d for d, _ in DEPENDENCIES]
D = len(DEP_IDS)          # 依赖数 = 4
I = 20                    # 接口数 = 20

FAULT_DEP = "pay-svc"     # 事故中变慢的下游

# (id, method, path, 中文名, 依赖列表)
# E01 / E03 与仓库 cmd/gosvc/main.go 中注册的真实路由对应。
ENDPOINTS = [
    ("E01", "GET",  "/health",                "健康检查（本地聚合）",        []),
    ("E02", "GET",  "/version",               "版本信息（本地）",            []),
    ("E03", "POST", "/orders/:id/pay",        "订单支付（骨架 demo 路由）",  ["order-svc", "pay-svc"]),
    ("E04", "GET",  "/orders/:id",            "订单详情",                    ["order-svc"]),
    ("E05", "POST", "/orders",                "创建订单",                    ["order-svc", "stock-svc"]),
    ("E06", "GET",  "/orders/:id/items",      "订单商品明细",                ["order-svc"]),
    ("E07", "POST", "/payments/:id/callback", "支付回调",                    ["pay-svc"]),
    ("E08", "GET",  "/payments/:id",          "支付单查询",                  ["pay-svc"]),
    ("E09", "GET",  "/users/:id",             "用户资料",                    ["user-svc"]),
    ("E10", "POST", "/users/login",           "用户登录",                    ["user-svc"]),
    ("E11", "GET",  "/users/:id/orders",      "用户订单列表",                ["user-svc", "order-svc"]),
    ("E12", "POST", "/refunds",               "退款申请",                    ["pay-svc", "order-svc"]),
    ("E13", "GET",  "/refunds/:id",           "退款单查询",                  ["pay-svc"]),
    ("E14", "POST", "/cart/items",            "加入购物车",                  ["user-svc", "stock-svc"]),
    ("E15", "GET",  "/cart",                  "购物车查询",                  ["user-svc"]),
    ("E16", "POST", "/checkout",              "结算下单",                    ["order-svc", "pay-svc", "stock-svc"]),
    ("E17", "GET",  "/products/:id",          "商品详情",                    ["stock-svc"]),
    ("E18", "GET",  "/products",              "商品列表",                    ["stock-svc"]),
    ("E19", "POST", "/inventory/lock",        "库存锁定",                    ["stock-svc"]),
    ("E20", "GET",  "/metrics/local",         "本地指标",                    []),
]
assert len(ENDPOINTS) == I

EP_BY_ID = {eid: {"id": eid, "method": m, "path": p, "name": n, "deps": deps}
           for eid, m, p, n, deps in ENDPOINTS}
ALL_IDS = [eid for eid, *_ in ENDPOINTS]

# 依赖矩阵（布尔）与真实边
MATRIX = {eid: {d: (d in deps) for d in DEP_IDS} for eid, *_rest, deps in ENDPOINTS}
EDGES = [(eid, d) for eid in ALL_IDS for d in DEP_IDS if MATRIX[eid][d]]
E_EDGES = len(EDGES)                       # 真实依赖边 = 24
MATRIX_CELLS = I * D                       # 配置空间 = 接口数 × 依赖数 = 80

# 故障真实传导集合 R：调用了 pay-svc 的接口
R = [eid for eid in ALL_IDS if FAULT_DEP in EP_BY_ID[eid]["deps"]]
T = len(R)                                 # 6
P_FAULT = T / I                            # 故障下游的全服务依赖渗透率 = 0.30
DEP_TOUCHING = [eid for eid in ALL_IDS if EP_BY_ID[eid]["deps"]]
P_EXP = len(DEP_TOUCHING) / I              # 存在任意下游依赖的接口占比 = 0.85
PURE_LOCAL = [eid for eid in ALL_IDS if not EP_BY_ID[eid]["deps"]]

# 各依赖桶覆盖的接口
BUCKET_BY_DEP = {d: [eid for eid in ALL_IDS if d in EP_BY_ID[eid]["deps"]] for d in DEP_IDS}


def volume(eid: str) -> int:
    """确定性的窗口请求量（仅用于故障记录的量级，不影响集合结论）。"""
    idx = ALL_IDS.index(eid) + 1
    return 400 + (idx * 137) % 1600


# ---------------------------------------------------------------------------
# 2. 故障记录（INC-2026-1203，2026-12-03 14:02–14:20 +08:00）
#    pay-svc p99 由 ~80ms 升到 3.2s，超过 2s 超时；pay 调用约 95% 超时。
#    依赖层记录（trace/下游指标）给出真实传导集合 R；
#    接口访问日志层记录生产上 G1 服务级熔断打开后的实际报错类别。
# ---------------------------------------------------------------------------

INCIDENT = {
    "id": "INC-2026-1203",
    "window": "2026-12-03T14:02:00+08:00/2026-12-03T14:20:00+08:00",
    "fault_dep": FAULT_DEP,
    "fault_dep_label": "支付服务",
    "dep_symptom": "pay-svc p99 latency 80ms -> 3200ms；客户端超时阈值 2000ms",
    "trigger_rule": "滑动 10s 窗口：失败率>=50% 且样本>=20，或慢调用率>=50% -> OPEN 30s",
    "prod_observed": {
        "granularity": "G1 服务维度（单一全局熔断器，位于中间件链外层）",
        "breaker_key": "gosvc:global",
        "opened_at": "2026-12-03T14:05:12+08:00",
        "state_log": "CIRCUIT_OPEN key=gosvc:global reason=global_5xx_ratio=0.61",
        "after_open": "全部 20 个接口对新请求 fail-fast，返回 503 circuit_open",
    },
    "ground_truth_set": R,
    "ground_truth_count": T,
    "record_ratio": round(T / I, 4),
}


def build_fault_records() -> list[dict]:
    rows = []
    for eid in ALL_IDS:
        ep = EP_BY_ID[eid]
        req = volume(eid)
        is_pay = FAULT_DEP in ep["deps"]
        if is_pay:
            pay_calls = req
            pay_timeout = round(pay_calls * 0.95)
            upstream_5xx = pay_timeout
            error_class = "upstream_timeout:pay-svc"
            in_truth = True
        else:
            pay_calls = 0
            pay_timeout = 0
            upstream_5xx = round(req * 0.002)  # 背景错误率 0.2%
            error_class = "none/background"
            in_truth = False
        # 生产实际运行的是 G1：14:05 全局熔断打开后，非 pay 接口也收到
        # 熔断器快速失败（与上游故障无关）。
        prod_circuit_open = (not is_pay)  # G1 下被牵连的 14 个
        rows.append({
            "endpoint": eid,
            "method": ep["method"],
            "path": ep["path"],
            "name": ep["name"],
            "deps": "|".join(ep["deps"]) if ep["deps"] else "(none)",
            "window_requests": req,
            "pay_calls": pay_calls,
            "pay_timeouts": pay_timeout,
            "upstream_5xx": upstream_5xx,
            "dep_fault_record": "YES" if in_truth else "no",
            "error_class_in_dep_trace": error_class,
            "prod_g1_circuit_open_503": "YES" if prod_circuit_open else ("YES(real-fault)" if is_pay else "no"),
        })
    return rows


# ---------------------------------------------------------------------------
# 3. 四组粒度方案模拟
#    每个方案给出：聚合维度、熔断键空间、本次事件中打开的键、
#    每个打开桶覆盖的接口（N_unit）、事件触发桶并集（K = 熔断实际切断面）。
# ---------------------------------------------------------------------------

def scheme_definitions() -> list[dict]:
    schemes = []

    # G1 服务维度：全服务一个熔断器，挂在中间件链外层，聚合所有出站/响应信号。
    schemes.append({
        "gid": "G1",
        "dimension": "服务",
        "dimension_en": "service",
        "breaker_key": "gosvc:global（1 个全局键）",
        "key_space": 1,
        "config_items": 1,                 # 一套全局熔断策略
        "matrix_cells": 0,
        "tripped_keys": ["gosvc:global"],
        "tripped_buckets": [("gosvc:global", list(ALL_IDS))],  # 单桶覆盖 20
        "note": "现状配置：任意下游异常都计入唯一全局熔断，打开后整服务 fail-fast",
    })

    # G2 依赖维度：每个下游一个熔断器，位于出站调用层；按接口-依赖归属绑定。
    pay_bucket = BUCKET_BY_DEP[FAULT_DEP]
    schemes.append({
        "gid": "G2",
        "dimension": "依赖",
        "dimension_en": "dependency",
        "breaker_key": "dep:<dependency>（4 个键）",
        "key_space": D,
        "config_items": D,                # 4 套依赖级熔断策略
        "matrix_cells": MATRIX_CELLS,     # 需维护 I×D 归属矩阵（80 单元格）
        "tripped_keys": [f"dep:{FAULT_DEP}"],
        "tripped_buckets": [(f"dep:{FAULT_DEP}", pay_bucket)],  # 覆盖 6
        "note": "pay-svc 熔断只切断调用 pay 的 6 个接口；其余 14 个正常",
    })

    # G3 接口维度：每个端点一个熔断器（包裹该端点整个 handler 的出站扇出）。
    schemes.append({
        "gid": "G3",
        "dimension": "接口",
        "dimension_en": "interface",
        "breaker_key": "ep:<endpoint>（20 个键）",
        "key_space": I,
        "config_items": I,                # 20 套端点级策略，路由即键，无需 I×D 依赖矩阵
        "matrix_cells": 0,
        "tripped_keys": [f"ep:{eid}" for eid in R],
        "tripped_buckets": [(f"ep:{eid}", [eid]) for eid in R],  # 每桶 1
        "note": "6 个 pay 调用端点各自熔断；接口口径切断 6 个，但多依赖端点内的健康下游调用会被同一端点熔断连带",
    })

    # G4 接口×依赖 复合维度：每条 (接口,依赖) 边一个熔断键/一套阈值。
    pay_edges = [(eid, FAULT_DEP) for eid in R]
    schemes.append({
        "gid": "G4",
        "dimension": "接口×依赖",
        "dimension_en": "interface-dependency",
        "breaker_key": "edge:<endpoint>:<dependency>（24 条真实边；配置空间 80 格）",
        "key_space": E_EDGES,             # 实际有边的键
        "config_items": E_EDGES,          # 24 条边级策略（全矩阵配置空间为 80）
        "matrix_cells": MATRIX_CELLS,     # D*I = 80
        "tripped_keys": [f"edge:{eid}:{FAULT_DEP}" for eid in R],
        "tripped_buckets": [(f"edge:{eid}:{FAULT_DEP}", [eid]) for eid in R],
        "note": "只打开 6 条 pay 边熔断；可按边独立调阈值/降级；配置面最大",
    })
    return schemes


def reconcile(schemes: list[dict]) -> list[dict]:
    rows = []
    for s in schemes:
        cut_union: set[str] = set()
        unit_sizes = []
        for _key, members in s["tripped_buckets"]:
            unit_sizes.append(len(members))
            cut_union.update(members)
        K = len(cut_union)                       # 熔断实际切断接口数（动作口径）
        N_unit = max(unit_sizes)                 # 单个触发桶覆盖接口数（粒度粗度）
        # 题目公式：B = N * p。p 取触发桶内对故障下游的依赖占比。
        # 对"事件并集"口径：p_event = |cut ∩ R| / K；B_event = K*p_event = |cut∩R|。
        tp = len(cut_union & set(R))
        fp = sorted(cut_union - set(R))          # 被牵连（熔断切断但故障记录无传导）
        fn = sorted(set(R) - cut_union)          # 漏切（记录有但熔断未覆盖）
        tn = sorted(set(ALL_IDS) - cut_union - set(R))
        p_unit = (len(set(s["tripped_buckets"][0][1]) & set(R)) / N_unit) if N_unit else 0.0
        B_unit = N_unit * p_unit                # 单桶公式值
        p_event = tp / K if K else 0.0
        B_event = K * p_event                   # 事件并集公式值 = tp = T（守恒）
        cut_ratio = K / I
        rec_ratio = T / I
        delta_pp = (K - T) / I * 100.0          # 占比偏差（百分点）
        rel_over = (K - T) / T                  # 相对高估
        rows.append({
            "gid": s["gid"],
            "dimension": s["dimension"],
            "breaker_key": s["breaker_key"],
            "key_space": s["key_space"],
            "config_items": s["config_items"],
            "matrix_cells": s["matrix_cells"],
            "tripped_key_count": len(s["tripped_keys"]),
            "N_unit_per_bucket": N_unit,
            "p_unit_dep_ratio": round(p_unit, 4),
            "B_unit_NxP": round(B_unit, 4),
            "K_cut_interfaces": K,
            "p_event_dep_ratio": round(p_event, 4),
            "B_event_NxP": round(B_event, 4),
            "record_true_T": T,
            "TP_matched": tp,
            "FP_collateral": len(fp),
            "FN_missed": len(fn),
            "TN_untouched": len(tn),
            "collateral_ids": "|".join(fp),
            "missed_ids": "|".join(fn),
            "cut_ratio": round(cut_ratio, 4),
            "record_ratio": round(rec_ratio, 4),
            "delta_pp": round(delta_pp, 2),
            "relative_overcount": round(rel_over, 4),
            "amplification_K_over_B": round(K / T, 2) if T else None,
            "breaker_precision": round(tp / K, 4) if K else None,
            "note": s["note"],
        })
    return rows


# ---------------------------------------------------------------------------
# 4. 配置成本律 C = D * I
# ---------------------------------------------------------------------------

def cost_analysis() -> dict:
    return {
        "I": I,
        "D": D,
        "matrix_space_DxI": I * D,
        "live_edges": E_EDGES,
        "service_config_items": 1,
        "dependency_breaker_count": D,
        "interface_breaker_count": I,
        "pair_key_space_full_matrix": I * D,
        "pair_live_edge_keys": E_EDGES,
        "marginal_per_new_dependency_cells": I,   # 每加 1 个依赖 +I 个配置格
        "marginal_per_new_interface_cells": D,   # 每加 1 个接口 +D 个配置格
        "growth_vs_service": (I * D) / 1,
    }


# ---------------------------------------------------------------------------
# 5. 落盘 + 打印
# ---------------------------------------------------------------------------

def write_csv(path: Path, rows: list[dict]) -> None:
    with path.open("w", newline="", encoding="utf-8") as f:
        w = csv.DictWriter(f, fieldnames=list(rows[0].keys()))
        w.writeheader()
        w.writerows(rows)


def md_table(rows: list[dict], cols: list[tuple[str, str]]) -> str:
    head = "| " + " | ".join(title for _k, title in cols) + " |"
    sep = "| " + " | ".join("---" for _k, _t in cols) + " |"
    lines = [head, sep]
    for r in rows:
        vals = []
        for k, _t in cols:
            v = r.get(k, "")
            if isinstance(v, float):
                v = f"{v:g}"
            vals.append(str(v))
        lines.append("| " + " | ".join(vals) + " |")
    return "\n".join(lines)


def main() -> None:
    fault_rows = build_fault_records()
    schemes = scheme_definitions()
    recon = reconcile(schemes)
    cost = cost_analysis()

    write_csv(OUT / "dependency_graph.csv", [
        {"endpoint": eid, "method": ep["method"], "path": ep["path"],
         "name": ep["name"],
         **{d: ("1" if MATRIX[eid][d] else "0") for d in DEP_IDS},
         "dependency_count": len(ep["deps"])}
        for eid, ep in EP_BY_ID.items()
    ])
    write_csv(OUT / "fault_records.csv", fault_rows)
    write_csv(OUT / "reconciliation.csv", recon)
    write_csv(OUT / "scheme_costs.csv", [
        {"scheme": "G1 服务", "breaker_keys": 1, "config_items": 1,
         "matrix_cells": 0, "cost_formula": "C=1"},
        {"scheme": "G2 依赖", "breaker_keys": D, "config_items": D,
         "matrix_cells": I * D, "cost_formula": "策略 C=D=4；接口×依赖绑定矩阵 I*D=80"},
        {"scheme": "G3 接口", "breaker_keys": I, "config_items": I,
         "matrix_cells": 0, "cost_formula": "C=I=20（路由即键，无需依赖矩阵）"},
        {"scheme": "G4 接口×依赖", "breaker_keys": E_EDGES,
         "config_items": E_EDGES, "matrix_cells": I * D,
         "cost_formula": "C=I*D=80 空间 / 24 条实边策略"},
    ])

    results = {
        "incident": INCIDENT,
        "constants": {"I": I, "D": D, "edges": E_EDGES,
                      "fault_dep": FAULT_DEP, "truth_set_R": R,
                      "truth_T": T, "p_fault_global": P_FAULT,
                      "dep_touching": DEP_TOUCHING, "p_exp": P_EXP,
                      "pure_local": PURE_LOCAL},
        "schemes": schemes,
        "reconciliation": recon,
        "cost": cost,
        "fault_records": fault_rows,
    }
    (OUT / "model_results.json").write_text(
        json.dumps(results, ensure_ascii=False, indent=2), encoding="utf-8")

    # ---- stdout: Markdown 表 ----
    print("=" * 78)
    print("常量: I=%d  D=%d  真实边=%d  矩阵格 I*D=%d" % (I, D, E_EDGES, MATRIX_CELLS))
    print("故障下游=%s  真实传导 R(%d)=%s" % (FAULT_DEP, T, ",".join(R)))
    print("p_fault=%.2f  p_exp=%.2f  纯本地=%s" %
          (P_FAULT, P_EXP, ",".join(PURE_LOCAL)))
    print("G1 牵连接口(%d)=%s" % (T and I - T, ",".join(recon[0]["collateral_ids"].split("|"))))
    print("=" * 78)
    print("\n[表1] 四组粒度核对（核心）")
    print(md_table(recon, [
        ("gid", "组"),
        ("dimension", "聚合维度"),
        ("N_unit_per_bucket", "单桶接口数 N"),
        ("p_unit_dep_ratio", "桶内依赖占比 p"),
        ("B_unit_NxP", "B=N×p(单桶)"),
        ("K_cut_interfaces", "熔断切断 K"),
        ("B_event_NxP", "B=N×p(事件并集)"),
        ("record_true_T", "记录真值 T"),
        ("FP_collateral", "牵连接口"),
        ("delta_pp", "占比偏差(pp)"),
        ("relative_overcount", "相对高估"),
        ("amplification_K_over_B", "放大 K/T"),
        ("breaker_precision", "熔断精确率"),
    ]))
    print("\n[表2] 牵连明细（G1 服务粒度的 14 个被牵连接口）")
    coll = recon[0]["collateral_ids"].split("|")
    coll_rows = []
    for eid in coll:
        ep = EP_BY_ID[eid]
        kind = "纯本地（无任何下游依赖）" if not ep["deps"] else \
               "依赖其他健康下游（" + "/".join(ep["deps"]) + "）"
        coll_rows.append({"endpoint": eid, "path": ep["method"] + " " + ep["path"],
                          "kind": kind, "cause": "G1 全局熔断 OPEN 后 503"})
    print(md_table(coll_rows, [
        ("endpoint", "接口"), ("path", "路由"), ("kind", "该接口真实依赖"), ("cause", "被切断原因")]))
    print("\n[表3] 配置成本律")
    print(md_table([
        {"g": "G1 服务", "keys": 1, "items": 1, "cells": 0, "law": "C=1"},
        {"g": "G2 依赖", "keys": D, "items": D, "cells": MATRIX_CELLS, "law": "策略 C=D=4；绑定矩阵 I×D=80"},
        {"g": "G3 接口", "keys": I, "items": I, "cells": 0, "law": "C=I=20（路由即键）"},
        {"g": "G4 接口×依赖", "keys": E_EDGES, "items": E_EDGES, "cells": MATRIX_CELLS, "law": "C=I×D=80(空间)/24(实边)"},
    ], [("g", "粒度"), ("keys", "熔断键数"), ("items", "策略配置项"),
        ("cells", "I×D 矩阵格"), ("law", "成本律")]))
    print("\n成本: D×I = %d×%d = %d；每加 1 个依赖 +%d 格；每加 1 个接口 +%d 格；"
          "相对服务粒度增长 %.0f 倍" %
          (D, I, cost["matrix_space_DxI"], cost["marginal_per_new_dependency_cells"],
           cost["marginal_per_new_interface_cells"], cost["growth_vs_service"]))
    print("\n输出目录:", OUT)


if __name__ == "__main__":
    main()
