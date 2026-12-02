#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
数据库主备切换连接行为离散事件仿真（确定性，时间单位=1 秒）。

要证明的三件事：
  P1 连接串写死 IP 时，主备切换必然中断，且中断时长 == 配置生效延迟 L；
  P2 走域名时客户端能自动跟上切换，但受 DNS TTL 限制，切换后仍有一段
     时间连接旧地址（残留窗口 W，0 < W <= TTL）；
  P3 可触发重新解析的事件构成集合 R，重连条件集合 == R（基数为 5）。

模型假设（全部显式声明，仿真中无随机数，结果可逐 tick 复算）：
  A1 两个后端 ipA（初始主库）/ ipB（备库）。切换时刻 f：主库身份翻转，
     旧主库地址进入黑洞（TCP 无响应，拨号在 D=3s 后超时，不发 RST）。
  A2 权威 DNS 在 f 同刻翻转记录，记录 TTL = tau；客户端缓存条目 (ip, expiry)。
  A3 基线客户端在 TTL 到期 tick 做后台刷新（对应 Go net resolver / JDBC
     refresh-on-expiry 行为），故 W = expiry - f 为确定值；若客户端只在
     拨号时惰性解析，则 W 在 (0, tau] 上近似均匀，期望 tau/2，报告中据此
     计算占比偏差。
  A4 每秒 1 个业务请求；连接池存活则复用（不拨号、不查 DNS）；池死则每
     tick 一次拨号试验，拨号到黑洞记 1 次失败。拨号超时 D 仅用于度量
     E1 触发的恢复时延，不改变每 tick 一次试验的计数口径。
  A5 写死地址模式从不查询 DNS；人工配置在 f+L 生效并重建连接池。
  A6 加固客户端接全部 5 类重解析事件。effective 触发次数按 dns_query 日志
     逐次归因（每次解析恰好一个触发事件）；observed 计数原始事件，不管策略
     是否接入。E1 在首次失败的 D 秒后驱逐缓存（只调度一次），E4 在连续失败
     达到 K 次时当场驱逐；D=3,K=6 时 E1 先生效，D=8,K=3 的微场景中 E4 先生效。
"""
from __future__ import annotations

import csv
import json
import os
from dataclasses import dataclass, field

ROOT = os.path.dirname(os.path.abspath(__file__))
LOG_DIR = os.path.join(ROOT, "logs")
TAB_DIR = os.path.join(ROOT, "tables")
DIAL_TIMEOUT_D = 3          # A4/A6：黑洞拨号超时秒数（默认）
HEALTH_EVERY = 5            # 加固客户端健康检查周期（秒）
BACKOFF_RESET_K = 6         # E4：连续失败达到该次数触发退避重置（主 Run）

IP_A, IP_B = "10.0.0.10", "10.0.0.20"
E1, E2, E3, E4, E5 = "E1", "E2", "E3", "E4", "E5"
EVENT_DESC = {
    E1: "拨号失败(TCP超时)后清除DNS缓存",
    E2: "健康检查探测到对端失效后清缓存",
    E3: "冷启动/缓存为空，首次解析",
    E4: "重连退避重置后的新拨号强制解析",
    E5: "TTL到期后台刷新解析",
}
BASELINE_POLICY = {E3, E5}
HARDENED_POLICY = {E1, E2, E3, E4, E5}


@dataclass
class DNS:
    ttl: int
    primary: str = IP_A

    def query(self, t: int) -> tuple[str, int]:
        # 权威服务器：返回当前主库 IP 与全新 TTL
        return self.primary, t + self.ttl


@dataclass
class Client:
    mode: str                 # "hardcoded" | "domain"
    policy: set[str]
    dns: DNS | None = None
    hardcoded_ip: str = IP_A
    cache_ip: str | None = None
    cache_expiry: int = -1
    pool_ip: str | None = None
    pool_alive: bool = False
    failure_streak: int = 0
    flush_at: int | None = None          # E1 安排的延迟清缓存时刻（只调度一次）
    pending_trigger: str | None = None   # 缓存被驱逐的根因，归因给下一次解析
    timeout_d: int = DIAL_TIMEOUT_D
    backoff_k: int = BACKOFF_RESET_K
    health_checks: bool = True           # 微场景可关闭，避免 E2 抢占观测
    observed: dict = field(default_factory=lambda: {e: 0 for e in (E1, E2, E3, E4, E5)})
    logs: list = field(default_factory=list)
    run: str = ""

    def _log(self, t, event, **kw):
        rec = {"t": t, "run": self.run, "event": event}
        rec.update(kw)
        self.logs.append(rec)

    def _resolve(self, t, trigger):
        ip, expiry = self.dns.query(t)
        self.cache_ip, self.cache_expiry = ip, expiry
        self._log(t, "dns_query", trigger=trigger, answer=ip, ttl=self.dns.ttl,
                  expiry=expiry, detail=EVENT_DESC[trigger])
        return ip

    def failover_flip(self, t):
        # 旧连接池在黑洞时刻失效
        if self.pool_alive:
            self.pool_alive = False
            self._log(t, "pool_dead", endpoint=self.pool_ip,
                      detail="主备切换，存量TCP连接黑洞")

    def tick(self, t):
        # 0) E1 安排的延迟清缓存（只在策略接入时才存在 flush_at）
        if self.flush_at is not None and t >= self.flush_at:
            self.cache_ip, self.cache_expiry, self.flush_at = None, -1, None
            self.pending_trigger = E1

        # 1) TTL 到期后台刷新（E5，仅域名模式且缓存存在）
        if self.mode == "domain" and self.cache_ip is not None and t >= self.cache_expiry:
            self.observed[E5] += 1
            self._resolve(t, E5)

        # 2) 加固客户端周期性健康检查（E2）：观察到失效即当场驱逐缓存
        if (self.mode == "domain" and self.health_checks and E2 in self.policy
                and t % HEALTH_EVERY == 0
                and self.pool_ip is not None and self.pool_ip != self.dns.primary):
            self.observed[E2] += 1
            self._log(t, "health_fail", trigger=E2, endpoint=self.pool_ip,
                      detail=EVENT_DESC[E2])
            self.cache_ip, self.cache_expiry, self.flush_at = None, -1, None
            self.pending_trigger = E2

        # 3) 每秒一个业务请求
        if self.pool_alive and self.mode == "domain":
            self._log(t, "pool_reuse", endpoint=self.pool_ip)
            return "ok"
        return self._dial(t)

    def _dial(self, t):
        if self.mode == "hardcoded":
            target = self.hardcoded_ip
        else:
            if self.cache_ip is None:
                # 若缓存是被 E1/E2 驱逐的，解析归因给驱逐根因；
                # 否则冷启动归 E3、退避重置后的新拨号归 E4
                trigger = self.pending_trigger or (
                    E3 if self.pool_ip is None else E4)
                if self.pending_trigger is None:
                    self.observed[trigger] += 1
                    self._log(t, "cache_empty", trigger=trigger,
                              detail=EVENT_DESC[trigger])
                self.pending_trigger = None
                target = self._resolve(t, trigger)
            else:
                target = self.cache_ip

        primary = self.dns.primary if self.dns else (IP_B if self.hardcoded_ip != IP_A else IP_A)
        if target == primary:
            self.pool_ip, self.pool_alive, self.failure_streak = target, True, 0
            self.flush_at = None
            self._log(t, "dial_ok", target=target, primary=primary)
            return "ok"

        # 拨号到黑洞 -> 超时失败。E1 事件对所有客户端都会发生，
        # 但只有策略接入 E1 时才调度缓存驱逐。
        self.failure_streak += 1
        self._log(t, "dial_fail", target=target, primary=primary,
                  timeout_s=self.timeout_d, detail="TCP无响应，拨号超时")
        self.observed[E1] += 1
        if self.mode == "domain":
            if E1 in self.policy and self.flush_at is None:
                self.flush_at = t + self.timeout_d
                self._log(t, "schedule_flush", trigger=E1, flush_at=self.flush_at,
                          detail=EVENT_DESC[E1])
            if self.failure_streak >= self.backoff_k:
                self.observed[E4] += 1
                self._log(t, "backoff_reset", trigger=E4,
                          detail=EVENT_DESC[E4] + "（策略未接入则不驱逐缓存）")
                self.failure_streak = 0
                if E4 in self.policy:
                    self.cache_ip, self.cache_expiry, self.flush_at = None, -1, None
                    self.pending_trigger = E4
        return "fail"

    def apply_config_change(self, t, new_ip):
        self.hardcoded_ip = new_ip
        self.pool_ip, self.pool_alive, self.failure_streak = None, False, 0
        self._log(t, "config_change", new_ip=new_ip,
                  detail="人工修改配置并重启进程，连接池重建")


@dataclass
class Segment:
    failover: int
    start: int
    end: int                 # 恢复 tick（首次成功）
    failures: int


def run_domain(name, ttl, failovers, policy, horizon,
               timeout_d=DIAL_TIMEOUT_D, backoff_k=BACKOFF_RESET_K,
               health_checks=True):
    dns = DNS(ttl=ttl)
    c = Client(mode="domain", policy=policy, dns=dns, run=name,
               timeout_d=timeout_d, backoff_k=backoff_k,
               health_checks=health_checks)
    fail_set = set(failovers)
    segments, cur = [], None
    for t in range(horizon):
        if t in fail_set:
            dns.primary = IP_B if dns.primary == IP_A else IP_A
            c._log(t, "failover", primary=dns.primary, detail="主备切换，权威DNS同刻翻转")
            c.failover_flip(t)
        r = c.tick(t)
        if r == "fail":
            if cur is None:
                cur = Segment(failover=len(segments) + 1, start=t, end=-1, failures=0)
            cur.failures += 1
        elif cur is not None and r == "ok":
            cur.end = t
            segments.append(cur)
            cur = None
    return c, segments


def run_hardcoded(name, failovers, delays, horizon):
    # delays[i] = 第 i+1 次切换的配置生效延迟 L
    dns = DNS(ttl=0, primary=IP_A)
    c = Client(mode="hardcoded", policy=set(), dns=dns, hardcoded_ip=IP_A, run=name)
    # 权威 DNS 在切换时刻翻转；人工配置在 f+L 生效（两件事互相独立）
    change_at = {f + L: (f, L) for f, L in zip(failovers, delays)}
    segments, cur = [], None
    for t in range(horizon):
        if t in set(failovers):
            dns.primary = IP_B if dns.primary == IP_A else IP_A
            c._log(t, "failover", primary=dns.primary,
                   detail="主备切换，权威DNS同刻翻转；客户端写死IP，不查询DNS")
            c.failover_flip(t)
        if t in change_at:
            f, L = change_at[t]
            c.apply_config_change(t, dns.primary)
            c._log(t, "config_latency", failover_at=f, latency_s=L,
                   detail="本次中断时长 == 配置生效延迟 L")
        r = c.tick(t)
        if r == "fail":
            if cur is None:
                cur = Segment(failover=len(segments) + 1, start=t, end=-1, failures=0)
            cur.failures += 1
        elif cur is not None and r == "ok":
            cur.end = t
            segments.append(cur)
            cur = None
    dns_queries = sum(1 for x in c.logs if x["event"] == "dns_query")
    return c, segments, dns_queries


def main():
    os.makedirs(LOG_DIR, exist_ok=True)
    os.makedirs(TAB_DIR, exist_ok=True)

    # ---- P1：写死地址，L 取 120s 与 300s，切换两次 ----
    hc, hc_segs, hc_queries = run_hardcoded(
        "hardcoded", failovers=[43, 211], delays=[120, 300], horizon=560)
    with open(os.path.join(LOG_DIR, "hardcoded.jsonl"), "w") as f:
        for r in hc.logs:
            f.write(json.dumps(r, ensure_ascii=False) + "\n")

    # ---- P2/P3：四组 TTL，每组切换两次，基线策略 {E3,E5} ----
    # failover 时刻对 5 取模刻意错开：1011%5=1（E1 先到）、1368%5=3（E2 先到），
    # 使加固组在两次切换中分别由 E1、E2 主导恢复，事件集合可逐项验证。
    groups = [
        ("domain_ttl5",    5,   [43, 127],    150),
        ("domain_ttl30",   30,  [211, 397],   450),
        ("domain_ttl300",  300, [503, 811],   1140),
        ("domain_ttl600",  600, [1011, 1368], 1990),
    ]
    baseline_runs = []
    for name, ttl, fos, horizon in groups:
        c, segs = run_domain(name, ttl, fos, BASELINE_POLICY, horizon)
        with open(os.path.join(LOG_DIR, name + ".jsonl"), "w") as f:
            for r in c.logs:
                f.write(json.dumps(r, ensure_ascii=False) + "\n")
        baseline_runs.append((name, ttl, fos, horizon, c, segs))

    # ---- 加固对照：TTL=600 接入全部 5 事件（K=6，E1 先于 E4 生效）----
    hc6, hc6_segs = run_domain("domain_ttl600_hardened", 600, [1011, 1368],
                               HARDENED_POLICY, 1990, backoff_k=6)
    with open(os.path.join(LOG_DIR, "domain_ttl600_hardened.jsonl"), "w") as f:
        for r in hc6.logs:
            f.write(json.dumps(r, ensure_ascii=False) + "\n")

    # ---- E4 微场景：D=8s > K=3 次失败，退避重置先于拨号超时，E4 单独生效；
    #      关闭健康检查，排除 E2 抢占 ----
    e4c, e4_segs = run_domain("domain_e4_micro", 600, [100], HARDENED_POLICY,
                              180, timeout_d=8, backoff_k=3, health_checks=False)
    with open(os.path.join(LOG_DIR, "domain_e4_micro.jsonl"), "w") as f:
        for r in e4c.logs:
            f.write(json.dumps(r, ensure_ascii=False) + "\n")

    # ---- 失败台账 ledger.csv ----
    rows = []
    for i, seg in enumerate(hc_segs, 1):
        L = [120, 300][i - 1]
        rows.append({
            "run": "hardcoded", "ttl_s": "-", "failover": i,
            "failover_at": [43, 211][i - 1],
            "stale_window_s": seg.end - seg.start,
            "failures": seg.failures,
            "expected_failures": L,
            "window_share_of_ttl_pct": "-",
            "deviation_vs_ttl_half_pct": "-",
            "active_triggers": "（无：从不查询DNS）",
        })
    for name, ttl, fos, horizon, c, segs in baseline_runs:
        for i, seg in enumerate(segs, 1):
            w = seg.end - seg.start
            rows.append({
                "run": name, "ttl_s": ttl, "failover": i,
                "failover_at": fos[i - 1],
                "stale_window_s": w,
                "failures": seg.failures,
                "expected_failures": w,
                "window_share_of_ttl_pct": f"{100 * w / ttl:.1f}",
                "deviation_vs_ttl_half_pct": f"{100 * (w - ttl / 2) / (ttl / 2):+.1f}",
                "active_triggers": "E3,E5",
            })
    for i, seg in enumerate(hc6_segs, 1):
        w = seg.end - seg.start
        rows.append({
            "run": "domain_ttl600_hardened", "ttl_s": 600, "failover": i,
            "failover_at": [1011, 1368][i - 1],
            "stale_window_s": w,
            "failures": seg.failures,
            "expected_failures": w,
            "window_share_of_ttl_pct": f"{100 * w / 600:.2f}",
            "deviation_vs_ttl_half_pct": "-",
            "active_triggers": "E1,E2,E3,E4,E5",
        })
    for i, seg in enumerate(e4_segs, 1):
        w = seg.end - seg.start
        rows.append({
            "run": "domain_e4_micro", "ttl_s": 600, "failover": i,
            "failover_at": 100,
            "stale_window_s": w,
            "failures": seg.failures,
            "expected_failures": w,
            "window_share_of_ttl_pct": f"{100 * w / 600:.2f}",
            "deviation_vs_ttl_half_pct": "-",
            "active_triggers": "E4（D=8s,K=3，关闭健康检查，E4先于E1）",
        })
    fields = ["run", "ttl_s", "failover", "failover_at", "stale_window_s",
              "failures", "expected_failures", "window_share_of_ttl_pct",
              "deviation_vs_ttl_half_pct", "active_triggers"]
    with open(os.path.join(TAB_DIR, "failure_ledger.csv"), "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=fields)
        w.writeheader()
        w.writerows(rows)

    # ---- 重解析事件计数 trigger_events.csv ----
    # observed=事件发生次数（无论策略是否接入）；
    # effective=该事件真正触发一次重解析的次数，从 dns_query 日志逐次归因。
    def effective_map(c):
        m = {e: 0 for e in (E1, E2, E3, E4, E5)}
        for r in c.logs:
            if r["event"] == "dns_query":
                m[r["trigger"]] += 1
        return m

    with open(os.path.join(TAB_DIR, "trigger_events.csv"), "w", newline="") as f:
        w = csv.writer(f)
        w.writerow(["run", "event", "description", "observed", "effective", "in_policy"])

        def emit(run_name, c, policy):
            eff = effective_map(c)
            for ev in (E1, E2, E3, E4, E5):
                w.writerow([run_name, ev, EVENT_DESC[ev], c.observed[ev],
                            eff[ev], "yes" if ev in policy else "no"])

        for name, ttl, fos, horizon, c, segs in baseline_runs:
            emit(name, c, BASELINE_POLICY)
        emit("domain_ttl600_hardened", hc6, HARDENED_POLICY)
        emit("domain_e4_micro", e4c, HARDENED_POLICY)
        # 写死地址：E1 事件全程在发生（拨号黑洞），但策略为空，effective 全 0
        w.writerow(["hardcoded", "E1", EVENT_DESC[E1], hc.observed[E1], 0, "no"])
        for ev in (E2, E3, E4, E5):
            w.writerow(["hardcoded", ev, EVENT_DESC[ev], 0, 0, "no"])

    # ---- 控制台摘要 ----
    print("== P1 hardcoded ==")
    for i, seg in enumerate(hc_segs, 1):
        L = [120, 300][i - 1]
        print(f"  failover#{i} f={seg.start} recover={seg.end} "
              f"outage={seg.end - seg.start}s L={L}s failures={seg.failures} "
              f"match={seg.end - seg.start == L == seg.failures}")
    print(f"  dns_queries={hc_queries} (必须为0)")
    print("== P2 baseline domain ==")
    for name, ttl, fos, horizon, c, segs in baseline_runs:
        for i, seg in enumerate(segs, 1):
            w = seg.end - seg.start
            print(f"  {name} failover#{i} f={seg.start} W={w}s "
                  f"(0<W<={ttl}: {0 < w <= ttl}) failures={seg.failures}")
    print("== hardened TTL=600 ==")
    for i, seg in enumerate(hc6_segs, 1):
        print(f"  failover#{i} f={seg.start} W={seg.end - seg.start}s "
              f"failures={seg.failures}")
    print("ledger ->", os.path.join(TAB_DIR, "failure_ledger.csv"))


if __name__ == "__main__":
    main()
