#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
详情接口 40 字段全量返回 vs 按需裁剪 —— 可复现实验。

对应任务要求：
  1) 证明全量返回开销与字段数成正比、与客户端用量无关；
  2) 证明按需裁剪节省流量（字节 + gzip + 序列化 CPU + 月度流量折算）；
  3) 量化代价：缓存命中率按字段组合数碎片化（LRU 仿真 + 组合空间计数）；
  4) 定出必须保留的字段集合 = 各端用量交集（示例 40 字段、公共 3 个）；
  5) 四组字段数 {3,12,24,40} 的响应大小与网关统计（gateway_access.jsonl）对账，
     超标组写出字段数、集合与占比偏差。

阶段（可单独运行）：
  go       调用 Go 探针生成 artifacts/go_measure.json 与 gateway_access.jsonl，
           并跑 go test -bench 存 artifacts/go_bench.txt（无 go 时复用已有产物）
  proof    线性正比 / 用量无关 / 公共集交集 / 节省测算 / 缓存碎片化仿真，
           写 proof_result.json、cache_fragmentation.json(.md)
  analyze  只读网关日志 + go_measure + catalog，做加法模型对账与预算合规，
           写 comparison.csv / comparison.md / comparison_summary.json
  all      go -> proof -> analyze（默认）

纯 Python 标准库。固定随机种子 20261203。
"""
from __future__ import annotations

import csv
import json
import math
import os
import random
import shutil
import subprocess
import sys
from collections import OrderedDict
from datetime import datetime, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
ART = ROOT / "artifacts"
CATALOG = ROOT / "internal" / "detail" / "catalog.json"
SEED = 20261203
ITEM_POOL = 200

# 流量折算口径（题面未给真实 QPS，显式声明假设；可用真实网关 QPS 替换重算）。
AVG_QPS = 100
MONTH_DAYS = 30
MONTHLY_REQUESTS = AVG_QPS * 86400 * MONTH_DAYS  # 259,200,000

# 缓存仿真口径。
CACHE_ITEMS = 2000
CACHE_REQUESTS = 120_000
CACHE_WARMUP = 2000
CACHE_CAPS = [2000, 4000]
COMBO_COUNTS = [16, 64, 256]


# ---------------------------------------------------------------------------
# 通用工具
# ---------------------------------------------------------------------------

def load_json(path: Path):
    with path.open("r", encoding="utf-8") as f:
        return json.load(f)


def write_json(path: Path, obj) -> None:
    path.write_text(json.dumps(obj, ensure_ascii=False, indent=2, sort_keys=False) + "\n",
                    encoding="utf-8")


def quantile(sorted_vals: list[float], q: float) -> float:
    if not sorted_vals:
        return 0.0
    if len(sorted_vals) == 1:
        return float(sorted_vals[0])
    pos = q * (len(sorted_vals) - 1)
    lo = math.floor(pos)
    hi = math.ceil(pos)
    if lo == hi:
        return float(sorted_vals[lo])
    return sorted_vals[lo] * (hi - pos) + sorted_vals[hi] * (pos - lo)


def linfit(xs: list[float], ys: list[float]) -> tuple[float, float, float]:
    """最小二乘 y = a*x + b，返回斜率、截距、R^2。"""
    n = len(xs)
    sx = sum(xs)
    sy = sum(ys)
    sxx = sum(x * x for x in xs)
    sxy = sum(x * y for x, y in zip(xs, ys))
    denom = n * sxx - sx * sx
    a = (n * sxy - sx * sy) / denom
    b = (sy - a * sx) / n
    ym = sy / n
    ss_res = sum((y - (a * x + b)) ** 2 for x, y in zip(xs, ys))
    ss_tot = sum((y - ym) ** 2 for y in ys)
    r2 = 1.0 - ss_res / ss_tot if ss_tot > 0 else 1.0
    return a, b, r2


class Checks:
    """轻量断言收集器：任何失败都记录，最后由 all_checks_passed 汇总。"""

    def __init__(self) -> None:
        self.items: list[dict] = []

    def check(self, name: str, ok: bool, detail: str = "") -> bool:
        self.items.append({"name": name, "ok": bool(ok), "detail": detail})
        if not ok:
            print(f"  [FAIL] {name}: {detail}")
        return bool(ok)

    @property
    def passed(self) -> bool:
        return all(c["ok"] for c in self.items)


# ---------------------------------------------------------------------------
# 阶段 go：驱动真实 Go 探针与基准
# ---------------------------------------------------------------------------

def stage_go() -> None:
    ART.mkdir(parents=True, exist_ok=True)
    go = shutil.which("go")
    if go is None:
        print("[go] 未找到 go 工具链，复用 artifacts/ 中已有 Go 产物。")
        if not (ART / "go_measure.json").exists() or not (ART / "gateway_access.jsonl").exists():
            raise RuntimeError("缺少 go_measure.json / gateway_access.jsonl 且无 go 可重新生成")
        return

    print("[go] 运行 fieldprobe measure+replay ...")
    proc = subprocess.run(
        [go, "run", "./cmd/fieldprobe", "-dir", "artifacts", "all"],
        cwd=ROOT, capture_output=True, text=True, timeout=600,
    )
    print(proc.stdout.strip())
    if proc.returncode != 0:
        print(proc.stderr[-4000:])
        if (ART / "go_measure.json").exists() and (ART / "gateway_access.jsonl").exists():
            print("[go] 探针运行失败但已有产物，继续使用既有产物。")
        else:
            raise RuntimeError("fieldprobe 运行失败且无既有产物")

    print("[go] 运行 go test -bench ...")
    bench_path = ART / "go_bench.txt"
    with bench_path.open("w", encoding="utf-8") as out:
        bp = subprocess.run(
            [go, "test", "./internal/detail/",
             "-bench", "BenchmarkRender|BenchmarkMarshalOnly",
             "-benchmem", "-run", "^$", "-count=1"],
            cwd=ROOT, stdout=out, stderr=subprocess.STDOUT, text=True, timeout=600,
        )
    print(f"[go] 基准原始输出 -> {bench_path.relative_to(ROOT)} (exit={bp.returncode})")


def parse_go_bench(path: Path) -> dict:
    """从 go test -bench 文本提取 ns/op 与 B/op。"""
    out: dict[str, dict] = {}
    if not path.exists():
        return out
    for line in path.read_text(encoding="utf-8").splitlines():
        parts = line.split()
        if not parts or not parts[0].startswith("Benchmark"):
            continue
        name = parts[0]
        ns = int(parts[2]) if len(parts) > 2 and parts[2].endswith("ns/op") else None
        # 形如: BenchmarkRenderCore3-16  454882  2354 ns/op  6890 B/op  17 allocs/op
        ns_op = b_op = allocs = None
        for i, p in enumerate(parts):
            if p == "ns/op" and i >= 1:
                try:
                    ns_op = float(parts[i - 1])
                except ValueError:
                    pass
            if p == "B/op" and i >= 1:
                try:
                    b_op = int(parts[i - 1])
                except ValueError:
                    pass
            if p == "allocs/op" and i >= 1:
                try:
                    allocs = int(parts[i - 1])
                except ValueError:
                    pass
        key = name.split("-")[0].replace("Benchmark", "")
        if "/n" in name:  # BenchmarkMarshalOnly/n3-16
            sub = name.split("/")[1].split("-")[0]
            key = f"MarshalOnly_{sub}"
        out[key] = {"ns_op": ns_op, "b_op": b_op, "allocs_op": allocs}
    return out


# ---------------------------------------------------------------------------
# 阶段 proof：线性证明 + 用量无关 + 公共集 + 节省 + 缓存碎片化
# ---------------------------------------------------------------------------

def load_gateway_records() -> list[dict]:
    records = []
    with (ART / "gateway_access.jsonl").open("r", encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if line:
                records.append(json.loads(line))
    return records


def stage_proof() -> dict:
    chk = Checks()
    cat = load_json(CATALOG)
    meas = load_json(ART / "go_measure.json")
    bench = parse_go_bench(ART / "go_bench.txt")
    records = load_gateway_records()

    result: dict = {"generated_at": datetime.now(timezone.utc).isoformat(),
                    "seed": SEED, "checks": []}

    # ---- P0 目录/题设口径 ----
    chk.check("catalog_40_fields", len(cat["fields"]) == 40, f"fields={len(cat['fields'])}")
    common = cat["common_fields"]
    chk.check("common_is_three", len(common) == 3, f"common={common}")
    inter = sorted(set.intersection(*[set(c["uses"]) for c in cat["clients"]]))
    chk.check("client_intersection_equals_common", inter == sorted(common),
              f"intersection={inter}")
    for g in cat["groups"]:
        chk.check(f"group_count_{g['id']}", len(g["fields"]) == g["field_count"],
                  f"declared={g['field_count']} actual={len(g['fields'])}")
    chk.check("gateway_records_800", len(records) == 800, f"records={len(records)}")
    chk.check("gateway_all_200", all(r["status"] == 200 for r in records),
              f"statuses={set(r['status'] for r in records)}")

    # ---- P1 等宽受控：bytes 对字段数严格线性（边际成本恒定）----
    ec = meas["equal_weight_curve"]
    formula_ok = all(p["bytes"] == 1 + 26 * p["n"] for p in ec if p["n"] >= 1)
    chk.check("equal_weight_exact_linear_bytes=1+26n", formula_ok,
              f"n=40 bytes={ec[-1]['bytes']} formula={1 + 26 * 40}")
    a_eq, b_eq, r2_eq = linfit([p["n"] for p in ec], [p["bytes"] for p in ec])
    chk.check("equal_weight_r2_1", r2_eq > 0.999999, f"fit bytes={a_eq:.4f}*n+{b_eq:.4f} R2={r2_eq:.8f}")

    # ---- P2 真实 40 字段目录：随机子集均值线性（与具体字段无关的平均律）----
    sc = meas["subset_curve"]
    a_sub, b_sub, r2_sub = linfit([p["n"] for p in sc], [p["mean_bytes"] for p in sc])
    chk.check("random_subset_mean_linear_r2>0.99", r2_sub > 0.99,
              f"mean_bytes={a_sub:.3f}*n+{b_sub:.3f} R2={r2_sub:.5f}")
    # 端点锚定：子集曲线固定渲染参考订单 id=1；n=40 时所有试验都是全量 40 字段，
    # 均值必须等于 G4 组的 id=1 参考字节数 ref_bytes。
    g4_ref = next(g["ref_bytes"] for g in meas["groups"] if g["id"] == "G4_full")
    chk.check("subset_n40_equals_full_ref", abs(sc[-1]["mean_bytes"] - g4_ref) < 0.01,
              f"subset40={sc[-1]['mean_bytes']:.1f} G4ref(id1)={g4_ref}")

    # 目录前缀曲线（异构权重 + 末尾 items）仍单调且大体线性。
    rc = meas["realistic_curve"]
    prefix_mono = all(rc[i + 1]["bytes"] > rc[i]["bytes"] for i in range(len(rc) - 1))
    chk.check("prefix_curve_monotone", prefix_mono, "40 个前缀点严格递增")
    a_pf, b_pf, r2_pf = linfit([p["n"] for p in rc], [p["bytes"] for p in rc])
    chk.check("prefix_curve_r2>0.90", r2_pf > 0.90, f"bytes={a_pf:.2f}*n+{b_pf:.2f} R2={r2_pf:.4f}")
    a_ns, b_ns, r2_ns = linfit([p["n"] for p in rc], [p["marshal_ns_median"] for p in rc])
    chk.check("marshal_ns_linear_r2>0.90", r2_ns > 0.90,
              f"marshal_ns={a_ns:.1f}*n+{b_ns:.1f} R2={r2_ns:.4f}")

    # 权威 Go benchmark（MarshalOnly）四点近似线性。
    mo = {k: v for k, v in bench.items() if k.startswith("MarshalOnly_n")}
    if mo:
        ns_pts = sorted((int(k.split("_n")[1]), v["ns_op"]) for k, v in mo.items() if v["ns_op"])
        if len(ns_pts) >= 4:
            a_b, b_b, r2_b = linfit([n for n, _ in ns_pts], [ns for _, ns in ns_pts])
            chk.check("go_bench_marshal_linear_r2>0.95", r2_b > 0.95,
                      f"points={ns_pts} fit ns={a_b:.1f}*n+{b_b:.1f} R2={r2_b:.4f}")
            result["go_bench_marshal_only"] = {f"n{n}": ns for n, ns in ns_pts}
        render_bench = {k: v["ns_op"] for k, v in bench.items()
                        if k in ("RenderCore3", "RenderMobile12", "RenderPC24", "RenderFull40") and v["ns_op"]}
        result["go_bench_render_e2e_ns"] = render_bench

    # ---- P3 与用量无关：旧全量路径没有用量输入，两标签同路径同成本 ----
    ui = meas["usage_invariance"]
    chk.check("usage_invariance_bytes", ui["full_bytes_at_id7"] > 1000,
              f"full40 id7 bytes={ui['full_bytes_at_id7']}")
    chk.check("usage_invariance_timing_ratio_near_1",
              0.9 < ui["ns_ratio_used3_over_used40"] < 1.1,
              f"ns ratio used3/used40={ui['ns_ratio_used3_over_used40']:.4f}")
    result["usage_invariance"] = ui

    # ---- P4 裁剪节省（四组均值 + gzip + 月度折算 + CPU）----
    groups = {g["id"]: g for g in meas["groups"]}
    g1, g2, g3, g4 = (groups["G1_core"], groups["G2_light"],
                      groups["G3_wide"], groups["G4_full"])
    savings = {}
    for gid, g in [("G1_core", g1), ("G2_light", g2), ("G3_wide", g3)]:
        raw_save = g4["mean_bytes"] - g["mean_bytes"]
        gz_save = g4["mean_gzip_bytes"] - g["mean_gzip_bytes"]
        savings[gid] = {
            "n_fields": g["field_count"],
            "mean_bytes": round(g["mean_bytes"], 1),
            "vs_full_bytes_saved_per_req": round(raw_save, 1),
            "raw_saving_pct": round(100 * raw_save / g4["mean_bytes"], 2),
            "size_ratio_vs_full": round(g["mean_bytes"] / g4["mean_bytes"], 4),
            "mean_gzip_bytes": round(g["mean_gzip_bytes"], 1),
            "gzip_saving_pct": round(100 * gz_save / g4["mean_gzip_bytes"], 2) if gz_save > 0 else None,
            "monthly_raw_saved_GB_decimal": round(MONTHLY_REQUESTS * raw_save / 1e9, 2),
            "monthly_raw_saved_GiB": round(MONTHLY_REQUESTS * raw_save / (1024 ** 3), 2),
            "monthly_gzip_saved_GB": round(MONTHLY_REQUESTS * max(gz_save, 0) / 1e9, 2),
        }
    # CPU：用 go benchmark 端到端 Render 的 ns/op 差（权威 -bench 输出）。
    rb = result.get("go_bench_render_e2e_ns", {})
    if "RenderFull40" in rb and "RenderCore3" in rb:
        cpu_save_ns = rb["RenderFull40"] - rb["RenderCore3"]
        savings["cpu"] = {
            "render_full40_ns_op": rb["RenderFull40"],
            "render_core3_ns_op": rb["RenderCore3"],
            "saved_ns_per_request": round(cpu_save_ns, 1),
            "monthly_saved_core_seconds": round(MONTHLY_REQUESTS * cpu_save_ns / 1e9, 1),
            "monthly_saved_core_hours": round(MONTHLY_REQUESTS * cpu_save_ns / 1e9 / 3600, 2),
            "note": "端到端 Render 基准含确定性值组装+投影+json.Marshal；序列化独占成本见 MarshalOnly。",
        }
    result["savings"] = {"assumption": f"avg_qps={AVG_QPS}, days={MONTH_DAYS}, monthly_requests={MONTHLY_REQUESTS}",
                         "groups": savings,
                         "full_baseline": {"mean_bytes": round(g4["mean_bytes"], 1),
                                           "mean_gzip_bytes": round(g4["mean_gzip_bytes"], 1)}}
    chk.check("core_saves_over_90pct", savings["G1_core"]["raw_saving_pct"] > 90,
              f"G1 raw saving={savings['G1_core']['raw_saving_pct']}%")

    # ---- P5 缓存碎片化仿真 ----
    cache = run_cache_simulation(cat)
    write_json(ART / "cache_fragmentation.json", cache)
    write_cache_md(ART / "cache_fragmentation.md", cache)
    result["cache_fragmentation"] = {
        "combinatorial_keyspace_optional_37": 2 ** 37,
        "regimes": [
            {"mode": r["mode"], "C": r["C"], "cap": r["cap"],
             "hit_rate": r["hit_rate"], "distinct_keys": r["distinct_keys_ever"]}
            for r in cache["regimes"]
        ],
        "canonical_hit_rate": cache["canonical_hit_rate"],
    }
    # 结构性断言：按渲染体键控时，组合越多命中率越低；规范对象缓存不受组合数影响。
    def hr(mode: str, c: int, cap: int = 4000):
        for r in cache["regimes"]:
            if r["mode"] == mode and r["C"] == c and r["cap"] == cap:
                return r["hit_rate"]
        return None
    hr_c1 = hr("rendered", 1)
    hr_c4 = hr("rendered", 4)
    hr_c64 = hr("rendered", 64)
    hr_c256 = hr("rendered", 256)
    chk.check("cache_C1_hit_high", hr_c1 is not None and hr_c1 > 0.9, f"C=1 hit={hr_c1}")
    chk.check("cache_fragmentation_degrades",
              hr_c1 > hr_c4 > hr_c64 > hr_c256 or (hr_c1 > hr_c64 and hr_c64 > hr_c256),
              f"hit C1={hr_c1:.4f} C4={hr_c4:.4f} C64={hr_c64:.4f} C256={hr_c256:.4f}")
    chk.check("cache_C256_severe", hr_c256 is not None and hr_c256 < 0.6 * hr_c1,
              f"C256={hr_c256:.4f} vs C1={hr_c1:.4f}")
    chk.check("cache_canonical_flat",
              abs(cache["canonical_hit_rate"] - hr_c1) < 0.02,
              f"canonical={cache['canonical_hit_rate']:.4f} vs rendered C1={hr_c1:.4f}")

    result["checks"] = chk.items
    result["all_checks_passed"] = chk.passed
    write_json(ART / "proof_result.json", result)
    print(f"[proof] 断言 {sum(c['ok'] for c in chk.items)}/{len(chk.items)} 通过；"
          f"all_checks_passed={chk.passed}")
    return result


# ---------------------------------------------------------------------------
# 缓存碎片化 LRU 仿真
# ---------------------------------------------------------------------------

def zipf_cdf(n_items: int, s: float) -> list[float]:
    weights = [1.0 / ((i + 1) ** s) for i in range(n_items)]
    total = sum(weights)
    cdf = []
    acc = 0.0
    for w in weights:
        acc += w / total
        cdf.append(acc)
    return cdf


def zipf_sample(cdf: list[float], rng: random.Random) -> int:
    u = rng.random()
    lo, hi = 0, len(cdf) - 1
    while lo < hi:
        mid = (lo + hi) // 2
        if cdf[mid] >= u:
            hi = mid
        else:
            lo = mid + 1
    return lo


def lru_run(key_stream, cap: int, warmup: int) -> dict:
    cache: OrderedDict = OrderedDict()
    ever: set = set()
    hits_all = total_all = 0
    hits_post = n_post = 0
    for i, k in enumerate(key_stream):
        total_all += 1
        if k in cache:
            cache.move_to_end(k)
            hits_all += 1
            if i >= warmup:
                hits_post += 1
        else:
            cache[k] = True
            ever.add(k)
            if len(cache) > cap:
                cache.popitem(last=False)
        if i >= warmup:
            n_post += 1
    return {
        "hit_rate_all": round(hits_all / total_all, 4),
        "hit_rate": round(hits_post / n_post, 4),
        "hits_post": hits_post, "requests_post": n_post,
        "distinct_keys_ever": len(ever),
    }


def build_combo_profiles(cat: dict, c_count: int, seed: int) -> list[str]:
    common = set(cat["common_fields"])
    optional = [f["key"] for f in cat["fields"] if f["key"] not in common]
    rng = random.Random(seed)
    combos: set[tuple[str, ...]] = set()
    while len(combos) < c_count:
        picked = [k for k in optional if rng.random() < 0.5]
        combos.add(tuple(sorted(common | set(picked))))
    return [f"combo{c_count}-{j}" for j in range(c_count)]


def run_cache_simulation(cat: dict) -> dict:
    rng = random.Random(SEED)
    cdf = zipf_cdf(CACHE_ITEMS, s=1.0)
    item_seq = [zipf_sample(cdf, rng) for _ in range(CACHE_REQUESTS)]

    profile_pools: dict[str, list[str]] = {
        "C1_full": ["full"],
        "C4_views": ["web_core", "mobile", "pc", "bi"],
        "C6_named": ["web_core", "mini", "mobile", "bi", "pc", "full"],
    }
    for c in COMBO_COUNTS:
        profile_pools[f"C{c}_random_combos"] = build_combo_profiles(cat, c, SEED + c)

    regimes = []
    canonical_rates = []
    for pool_name, profiles in profile_pools.items():
        c_count = len(profiles)
        # 确定性种子（不能用内置 hash()：字符串 hash 受 PYTHONHASHSEED 随机化）。
        pool_seed = SEED + len(pool_name) * 1009 + sum(ord(ch) for ch in pool_name)
        prng = random.Random(pool_seed)
        prof_seq = [profiles[prng.randrange(c_count)] for _ in range(CACHE_REQUESTS)]

        # 模式 A：按 (item, 字段组合) 键控渲染结果 —— 组合数即键空间倍数。
        for cap in CACHE_CAPS:
            keys = ((item_seq[i], prof_seq[i]) for i in range(CACHE_REQUESTS))
            stats = lru_run(keys, cap, CACHE_WARMUP)
            regimes.append({"mode": "rendered", "pool": pool_name, "C": c_count,
                            "cap": cap, **stats})

        # 模式 B：规范全量对象按 item 键控 + 读时投影（组合不进入缓存键）。
        keys = (item_seq[i] for i in range(CACHE_REQUESTS))
        stats = lru_run(keys, CACHE_CAPS[0], CACHE_WARMUP)
        canonical_rates.append(stats["hit_rate"])

    canonical_hit_rate = round(sum(canonical_rates) / len(canonical_rates), 4)
    return {
        "params": {"seed": SEED, "items": CACHE_ITEMS, "requests": CACHE_REQUESTS,
                   "warmup": CACHE_WARMUP, "caps": CACHE_CAPS, "zipf_s": 1.0,
                   "item_popularity": "Zipf(1/(i+1)^1)"},
        "combinatorial_space": {
            "mandatory_common": len(cat["common_fields"]),
            "optional_fields": len(cat["fields"]) - len(cat["common_fields"]),
            "possible_combinations": 2 ** (len(cat["fields"]) - len(cat["common_fields"])),
            "note": "公共 3 字段强制保留后，其余 37 个字段每个可独立取舍，理论组合数 2^37；"
                    "命名视图把 C 限制为端数量（本例 4~6），任意 fields= 调用则可逼近组合爆炸。",
        },
        "regimes": regimes,
        "canonical_hit_rate": canonical_hit_rate,
        "mitigation": "缓存规范全量对象（键仅 item_id），在网关/序列化层按视图投影；"
                      "缓存命中率与字段组合数解耦，代价是每次请求多一次投影/序列化（见 proof_result.savings.cpu）。"
                      "若坚持缓存裁剪后的渲染体，则只允许命名视图（C=端数）并按视图分池设置容量。",
    }


def write_cache_md(path: Path, cache: dict) -> None:
    lines = ["# 缓存命中率 × 字段组合数碎片化仿真", "",
             f"- 种子 {cache['params']['seed']}；商品/对象数 {cache['params']['items']}；"
             f"请求 {cache['params']['requests']}（丢弃前 {cache['params']['warmup']} 预热）；"
             f"流行度 Zipf s=1.0；LRU 条目容量 {cache['params']['caps']}。",
             f"- 组合空间：公共 {cache['combinatorial_space']['mandatory_common']} 个强制，"
             f"可选 {cache['combinatorial_space']['optional_fields']} 个，"
             f"理论组合 **2^37 = {cache['combinatorial_space']['possible_combinations']:,}**。",
             "",
             "| 缓存模式 | 配置池 | 组合数 C | 容量 | 历史不同键 | 命中率(去预热) | 全量C1同容量对照 |",
             "|---|---|---:|---:|---:|---:|---:|"]
    base = {r["cap"]: r["hit_rate"] for r in cache["regimes"]
            if r["mode"] == "rendered" and r["pool"] == "C1_full"}
    for r in cache["regimes"]:
        if r["mode"] != "rendered":
            continue
        lines.append(f"| 渲染体按键 `(item,组合)` | {r['pool']} | {r['C']} | {r['cap']} | "
                     f"{r['distinct_keys_ever']} | **{r['hit_rate']:.4f}** | {base.get(r['cap'], 0):.4f} |")
    lines += ["", f"**规范对象缓存 + 读时投影**（键仅 `item_id`）命中率：**{cache['canonical_hit_rate']:.4f}**，"
                  "在所有组合池下相同——碎片化被消除。", "",
              f"> {cache['mitigation']}", ""]
    path.write_text("\n".join(lines), encoding="utf-8")


# ---------------------------------------------------------------------------
# 阶段 analyze：网关日志对账 + 预算合规
# ---------------------------------------------------------------------------

def stage_analyze() -> dict:
    cat = load_json(CATALOG)
    meas = load_json(ART / "go_measure.json")
    records = load_gateway_records()
    budget = cat["budget_bytes"]
    weights = {w["key"]: w["mean_entry_bytes"] for w in meas["field_weights"]}
    group_def = {g["id"]: g for g in cat["groups"]}

    # 网关统计聚合。
    gw: dict[str, list[dict]] = {}
    for r in records:
        gw.setdefault(r["group"], []).append(r)

    rows = []
    for gid, gdef in group_def.items():
        recs = gw[gid]
        body = sorted(r["body_bytes"] for r in recs)
        gz = sorted(r["gzip_bytes"] for r in recs)
        n = len(recs)
        gw_mean = sum(body) / n
        gw_total = sum(body)
        gw_p50 = quantile(body, 0.50)
        gw_p95 = quantile(body, 0.95)
        gw_max = body[-1]
        gz_mean = sum(gz) / n
        gz_p95 = quantile(gz, 0.95)
        exceed = sum(1 for x in body if x > budget)
        # 加法模型：B_pred = 2 花括号 + (m-1) 逗号 + Σ 单字段平均条目长度。
        m = len(gdef["fields"])
        pred_mean = 2 + (m - 1) + sum(weights[k] for k in gdef["fields"])
        pred_total = pred_mean * n
        delta_mean = gw_mean - pred_mean
        rel_dev = 100 * delta_mean / pred_mean
        delta_total = gw_total - pred_total
        mean_budget_dev = 100 * (gw_mean - budget) / budget
        p95_budget_dev = 100 * (gw_p95 - budget) / budget
        rows.append({
            "group": gid, "group_name": gdef["name"], "view": gdef["view"],
            "field_count": m, "fields": gdef["fields"],
            "n_requests": n,
            "gw_mean_bytes": round(gw_mean, 2),
            "gw_p50_bytes": round(gw_p50, 1),
            "gw_p95_bytes": round(gw_p95, 1),
            "gw_max_bytes": gw_max,
            "gw_total_bytes": gw_total,
            "gw_gzip_mean_bytes": round(gz_mean, 2),
            "gw_gzip_p95_bytes": round(gz_p95, 1),
            "model_pred_mean_bytes": round(pred_mean, 2),
            "model_pred_total_bytes": round(pred_total, 1),
            "reconcile_delta_mean": round(delta_mean, 3),
            "reconcile_rel_dev_pct": round(rel_dev, 4),
            "reconcile_delta_total": round(delta_total, 1),
            "budget_bytes": budget,
            "mean_vs_budget_dev_pct": round(mean_budget_dev, 2),
            "p95_vs_budget_dev_pct": round(p95_budget_dev, 2),
            "requests_over_budget": exceed,
            "over_budget_rate_pct": round(100 * exceed / n, 1),
            "verdict_p95_rule": "超标" if gw_p95 > budget else "达标",
            "verdict_mean_rule": "超标" if gw_mean > budget else "达标",
        })

    full_mean = next(r["gw_mean_bytes"] for r in rows if r["group"] == "G4_full")
    for r in rows:
        r["size_share_of_full_pct"] = round(100 * r["gw_mean_bytes"] / full_mean, 2)
        r["count_share_of_40_pct"] = round(100 * r["field_count"] / 40, 2)
        r["share_gap_pp"] = round(r["size_share_of_full_pct"] - r["count_share_of_40_pct"], 2)

    # 超标卡（p95 口径判定；同时保留均值口径）。
    over = [r for r in rows if r["verdict_p95_rule"] == "超标"]
    for r in over:
        r["over_card"] = {
            "field_count": r["field_count"],
            "set": r["fields"],
            "set_labels": [next(f["label"] for f in cat["fields"] if f["key"] == k) for k in r["fields"]],
            "budget_bytes": budget,
            "gw_p95_bytes": r["gw_p95_bytes"],
            "p95_deviation_pct": r["p95_vs_budget_dev_pct"],
            "gw_mean_bytes": r["gw_mean_bytes"],
            "mean_deviation_pct": r["mean_vs_budget_dev_pct"],
            "over_budget_request_rate_pct": r["over_budget_rate_pct"],
            "share_gap_pp": r["share_gap_pp"],
        }

    summary = {
        "generated_at": datetime.now(timezone.utc).isoformat(),
        "budget_standard": {
            "budget_bytes": budget,
            "rule": "组合规按网关统计 p95 body_bytes <= B=1024 判定（网关 SLO 口径）；"
                    "同时报告均值偏差与逐请求超标率，均值口径一并列出。",
            "note": cat["budget_note"],
        },
        "reconciliation_tolerance_pct": 0.5,
        "rows": rows,
        "over_standard_groups": [r["over_card"] for r in over],
        "reconcile_max_abs_rel_dev_pct": max(abs(r["reconcile_rel_dev_pct"]) for r in rows),
    }
    write_json(ART / "comparison_summary.json", summary)
    write_comparison_csv(ART / "comparison.csv", rows)
    write_comparison_md(ART / "comparison.md", summary, cat)

    chk = Checks()
    chk.check("reconcile_within_0.5pct",
              summary["reconcile_max_abs_rel_dev_pct"] < 0.5,
              f"max |相对偏差|={summary['reconcile_max_abs_rel_dev_pct']:.4f}%")
    chk.check("exactly_two_groups_over_p95", len(over) == 2,
              f"over={[r['group'] for r in over]}")
    chk.check("G4_all_requests_over",
              next(r for r in rows if r["group"] == "G4_full")["requests_over_budget"] == 200)
    chk.check("G1_fully_compliant",
              next(r for r in rows if r["group"] == "G1_core")["requests_over_budget"] == 0)
    print(f"[analyze] 对账最大相对偏差 {summary['reconcile_max_abs_rel_dev_pct']:.4f}%；"
          f"p95 口径超标组：{[r['group'] for r in over]}；断言 {sum(c['ok'] for c in chk.items)}/{len(chk.items)}")
    # 把 analyze 断言并入 proof_result（若已存在）。
    pr_path = ART / "proof_result.json"
    if pr_path.exists():
        pr = load_json(pr_path)
        pr["analyze_checks"] = chk.items
        pr["all_checks_passed"] = pr.get("all_checks_passed", True) and chk.passed
        write_json(pr_path, pr)
    return summary


def write_comparison_csv(path: Path, rows: list[dict]) -> None:
    cols = ["group", "group_name", "view", "field_count", "n_requests",
            "gw_mean_bytes", "gw_p50_bytes", "gw_p95_bytes", "gw_max_bytes",
            "gw_total_bytes", "gw_gzip_mean_bytes", "gw_gzip_p95_bytes",
            "model_pred_mean_bytes", "reconcile_delta_mean", "reconcile_rel_dev_pct",
            "budget_bytes", "mean_vs_budget_dev_pct", "p95_vs_budget_dev_pct",
            "requests_over_budget", "over_budget_rate_pct",
            "size_share_of_full_pct", "count_share_of_40_pct", "share_gap_pp",
            "verdict_p95_rule", "verdict_mean_rule", "fields"]
    with path.open("w", encoding="utf-8-sig", newline="") as f:
        w = csv.DictWriter(f, fieldnames=cols, extrasaction="ignore")
        w.writeheader()
        for r in rows:
            rr = dict(r)
            rr["fields"] = "|".join(r["fields"])
            w.writerow(rr)


def write_comparison_md(path: Path, summary: dict, cat: dict) -> None:
    rows = summary["rows"]
    L = ["# 四组字段数响应大小 × 网关统计对账", "",
         f"- 网关日志：`artifacts/gateway_access.jsonl`（4 组 × 200 个订单 id = 800 条，全部 200）；"
         f"由真实 `api.App.Serve` 经中间件链回放，`body_bytes` 为序列化后响应体长度。",
         f"- 模型口径：按 Go 探针实测的**单字段平均条目长度**做加法模型 "
         f"`B_pred = 2 + (m−1) + Σ w_k`（JSON 长度对字段条目可加）。",
         f"- 预算标准：B={summary['budget_standard']['budget_bytes']} B；{summary['budget_standard']['rule']}",
         "",
         "## 1. 对账总表", "",
         "| 组 | 字段数 N | 集合(view) | 网关均值 B | p50 | p95 | max | 模型预测均值 | 对账相对偏差 | gzip 均值 | 占全量大小比 | 字段数占比 N/40 | 占比偏差(大小−数量, pp) |",
         "|---|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|"]
    for r in rows:
        L.append(f"| {r['group']} | **{r['field_count']}** | `{r['view']}` | "
                 f"{r['gw_mean_bytes']:.1f} | {r['gw_p50_bytes']:.0f} | {r['gw_p95_bytes']:.0f} | {r['gw_max_bytes']} | "
                 f"{r['model_pred_mean_bytes']:.1f} | {r['reconcile_rel_dev_pct']:+.4f}% | "
                 f"{r['gw_gzip_mean_bytes']:.1f} | {r['size_share_of_full_pct']:.1f}% | "
                 f"{r['count_share_of_40_pct']:.1f}% | **{r['share_gap_pp']:+.1f}** |")
    L += ["", f"对账结论：四组模型预测与网关统计的最大相对偏差为 "
               f"**{summary['reconcile_max_abs_rel_dev_pct']:.4f}%**（加法记账恒等式，偏差仅浮点/聚合舍入），"
               "说明网关统计、字段目录与大小模型三方一致，无截断、无压缩口径混淆。", "",
          "## 2. 预算合规与超标卡（题目要求：字段数、集合、占比偏差）", "",
          "| 组 | N | 均值 vs B | p95 vs B | 逐请求超标率 | p95 判定 | 均值判定 |",
          "|---|---:|---:|---:|---:|---|---|"]
    for r in rows:
        L.append(f"| {r['group']} | {r['field_count']} | {r['mean_vs_budget_dev_pct']:+.1f}% | "
                 f"{r['p95_vs_budget_dev_pct']:+.1f}% | {r['over_budget_rate_pct']:.1f}% "
                 f"({r['requests_over_budget']}/200) | **{r['verdict_p95_rule']}** | {r['verdict_mean_rule']} |")
    L.append("")
    for card in summary["over_standard_groups"]:
        L += [f"### 超标组：N = {card['field_count']} 字段", "",
              f"- **字段数**：N = {card['field_count']}（占 40 字段总量的 {card['field_count']/40*100:.0f}%）",
              f"- **字段集合**（{card['field_count']} 个，目录序）：", ""]
        for k, label in zip(card["set"], card["set_labels"]):
            L.append(f"  - `{k}`（{label}）")
        L += ["",
              f"- **预算占比偏差（p95 口径）**：网关 p95 = {card['gw_p95_bytes']:.0f} B，"
              f"预算 B = {card['budget_bytes']} B，p95 超预算 **{card['p95_deviation_pct']:+.1f}%**；"
              f"组均值 {card['gw_mean_bytes']:.1f} B，均值口径偏差 **{card['mean_deviation_pct']:+.1f}%**；"
              f"逐请求超标率 **{card['over_budget_request_rate_pct']:.1f}%**。"]
        L.append("")
    for r in rows:
        if r["verdict_p95_rule"] == "超标":
            reason = ("重型复合字段（items 明细数组、收货地址、头像/图片 URL）单位平均权重高，"
                      "字段数占比低估了流量占比。") if r["group"] == "G3_wide" else \
                     "全量组含全部 40 字段与重型 items，大小占比与字段数占比同为 100%。"
            L.append(f"- **结构占比偏差（{r['group']}）**：响应大小占 G4 全量 "
                     f"{r['size_share_of_full_pct']:.1f}%，字段数占比 "
                     f"{r['count_share_of_40_pct']:.1f}%，偏差 **{r['share_gap_pp']:+.1f} pp**；{reason}")
    L.append("")
    L += ["## 3. 字段权重分布（加法模型依据，按平均条目字节降序前 10）", "",
          "| 字段 | 类别 | 平均条目字节 | 最小~最大 |", "|---|---|---:|---|"]
    cat_index = {f["key"]: f for f in cat["fields"]}
    meas = load_json(ART / "go_measure.json")
    for w in sorted(meas["field_weights"], key=lambda x: -x["mean_entry_bytes"])[:10]:
        f = cat_index[w["key"]]
        L.append(f"| `{w['key']}`（{f['label']}） | {f['category']} | {w['mean_entry_bytes']:.1f} | "
                 f"{w['min_entry_bytes']}~{w['max_entry_bytes']} |")
    L.append("")
    path.write_text("\n".join(L), encoding="utf-8")


# ---------------------------------------------------------------------------
# 入口
# ---------------------------------------------------------------------------

def main(argv: list[str]) -> int:
    mode = argv[1] if len(argv) > 1 else "all"
    if mode in ("go", "all"):
        stage_go()
    if mode in ("proof", "all"):
        stage_proof()
    if mode in ("analyze", "all"):
        stage_analyze()
    if mode not in ("go", "proof", "analyze", "all"):
        print(f"unknown stage {mode!r}; want go|proof|analyze|all", file=sys.stderr)
        return 2
    print("done. artifacts:", ART)
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
