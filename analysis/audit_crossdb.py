#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
audit_crossdb.py — 跨库报表证据实验室的独立逐条审计器。

不 import 任何仓库代码，只读取 cmd/crosslab 产出的 artifacts/crossdb 下的
慢查询日志 JSONL、结果 JSONL 与 matrix.json，用独立实现重算：

  1. 112 条慢日志的形状与分组计数；
  2. 64 个矩阵格子的账本恒等式（串行=Σ、并行=max）与 branch_refs 逐条闭合；
  3. 实测墙钟与账本预测的偏差；
  4. 串行/并行/聚合校验和一致、连接峰值（串=1、并=K、聚应用侧=1）；
  5. 超时分类与超时三元组（库数 / 集合 S 归属 / 耗时偏差）；
  6. 聚合层 5 格、截止实验、并行度扫描、连接压力峰值；
  7. Go 实验室自带 checks.json 是否全部 PASS；
  8. 关键 Markdown 交付物是否存在且包含超时明细。

用法（从仓库根目录）：
    python3 -I analysis/audit_crossdb.py --dir artifacts/crossdb
退出码：全部通过 0，否则 1。
"""

import argparse
import json
import os
import sys
from collections import Counter, defaultdict


class Audit:
    def __init__(self, out_dir):
        self.dir = out_dir
        self.checks = []

    def check(self, cid, name, ok, detail=""):
        self.checks.append({"id": cid, "name": name, "ok": bool(ok), "detail": str(detail)})
        return bool(ok)

    def path(self, *parts):
        return os.path.join(self.dir, *parts)

    def load_json(self, name):
        with open(self.path(name), "r", encoding="utf-8") as f:
            return json.load(f)

    def load_jsonl(self, name):
        rows = []
        with open(self.path(name), "r", encoding="utf-8") as f:
            for line in f:
                line = line.strip()
                if line:
                    rows.append(json.loads(line))
        return rows

    def run(self):
        # ---------- 0. 文件齐备 ----------
        required = [
            "catalog.json", "slow-query.jsonl", "slow-query.log",
            "results.jsonl", "agg-results.jsonl", "timeout-events.jsonl",
            "connection-events.jsonl", "matrix.json", "checks.json",
            "set-catalog.md", "reconciliation.md", "timeout-cases.md",
            "connection-amplification.md", "parallelism-proof.md",
            "agg-layer.md", "tables.md",
        ]
        missing = [n for n in required if not os.path.exists(self.path(n))]
        self.check("A00", "全部证据文件齐备", not missing, f"missing={missing}")
        if missing:
            return self.report()

        catalog = self.load_json("catalog.json")
        records = self.load_jsonl("slow-query.jsonl")
        cells = self.load_jsonl("results.jsonl")
        agg_cells = self.load_jsonl("agg-results.jsonl")
        timeout_events = self.load_jsonl("timeout-events.jsonl")
        bundle = self.load_json("matrix.json")
        go_checks = self.load_json("checks.json")

        deadline = int(catalog["report_deadline_ms"])
        slow_thr = int(catalog["slow_threshold_ms"])

        # ---------- 1. 慢日志形状 ----------
        self.check("B01", "慢日志 112 条", len(records) == 112, f"records={len(records)}")
        gc = Counter(r["group_k"] for r in records)
        self.check("B02", "分组计数 G2/G3/G4/G5=16/24/32/40",
                   [gc.get(k, 0) for k in (2, 3, 4, 5)] == [16, 24, 32, 40],
                   dict(gc))
        qids = [r["query_id"] for r in records]
        self.check("B03", "QueryID 全局唯一", len(set(qids)) == len(qids), f"unique={len(set(qids))}")
        below = [r["query_id"] for r in records if r["elapsed_ms"] < slow_thr]
        self.check("B04", f"所有分支 elapsed≥慢阈值 {slow_thr}ms", not below, f"below={below[:5]}")
        anchor_want = {
            ("G3", "R06", 3): 1180, ("G4", "R07", 3): 1090, ("G4", "R07", 4):  1020,
            ("G5", "R08", 3): 1120, ("G5", "R08", 4): 1010, ("G5", "R08", 5): 1240,
            ("G2", "R04", 2): 860, ("G2", "R05", 2): 790,
        }
        idx = {(r["group"], r["report_id"], r["branch"]): r for r in records}
        bad_anchor = [f"{k}={idx[k]['elapsed_ms']}!={v}" for k, v in anchor_want.items()
                      if k not in idx or idx[k]["elapsed_ms"] != v]
        self.check("B05", "8 个锚点慢查询耗时精确", not bad_anchor, f"bad={bad_anchor}")

        # 记录索引：(k, rid) -> 按 branch 排序的记录
        cell_recs = defaultdict(list)
        for r in records:
            cell_recs[(r["group_k"], r["report_id"])].append(r)
        for key in cell_recs:
            cell_recs[key].sort(key=lambda r: r["branch"])

        # ---------- 2. 目录与集合 S ----------
        reports = catalog["reports"]
        ids = [r["id"] for r in reports]
        self.check("C01", "报表恰为 8 张 R01-R08", ids == [f"R{i:02d}" for i in range(1, 9)], ids)
        agg_set = catalog["agg_set"]
        cross_ids = [r["id"] for r in reports if len(r["assocs"]) >= 2]
        self.check("C02", "S={R04..R08} 且 |S|=跨库报表数=5",
                   agg_set == ["R04", "R05", "R06", "R07", "R08"]
                   and catalog["agg_set_size"] == 5
                   and catalog["cross_db_report_count"] == len(cross_ids) == 5,
                   f"agg_set={agg_set} cross={cross_ids}")
        single = [r["id"] for r in reports if len(r["assocs"]) == 1]
        self.check("C03", "R01-R03 为单库边界对照且不在 S",
                   single == ["R01", "R02", "R03"] and not (set(single) & set(agg_set)), single)
        ks = [g["k"] for g in catalog["groups"]]
        self.check("C04", "四组库数 K=2,3,4,5（锚点 2 与 5 在首尾）", ks == [2, 3, 4, 5], ks)

        # ---------- 3. 64 格逐条对账 ----------
        self.check("D01", "矩阵结果 64 行", len(cells) == 64, f"rows={len(cells)}")
        keys = [(c["group_k"], c["report_id"], c["mode"]) for c in cells]
        want_keys = [(k, r["id"], m) for k in (2, 3, 4, 5) for r in reports
                     for m in ("serial", "parallel")]
        self.check("D02", "格子键集合 = 4组×8报表×2模式 且无重复",
                   sorted(keys) == sorted(want_keys) and len(set(keys)) == 64, "")

        ledger_bad, ref_bad, delta_bad, peak_bad, to_bad = [], [], [], [], []
        max_delta = 0.0
        checksums = {}
        timeout_rows = []
        for c in cells:
            key2 = (c["group_k"], c["report_id"])
            recs = cell_recs[key2]
            sum_ms = sum(r["elapsed_ms"] for r in recs)
            max_ms = max(r["elapsed_ms"] for r in recs)
            basis = float(sum_ms if c["mode"] == "serial" else max_ms)
            # branch_refs 必须与日志 QueryID 顺序闭合
            if c.get("branch_refs") != [r["query_id"] for r in recs]:
                ref_bad.append(c["branch_refs"])
            if c["log_sum_ms"] != sum_ms or c["log_max_ms"] != max_ms or abs(c["basis_ms"] - basis) > 1e-9:
                ledger_bad.append(f"{key2}/{c['mode']}")
            # 实测 vs 预测（predicted = basis + stitch）
            pred = basis + c["stitch_ms"]
            d = abs(c["measured_ms"] - pred)
            max_delta = max(max_delta, d)
            if d > 100:
                delta_bad.append(f"{key2}/{c['mode']}:{d:.1f}")
            # 连接峰值
            want_peak = 1 if c["mode"] == "serial" else c["branch_count"]
            if c["peak_conns_total"] != want_peak:
                peak_bad.append(f"{key2}/{c['mode']}:{c['peak_conns_total']}!={want_peak}")
            # 校验和跨模式一致
            ck = key2
            if ck in checksums and checksums[ck] != c["stitch_checksum"]:
                checksums[ck] = "MISMATCH"
            else:
                checksums.setdefault(ck, c["stitch_checksum"])
            # 超时分类（矩阵不强制取消，按账本 basis 对 D 判定）
            expect_to = basis > deadline
            if c["timed_out"] != expect_to:
                to_bad.append(f"{key2}/{c['mode']} timed_out={c['timed_out']} expect={expect_to}")
            if expect_to:
                timeout_rows.append(c)
                if c["overrun_ms"] <= 0 or c["deadline_ms"] != deadline or not c["in_agg_set"] in (True, False):
                    to_bad.append(f"{key2}/{c['mode']} 缺超时字段")
                if abs(c["overrun_ms"] - (basis - deadline)) > 1e-6:
                    to_bad.append(f"{key2}/{c['mode']} overrun 口径错")

        self.check("D03", "64 格 branch_refs 与 112 条日志逐条闭合", not ref_bad, f"bad={len(ref_bad)}")
        self.check("D04", "64 格 Σ/max 账本独立重算一致", not ledger_bad, f"mismatch={ledger_bad[:8]}")
        self.check("D05", "实测墙钟 vs 账本预测偏差≤100ms", not delta_bad,
                   f"bad={len(delta_bad)} max_abs_delta={max_delta:.2f}ms {delta_bad[:3]}")
        self.check("D06", "连接峰值 串行=1 / 并行=K", not peak_bad, f"bad={peak_bad[:8]}")
        cs_bad = [k for k, v in checksums.items() if v == "MISMATCH" or not v]
        self.check("D07", "同格串行/并行校验和一致", not cs_bad, f"mismatch={cs_bad}")
        self.check("D08", "超时分类=账本basis>D 且偏差字段正确", not to_bad, f"bad={to_bad[:8]}")

        # 超时结构：全部串行；按组统计；K=2 零超时；锚点超时
        to_by_group = Counter(c["group_k"] for c in timeout_rows)
        to_modes = Counter(c["mode"] for c in timeout_rows)
        self.check("D09", "超时格全部为串行模式、并行零超时",
                   to_modes.get("serial", 0) == len(timeout_rows) and to_modes.get("parallel", 0) == 0,
                   f"timeouts={len(timeout_rows)} by_group={dict(to_by_group)}")
        anchor_to = {(c["group_k"], c["report_id"]) for c in timeout_rows}
        self.check("D10", "锚点超时: G3/R06、G4/R07、G5/R08 在列；G2/R04、G2/R05 不在",
                   {(3, "R06"), (4, "R07"), (5, "R08")} <= anchor_to
                   and (2, "R04") not in anchor_to and (2, "R05") not in anchor_to,
                   f"timeout_cells={sorted(anchor_to)}")
        # 每条超时必须能写出 库数/集合/偏差 三要素（数据层）
        triple_ok = all(c["group_k"] in (2, 3, 4, 5) and c["report_id"] in agg_set + ["R01", "R02", "R03"]
                        and c["overrun_ms"] > 0 for c in timeout_rows)
        self.check("D11", "每条超时含 库数+集合归属+超时偏差 三要素", triple_ok,
                   f"rows={len(timeout_rows)}")

        # ---------- 4. 聚合层 5 格 ----------
        self.check("E01", "聚合层结果恰为 S 的 5 张报表",
                   sorted(c["report_id"] for c in agg_cells) == sorted(agg_set),
                   [c["report_id"] for c in agg_cells])
        agg_bad = []
        for c in agg_cells:
            key2 = (c["group_k"], c["report_id"])
            if c.get("app_agg_peak_conns") != 1:
                agg_bad.append(f"{c['report_id']} app_peak={c.get('app_agg_peak_conns')}")
            if c["peak_conns_total"] != c["branch_count"]:
                agg_bad.append(f"{c['report_id']} db_peak={c['peak_conns_total']}!={c['branch_count']}")
            pred = c["basis_ms"] + c["stitch_ms"] + 8
            if abs(c["measured_ms"] - pred) > 100:
                agg_bad.append(f"{c['report_id']} delta={c['measured_ms'] - pred:.1f}")
            par = next((x for x in cells if (x["group_k"], x["report_id"], x["mode"]) ==
                        (c["group_k"], c["report_id"], "parallel")), None)
            if par is None or par["stitch_checksum"] != c["stitch_checksum"]:
                agg_bad.append(f"{c['report_id']} checksum 不一致")
            if not c["in_agg_set"]:
                agg_bad.append(f"{c['report_id']} 不在 S")
        self.check("E02", "聚合层:应用侧1连接/层内峰值=K/偏差/校验和/S归属", not agg_bad, f"bad={agg_bad}")

        # ---------- 5. 超时事件流 ----------
        kinds = Counter(e["kind"] for e in timeout_events)
        matrix_te = [e for e in timeout_events if e["kind"] == "matrix-classified"]
        demo_te = [e for e in timeout_events if e["kind"] == "deadline-enforced"]
        self.check("F01", "matrix-classified 事件数=矩阵超时格数", len(matrix_te) == len(timeout_rows),
                   f"events={len(matrix_te)} rows={len(timeout_rows)}")
        demo_bad = [e["cell"]["report_id"] for e in demo_te
                    if not e["cell"].get("deadline_err")
                    or not (1400 <= e["cell"]["measured_ms"] <= 1650)]
        self.check("F02", "截止实验事件均在~1500ms真实取消", len(demo_te) == len(timeout_rows) and not demo_bad,
                   f"demos={len(demo_te)} bad={demo_bad}")
        stress_te = [e for e in timeout_events if e["kind"] == "pool-stress"]
        self.check("F03", "池压超时事件已记录", len(stress_te) >= 1, f"pool_stress_events={len(stress_te)}")

        # ---------- 6. 并行度扫描 ----------
        gp = bundle.get("gomaxprocs_sweep", [])
        gp_bad = [f"{r['setting']}/{r['report_id']}:{r['rel_delta_pct']:.2f}%"
                  for r in gp if abs(r["rel_delta_pct"]) > 5]
        self.check("G01", "GOMAXPROCS 扫描 15 行且相对偏差≤5%", len(gp) == 15 and not gp_bad,
                   f"rows={len(gp)} bad={gp_bad[:5]}")
        cc = bundle.get("concurrency_sweep", [])
        cc_bad = [f"{r['setting']}/{r['report_id']}:{r['rel_delta_pct']:.2f}%"
                  for r in cc if abs(r["rel_delta_pct"]) > 8]
        self.check("G02", "请求并发扫描 24 行且相对偏差≤8%", len(cc) == 24 and not cc_bad,
                   f"rows={len(cc)} bad={cc_bad[:5]}")

        # ---------- 7. 连接压力 ----------
        stress = {s["config"]["name"]: s for s in bundle.get("stress", [])}
        s1 = stress.get("serial-c8-cap16")
        s2 = stress.get("parallel-c8-cap16")
        s3 = stress.get("parallel-c8-cap2-dl1600")
        self.check("H01", "串行 C=8 峰值连接=8", bool(s1) and s1["peak_total_conns"] == 8,
                   None if not s1 else f"peak={s1['peak_total_conns']}")
        self.check("H02", "并行 C=8,K=5 峰值连接=40（放大5倍）", bool(s2) and s2["peak_total_conns"] == 40,
                   None if not s2 else f"peak={s2['peak_total_conns']}")
        self.check("H03", "小池场景峰值被截断≤10 且排队>100ms 且有超时",
                   bool(s3) and s3["peak_total_conns"] <= 10 and s3["max_queue_wait_ms"] > 100
                   and s3["timeout_requests"] >= 1,
                   None if not s3 else f"peak={s3['peak_total_conns']} queue={s3['max_queue_wait_ms']:.1f} "
                                       f"to={s3['timeout_requests']} acq_to={s3['acquire_timeouts']}")

        # ---------- 8. Go 自带断言全绿 ----------
        go_fail = [c["name"] for c in go_checks if not c["ok"]]
        self.check("I01", "Go 实验室 checks.json 全部 PASS", not go_fail, f"failed={go_fail}")

        # ---------- 9. Markdown 交付物内容 ----------
        tc_md = open(self.path("timeout-cases.md"), encoding="utf-8").read()
        need = ["K=2", "K=5", "R06", "R08", "超时偏差", "集合"]
        miss_md = [w for w in need if w not in tc_md]
        self.check("J01", "timeout-cases.md 含库数/集合/偏差与锚点报表", not miss_md, f"missing={miss_md}")
        recon_md = open(self.path("reconciliation.md"), encoding="utf-8").read()
        self.check("J02", "reconciliation.md 含 64 格明细与四组汇总",
                   "全量 64 格明细" in recon_md and "G5" in recon_md and "R01" in recon_md, "")
        report_md = self.path("REPORT.md")
        self.check("J03", "artifacts/crossdb/REPORT.md 主报告存在", os.path.exists(report_md), "")

        return self.report(timeout_rows=timeout_rows, to_by_group=dict(to_by_group),
                           max_delta=max_delta)

    def report(self, timeout_rows=None, to_by_group=None, max_delta=None):
        total = len(self.checks)
        passed = sum(1 for c in self.checks if c["ok"])
        failed = total - passed
        result = {
            "auditor": "analysis/audit_crossdb.py",
            "dir": self.dir,
            "total": total, "passed": passed, "failed": failed,
            "all_pass": failed == 0,
            "max_reconcile_delta_ms": round(max_delta or 0, 2),
            "timeout_count": len(timeout_rows or []),
            "timeout_by_group": to_by_group or {},
            "checks": self.checks,
        }
        with open(self.path("audit.json"), "w", encoding="utf-8") as f:
            json.dump(result, f, ensure_ascii=False, indent=2)
        lines = ["# 独立审计结果（audit_crossdb.py）", "",
                 f"- 检查项：{total}；通过：{passed}；失败：{failed}",
                 f"- 结论：{'**全部通过**' if failed == 0 else '**存在失败**'}",
                 f"- 64 格最大核对偏差：{result['max_reconcile_delta_ms']} ms",
                 f"- 矩阵超时格：{result['timeout_count']}，分组分布：{result['timeout_by_group']}",
                 "", "| ID | 检查 | 结果 | 明细 |", "|---|---|---|---|"]
        for c in self.checks:
            detail = c["detail"].replace("|", "\\|")[:160]
            lines.append(f"| {c['id']} | {c['name']} | {'PASS' if c['ok'] else 'FAIL'} | {detail} |")
        with open(self.path("audit.md"), "w", encoding="utf-8") as f:
            f.write("\n".join(lines) + "\n")
        print(f"AUDIT: {passed}/{total} checks passed "
              f"(max_delta={result['max_reconcile_delta_ms']}ms, "
              f"timeouts={result['timeout_count']} {result['timeout_by_group']})")
        for c in self.checks:
            if not c["ok"]:
                print(f"  FAIL {c['id']} {c['name']} :: {c['detail']}")
        return 0 if failed == 0 else 1


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--dir", default="artifacts/crossdb")
    args = ap.parse_args()
    sys.exit(Audit(args.dir).run())


if __name__ == "__main__":
    main()
