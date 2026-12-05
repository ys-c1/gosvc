#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
审计留痕可靠性仿真（确定性、纯标准库）。

四组对照（实体数 N=6，必留痕集合 S）：
  G1 异步只告警，写入失败率 p=1%
  G2 异步只告警，写入失败率 p=10%
  G3 同步写入，  写入失败率 p=1%
  G4 同步写入，  写入失败率 p=10%

口径定义：
  - 业务变更：S 中每个实体每批次发生 1 次变更，共 N 次。
  - 异步模式：审计写在响应外触发，失败只告警、不重试、不阻断；业务恒提交成功。
  - 同步模式：审计写纳入事务单元，任一写失败则整批回滚、请求返回失败，不存在“已提交但无留痕”。
  - 缺失条数只统计【已提交变更】中审计表没有对应记录的条数。
运行：python3 -I analysis/audit_trace_sim.py
"""
import csv
import json
import math
import random
from datetime import datetime, timezone
from pathlib import Path

SEED = 20261206
BATCHES = 200_000          # 蒙特卡洛批次数
N = 6                      # 监管要求留痕的实体数 |S|
PS = (0.01, 0.10)          # 示例失败率：百分之一、一成

# 固定派生值，避免依赖进程随机化的内置 hash()，保证任意机器/进程结果一致
SEED_OFFSET = {
    ("G1", "async", 0.01): 11, ("G2", "async", 0.10): 22,
    ("G3", "sync", 0.01): 33,  ("G4", "sync", 0.10): 44,
}

ENTITIES = [
    ("E1", "客户账户开立/注销"),
    ("E2", "客户身份资料变更"),
    ("E3", "资金划转（支付指令）"),
    ("E4", "权限/角色变更"),
    ("E5", "费率/合同条款变更"),
    ("E6", "敏感数据查询/导出"),
]

OUT = Path(__file__).resolve().parent.parent / "artifacts" / "audit"


def binom_pmf(n, k, p):
    return math.comb(n, k) * (p ** k) * ((1 - p) ** (n - k))


def simulate(mode, p, batches, rng):
    """返回逐批缺失数、业务成功批次数、已提交变更数、审计尝试次数。"""
    miss_counts = []
    biz_ok_batches = 0
    committed_changes = 0
    audit_attempts = 0
    for _ in range(batches):
        outcomes = [rng.random() >= p for _ in range(N)]  # True=写成功
        if mode == "async":
            # 审计写全部触发（失败只告警），共 N 次尝试
            audit_attempts += N
        else:
            # 同步：顺序执行到首个失败即回滚；全成功则尝试 N 次
            first_fail = next((i for i, ok in enumerate(outcomes) if not ok), N)
            audit_attempts += first_fail + (0 if first_fail == N else 1)
        if mode == "async":
            # 业务与审计解耦：无论审计成败，业务全部提交成功
            miss_counts.append(outcomes.count(False))
            biz_ok_batches += 1
            committed_changes += N
        else:
            # 同步：任一审计写失败 => 整批回滚，业务不提交，已提交缺失恒为 0
            if all(outcomes):
                miss_counts.append(0)
                biz_ok_batches += 1
                committed_changes += N
            else:
                miss_counts.append(0)
    return miss_counts, biz_ok_batches, committed_changes, audit_attempts


def first_failure_batch(p, seed):
    """在确定性随机流中找到首个出现审计写失败的批次，保证示例可复现。"""
    rng = random.Random(seed)
    idx = 0
    while True:
        outcomes = [rng.random() >= p for _ in range(N)]
        if not all(outcomes):
            return idx, outcomes
        idx += 1


def write_audit_table(path, mode, p, batch_idx, outcomes):
    """写一份可逐行核对的示例审计表。"""
    with open(path, "w", newline="", encoding="utf-8") as f:
        w = csv.writer(f)
        w.writerow(["批次号", "实体ID", "实体名称", "是否必留痕",
                    "审计写入结果", "业务是否提交", "是否留痕", "失败处理方式"])
        for (eid, name), ok in zip(ENTITIES, outcomes):
            if mode == "async":
                committed = "是"  # 异步：业务恒提交
                traced = "是" if ok else "否"
                handling = "成功写入" if ok else "仅告警，未重试，主流程已返回成功"
            else:
                # 同步：出现失败即整批回滚，所有变更均不提交
                committed = "否"
                traced = "不适用（变更未提交）"
                handling = "成功写入（随事务回滚）" if ok else "写入失败，事务回滚，请求返回失败"
            w.writerow([f"B{batch_idx:06d}", eid, name, "是",
                        "成功" if ok else "失败", committed, traced, handling])


def main():
    OUT.mkdir(parents=True, exist_ok=True)
    groups = [
        ("G1", "async", 0.01),
        ("G2", "async", 0.10),
        ("G3", "sync", 0.01),
        ("G4", "sync", 0.10),
    ]
    reconcile_rows = []
    example_rows = []
    checks = []

    for gid, mode, p in groups:
        rng = random.Random(SEED + SEED_OFFSET[(gid, mode, p)])
        miss_counts, biz_ok, committed, attempts = simulate(mode, p, BATCHES, rng)
        observed_missing = sum(miss_counts)

        # 示例批次（首个含写入失败的批次）+ 示例审计表
        bidx, outcomes = first_failure_batch(p, SEED + int(p * 1000) + (0 if mode == "async" else 77))
        table_path = OUT / f"audit_table_{gid}_{mode}_p{int(p*100):02d}.csv"
        write_audit_table(table_path, mode, p, bidx, outcomes)
        example_failed = [ENTITIES[i][0] for i, ok in enumerate(outcomes) if not ok]
        example_missing = len(example_failed) if mode == "async" else 0
        example_ratio = (example_missing / N) if mode == "async" else 0.0

        if mode == "async":
            expected_missing = BATCHES * N * p
            expected_trace_rate = 1 - p
            biz_rate = 1.0
            # 自检：留痕率只由写入成功率决定，与业务成功率无关
            full_batch_emp = miss_counts.count(0) / BATCHES
            full_batch_th = (1 - p) ** N
            checks.append((f"{gid} 业务成功率=100% 且留痕率={1-p:.2f}",
                           abs(biz_rate - 1.0) < 1e-12
                           and abs((1 - observed_missing / (BATCHES * N)) - (1 - p)) < 0.005))
            checks.append((f"{gid} 整批零缺失概率 {full_batch_emp:.4f}≈(1-p)^N={full_batch_th:.4f}",
                           abs(full_batch_emp - full_batch_th) < 0.01))
        else:
            expected_missing = 0
            expected_trace_rate = 1.0  # 所有已提交变更均有留痕
            biz_rate = biz_ok / BATCHES
            biz_rate_th = (1 - p) ** N
            checks.append((f"{gid} 已提交缺失恒为 0（共 {BATCHES} 批）",
                           observed_missing == 0))
            checks.append((f"{gid} 业务成功率 {biz_rate:.4f}≈(1-p)^N={biz_rate_th:.4f}（故障传递）",
                           abs(biz_rate - biz_rate_th) < 0.01))

        dev_count = observed_missing - expected_missing
        required_total = BATCHES * N if mode == "async" else committed
        observed_ratio = (observed_missing / required_total) if required_total else 0.0
        reconcile_rows.append({
            "组别": gid, "写入模式": "异步只告警" if mode == "async" else "同步事务内",
            "写入失败率p": f"{p:.2f}", "必留痕集合|S|": N, "批次数": BATCHES,
            "应留痕变更总数(已提交)": required_total,
            "审计尝试次数": attempts,
            "期望缺失条数": round(expected_missing, 2),
            "实测缺失条数": observed_missing,
            "偏差条数(实测-期望)": round(dev_count, 2),
            "实测缺失占比": f"{observed_ratio:.4%}",
            "占比偏差(实测-p)": f"{(observed_ratio - p):+.4%}" if mode == "async" else "0.0000%",
            "实测留痕率": f"{(1 - observed_ratio) if required_total else 1.0:.4%}",
            "理论留痕率": f"{expected_trace_rate:.4%}",
            "业务成功率": f"{biz_rate:.4%}",
        })
        example_rows.append({
            "组别": gid, "写入模式": mode, "失败率p": f"{p:.2f}",
            "示例批次": f"B{bidx:06d}", "失败实体": ",".join(example_failed) or "无",
            "已提交变更数": N if mode == "async" else 0,
            "缺失条数": example_missing,
            "样本缺失占比": f"{example_ratio:.4%}",
            "占比偏差(pp)": f"{(example_ratio - p) * 100:+.2f}" if mode == "async" else "0.00",
        })

    # 核对总表
    with open(OUT / "reconcile.csv", "w", newline="", encoding="utf-8") as f:
        w = csv.DictWriter(f, fieldnames=list(reconcile_rows[0].keys()))
        w.writeheader()
        w.writerows(reconcile_rows)

    # 示例批次缺失明细（与审计表逐行核对用）
    with open(OUT / "example_batch_missing.csv", "w", newline="", encoding="utf-8") as f:
        w = csv.DictWriter(f, fieldnames=list(example_rows[0].keys()))
        w.writeheader()
        w.writerows(example_rows)

    # 缺失数分布：异步精确二项分布 vs 蒙特卡洛；同步已提交缺失恒为 0
    with open(OUT / "missing_distribution.csv", "w", newline="", encoding="utf-8") as f:
        w = csv.writer(f)
        w.writerow(["组别", "单批缺失数k", "精确二项概率P(X=k)",
                    "精确期望批次数", "蒙特卡洛实测批次数", "相对误差"])
        for gid, mode, p in groups:
            rng = random.Random(SEED + SEED_OFFSET[(gid, mode, p)])
            miss_counts, _, _, _ = simulate(mode, p, BATCHES, rng)
            hist = {k: 0 for k in range(N + 1)}
            for m in miss_counts:
                hist[m] += 1
            for k in range(N + 1):
                if mode == "async":
                    pk = binom_pmf(N, k, p)
                    exp = pk * BATCHES
                    err = f"{(hist[k] - exp) / exp:+.3%}" if exp > 0 else "n/a"
                else:
                    # 同步模式已提交缺失只可能为 0；k>=1 概率为 0
                    pk = 1.0 if k == 0 else 0.0
                    exp = BATCHES if k == 0 else 0
                    err = "0.000%" if k == 0 else "n/a"
                w.writerow([gid, k, f"{pk:.8f}", f"{exp:.2f}", hist[k], err])

    manifest = {
        "generated_at": datetime.now(timezone.utc).isoformat(),
        "seed": SEED, "batches": BATCHES, "entity_count_N": N,
        "failure_rates": list(PS),
        "groups": groups,
        "self_checks": [{"check": c, "pass": ok} for c, ok in checks],
        "analytic_edge_cases": {
            "async_p=1.0": {"留痕率": 0.0, "业务成功率": 1.0, "结论": "审计完全故障，主流程照常成功，留痕全丢"},
            "sync_p=1.0": {"留痕率(已提交口径)": 1.0, "业务成功率": 0.0, "结论": "审计完全故障，无变更可提交，故障完全传递"},
        },
    }
    with open(OUT / "manifest.json", "w", encoding="utf-8") as f:
        json.dump(manifest, f, ensure_ascii=False, indent=2)

    # 控制台摘要
    print(f"{'组':>2} {'模式':>4} {'p':>5} {'期望缺失':>10} {'实测缺失':>10} {'偏差条数':>10} "
          f"{'实测留痕率':>10} {'业务成功率':>10}")
    for r in reconcile_rows:
        print(f"{r['组别']:>2} {r['写入模式']:>4} {r['写入失败率p']:>5} "
              f"{r['期望缺失条数']:>10} {r['实测缺失条数']:>10} {r['偏差条数(实测-期望)']:>10} "
              f"{r['实测留痕率']:>10} {r['业务成功率']:>10}")
    print("\n自检：")
    all_pass = True
    for c, ok in checks:
        all_pass &= ok
        print(f"  [{'PASS' if ok else 'FAIL'}] {c}")
    print(f"\n产物目录: {OUT}")
    raise SystemExit(0 if all_pass else 1)


if __name__ == "__main__":
    main()
