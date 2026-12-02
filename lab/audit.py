#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
连接日志抽查：对每个 Run 的每次切换抽取首尾证据行，输出
tables/log_audit.csv 与 tables/log_audit.md。

抽查口径（每条故障段 4 行证据）：
  a) failover 行：切换时刻与权威 DNS 新主库；
  b) 首个 dial_fail：故障期第一次拨号，目标必须是旧地址；
  c) 末个 dial_fail：故障期最后一次拨号，目标仍是旧地址；
  d) 恢复 dial_ok + 紧邻的 dns_query：恢复时刻、触发事件与新地址。
另对 hardcoded 补 config_change 行，证明恢复仅来自人工配置。
"""
import csv
import json
import os

ROOT = os.path.dirname(os.path.abspath(__file__))
LOG_DIR = os.path.join(ROOT, "logs")
TAB_DIR = os.path.join(ROOT, "tables")

RUNS = [
    ("hardcoded", [43, 211]),
    ("domain_ttl5", [43, 127]),
    ("domain_ttl30", [211, 397]),
    ("domain_ttl300", [503, 811]),
    ("domain_ttl600", [1011, 1368]),
    ("domain_ttl600_hardened", [1011, 1368]),
    ("domain_e4_micro", [100]),
]


def load(run):
    with open(os.path.join(LOG_DIR, run + ".jsonl")) as f:
        return [json.loads(x) for x in f]


def main():
    md = ["# 连接日志抽查台账\n",
          "每条故障段 4 类证据：failover / 首个 dial_fail / 末个 dial_fail / "
          "恢复 dial_ok（含解析触发事件）。来源：`logs/<run>.jsonl`。\n"]
    csv_rows = []
    for run, fos in RUNS:
        logs = load(run)
        for idx, f in enumerate(fos, 1):
            f_next = fos[idx] if idx < len(fos) else 10 ** 9
            window = [r for r in logs if f <= r["t"] < f_next]
            fo = next(r for r in window if r["event"] == "failover")
            fails = [r for r in window if r["event"] == "dial_fail"]
            first_fail = fails[0]
            last_fail = fails[-1]
            ok = next(r for r in window if r["event"] == "dial_ok")
            q = next((r for r in window
                      if r["event"] == "dns_query" and r["t"] <= ok["t"]), None)
            cfg = next((r for r in window if r["event"] == "config_change"), None)
            stale_ok = (first_fail["target"] == last_fail["target"]
                        and first_fail["target"] != fo["primary"])
            recover_ok = ok["target"] == fo["primary"]
            trigger = q["trigger"] if q else "config_change"
            csv_rows += [
                [run, idx, "failover", f, fo["primary"], "-", "-",
                 "权威DNS翻转" if q or run != "hardcoded" else "客户端零DNS查询"],
                [run, idx, "first_dial_fail", first_fail["t"],
                 first_fail["target"], fo["primary"], f'{first_fail["timeout_s"]}s',
                 "旧地址" if stale_ok else "异常"],
                [run, idx, "last_dial_fail", last_fail["t"],
                 last_fail["target"], fo["primary"], f'{last_fail["timeout_s"]}s',
                 "旧地址" if stale_ok else "异常"],
                [run, idx, "recover", ok["t"], ok["target"], fo["primary"],
                 "-", f"触发={trigger}，地址正确" if recover_ok else "异常"],
            ]
            if cfg:
                csv_rows.append([run, idx, "config_change", cfg["t"],
                                 cfg["new_ip"], fo["primary"], "-",
                                 "人工改配置+重启"])
            md.append(f"\n## {run} 切换#{idx}（f={f}s，新主库 {fo['primary']}）\n")
            md.append("| 证据 | t(s) | 拨号/目标 | 当前主库 | 结论 |\n|---|---|---|---|---|\n")
            md.append(f"| failover | {f} | - | {fo['primary']} | 权威记录翻转 |\n")
            md.append(f"| 首次失败 | {first_fail['t']} | {first_fail['target']} "
                      f"| {fo['primary']} | 旧地址，超时{first_fail['timeout_s']}s |\n")
            md.append(f"| 末次失败 | {last_fail['t']} | {last_fail['target']} "
                      f"| {fo['primary']} | 仍为旧地址，共{len(fails)}次 |\n")
            md.append(f"| 恢复 | {ok['t']} | {ok['target']} | {fo['primary']} "
                      f"| 触发事件={trigger}，W={ok['t']-f}s |\n")
            if cfg:
                md.append(f"| 配置生效 | {cfg['t']} | {cfg['new_ip']} "
                          f"| {fo['primary']} | L={cfg['t']-f}s |\n")
            assert stale_ok and recover_ok, f"{run}#{idx} 抽查不一致"

    with open(os.path.join(TAB_DIR, "log_audit.csv"), "w", newline="") as f:
        w = csv.writer(f)
        w.writerow(["run", "failover", "evidence", "t_s", "target",
                    "primary", "timeout", "conclusion"])
        w.writerows(csv_rows)
    with open(os.path.join(TAB_DIR, "log_audit.md"), "w") as f:
        f.write("".join(md))
    print(f"抽查 {len(RUNS)} 个 Run 共 {sum(len(f) for _, f in RUNS)} 次切换，"
          f"证据行 {len(csv_rows)}，全部一致 -> tables/log_audit.{{csv,md}}")


if __name__ == "__main__":
    main()
