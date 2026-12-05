#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
make_charts.py — 从 artifacts/overload 的机器产物生成证据图表（matplotlib）。

配色取自 dataviz 参考面板中已通过 CVD/对比度校验的固定序槽位：
  核心/目录1 蓝 #2a78d6；重要/目录2 青 #1baf7a；非核心 橙 #eb6834；
  故障/不分级 临界红 #e34948；受保护/分级 良好绿 #008300。
运行：python3 analysis/make_charts.py --dir artifacts/overload
"""

import argparse
import json
import os

import matplotlib
matplotlib.use("Agg")
import matplotlib.pyplot as plt
from matplotlib.patches import Patch
import numpy as np

# ---- 设计令牌（light surface，dataviz 参考 palette） ----
INK = "#0b0b0b"
MUTED = "#52514e"
GRID = "#e7e6e0"
SURFACE = "#ffffff"
BLUE = "#2a78d6"      # categorical slot 1（核心 / N6）
ORANGE = "#eb6834"    # slot 2（非核心）
AQUA = "#1baf7a"      # slot 3（重要 / N20）
RED = "#e34948"       # status critical（故障 / flat）
GREEN = "#008300"     # status good（保护 / tiered）
GRAY = "#c9c8c1"
SHED = "#eb6834"
RETAIN = "#eceae4"

TIER_COLOR = {"core": BLUE, "important": AQUA, "noncore": ORANGE}
TIER_CN = {"core": "核心", "important": "重要", "noncore": "非核心"}
CAT_CN = {"n6": "N=6 能力域", "n20": "N=20 能力域"}
LEVELS = [1.0, 1.5, 2.0, 3.0]
LEVEL_TICKS = ["1×", "1.5×", "2×", "3×"]


def setup_style():
    plt.rcParams.update({
        "font.family": "sans-serif",
        "font.sans-serif": ["Noto Sans CJK SC", "Noto Sans CJK JP", "WenQuanYi Zen Hei", "DejaVu Sans"],
        "axes.unicode_minus": False,
        "figure.dpi": 150,
        "savefig.dpi": 150,
        "figure.facecolor": SURFACE,
        "savefig.facecolor": SURFACE,
        "axes.facecolor": SURFACE,
        "axes.edgecolor": GRAY,
        "axes.linewidth": 0.8,
        "axes.grid": True,
        "grid.color": GRID,
        "grid.linewidth": 0.7,
        "axes.axisbelow": True,
        "axes.spines.top": False,
        "axes.spines.right": False,
        "text.color": INK,
        "axes.labelcolor": INK,
        "xtick.color": MUTED,
        "ytick.color": MUTED,
        "font.size": 10,
        "axes.titlesize": 12,
        "axes.titleweight": "bold",
        "legend.frameon": False,
        "legend.fontsize": 9,
    })


def load(d):
    def j(name):
        with open(os.path.join(d, name), encoding="utf-8") as f:
            return json.load(f)
    mon = []
    with open(os.path.join(d, "monitoring.jsonl"), encoding="utf-8") as f:
        for line in f:
            if line.strip():
                mon.append(json.loads(line))
    dbsec = []
    with open(os.path.join(d, "db-monitoring.jsonl"), encoding="utf-8") as f:
        for line in f:
            if line.strip():
                dbsec.append(json.loads(line))
    ladder = []
    lp = os.path.join(d, "ladder-events.jsonl")
    if os.path.exists(lp):
        with open(lp, encoding="utf-8") as f:
            for line in f:
                if line.strip():
                    ladder.append(json.loads(line))
    return j("catalog.json"), j("summary.json"), j("findings.json"), mon, dbsec, ladder


def save(fig, outdir, name):
    path = os.path.join(outdir, "figures", name)
    fig.savefig(path, bbox_inches="tight")
    plt.close(fig)
    return path


def tier_steady_from_mon(mon, sid, min_sec=2):
    agg = {t: {"off": 0, "bad": 0} for t in TIER_COLOR}
    for r in mon:
        if r["scenario"] != sid or r["t_sec"] < min_sec:
            continue
        t = r["tier"]
        if t not in agg:
            continue
        agg[t]["off"] += r["offered"]
        agg[t]["bad"] += r["err_pool_timeout"] + r["err_db_collapse"] + r["shed_degraded"] + r["rate_limited"]
    return {t: (1 - v["bad"] / v["off"] if v["off"] else 0.0) for t, v in agg.items()}


def fig1_four_levels(findings, outdir):
    fig, axes = plt.subplots(1, 2, figsize=(11.5, 4.2), sharey=True)
    for ax, ckey in zip(axes, ("n6", "n20")):
        grid = [g for g in findings["grid"] if g["catalog"] == ckey]
        def series(mode, key):
            rows = sorted([g for g in grid if g["mode"] == mode], key=lambda g: g["level"])
            return [g["level"] for g in rows], [100 * g[key] for g in rows]
        xf, yf = series("flat", "err_rate")
        xt, yt = series("tiered", "err_rate")
        ax.plot(xf, yf, color=RED, lw=2.4, marker="o", ms=7, mfc=SURFACE, mec=RED, mew=2,
                label="不分级 flat：共享池 FIFO")
        ax.plot(xt, yt, color=BLUE, lw=2.4, marker="s", ms=7, mfc=SURFACE, mec=BLUE, mew=2,
                label="分级 tiered：限流+降级集+优先级")
        for x, y in zip(xf, yf):
            if y > 5:
                ax.annotate(f"{y:.1f}%", (x, y), textcoords="offset points", xytext=(0, 9),
                            ha="center", fontsize=9, color=RED, fontweight="bold")
        ax.annotate(f"{yt[-1]:.2f}%", (xt[-1], yt[-1]), textcoords="offset points",
                    xytext=(0, 10), ha="center", fontsize=9, color=BLUE, fontweight="bold")
        ax.set_title(CAT_CN[ckey])
        ax.set_xlabel("过载倍数（相对标称容量）")
        ax.set_xticks(LEVELS)
        ax.set_xticklabels(LEVEL_TICKS)
        ax.set_ylim(-4, 100)
        ax.axhline(0, color=INK, lw=0.8)
        ax.legend(loc="upper left")
    axes[0].set_ylabel("总 5xx 错误率（%）")
    fig.suptitle("四组过载程度错误率：不分级在 2× 前后断崖，分级全程近零（监控↔引擎偏差 0pp）",
                 fontsize=13, fontweight="bold", color=INK, y=1.02)
    fig.tight_layout()
    return save(fig, outdir, "fig1-four-level-errors.png")


def fig2_core_drag_sweep(findings, outdir):
    fig, ax = plt.subplots(figsize=(9.2, 4.6))
    breach = {}
    for ckey, color, marker in (("n6", BLUE, "o"), ("n20", AQUA, "D")):
        rows = [r for r in findings["sweep"] if r["catalog"] == ckey]
        rows.sort(key=lambda r: r["level"])
        xs = [r["level"] for r in rows]
        ys = [100 * r["core_err_rate"] for r in rows]
        ax.plot(xs, ys, color=color, lw=2.4, marker=marker, ms=7, mfc=SURFACE, mec=color, mew=2,
                label=f"{CAT_CN[ckey]} 核心域错误率")
        cd = findings["core_drag"][ckey]
        b = cd["breach_1pct_level"]
        breach[ckey] = b
        ax.axvline(b, color=color, ls="--", lw=1.4, alpha=0.8)
        # 越限档位标签放在虚线顶端并纵向错开，避免两个目录的标签互相碰撞
        ax.text(b, 98 if ckey == "n6" else 91, f"{ckey} 越限 {b:g}×", color=color,
                fontsize=9.5, fontweight="bold", ha="center", va="top")
    ax.set_xlabel("过载倍数（细扫 9 档）")
    ax.set_ylabel("核心 tier 5xx 错误率（%）")
    ax.set_ylim(-4, 100)
    ax.set_xticks([1.0, 1.25, 1.5, 1.75, 2.0, 2.25, 2.5, 3.0, 3.5])
    ax.set_xticklabels(["1", "1.25", "1.5", "1.75", "2", "2.25", "2.5", "3", "3.5"], rotation=45)
    ax.legend(loc="center right")
    ax.set_title("核心被拖垮的程度：DB 崩塌引发断崖（N=6 在 1.75×，N=20 在 2.0×）", fontweight="bold")
    fig.tight_layout()
    return save(fig, outdir, "fig2-core-drag-sweep.png")


def fig3_flat_uniformity(catalog_doc, summary, outdir):
    fig, axes = plt.subplots(2, 1, figsize=(11.5, 7.6))
    for ax, ckey in zip(axes, ("n6", "n20")):
        res = summary["results"][f"{ckey}-flat-L3"]
        catdoc = next(c for c in catalog_doc["catalogs"] if c["key"] == ckey)
        cat = {d["id"]: d for d in catdoc["domains"]}
        doms = res["domains"]
        ids = [d["id"] for d in doms]
        ys = [100 * d["err_rate"] for d in doms]
        colors = [TIER_COLOR[d["tier"]] for d in doms]
        bars = ax.bar(range(len(ids)), ys, color=colors, width=0.72, edgecolor=SURFACE, linewidth=1.2)
        overall = 100 * sum(d["err_5xx"] for d in doms) / sum(d["offered"] for d in doms)
        ax.axhline(overall, color=RED, ls="--", lw=1.6)
        ax.text(len(ids) - 0.4, overall + 1.2, f"整体 {overall:.1f}%", color=RED, fontsize=9,
                ha="right", fontweight="bold")
        spread = max(ys) - min(ys)
        ax.set_title(f"{CAT_CN[ckey]} · 不分级 3×：{len(ids)} 个能力域错误率齐平（极差 {spread:.1f}pp），与重要性无关",
                     fontweight="bold")
        ax.set_ylabel("单域 5xx 错误率（%）")
        ax.set_ylim(0, 100)
        ax.set_xticks(range(len(ids)))
        if ckey == "n6":
            ax.set_xticklabels([f"{idx+1}.{cat[did]['name']}" for idx, did in enumerate(ids)], rotation=0, fontsize=9)
        else:
            ax.set_xticklabels(ids, rotation=90, fontsize=7)
        for i, (b, y) in enumerate(zip(bars, ys)):
            if ckey == "n6" or i % 2 == 0:
                ax.annotate(f"{y:.0f}", (b.get_x() + b.get_width() / 2, y),
                            textcoords="offset points", xytext=(0, 2), ha="center", fontsize=7.5, color=MUTED)
    handles = [Patch(facecolor=TIER_COLOR[t], label=TIER_CN[t]) for t in ("core", "important", "noncore")]
    fig.legend(handles=handles, loc="lower center", ncol=3, bbox_to_anchor=(0.5, 0.005),
               fontsize=10, columnspacing=2.2)
    fig.suptitle("证明一：不分级时所有接口一起垮——失败率由共享 DB 争用决定，不随核心/非核心分层",
                 fontsize=13, fontweight="bold", y=0.995)
    fig.tight_layout(rect=(0, 0.05, 1, 0.96))
    return save(fig, outdir, "fig3-flat-uniformity.png")


def fig4_degradation_set(catalog_doc, findings, outdir):
    fig, axes = plt.subplots(2, 1, figsize=(12, 6.6))
    level_keys = ["1", "1.5", "2", "3"]
    for ax, ckey in zip(axes, ("n6", "n20")):
        cat = next(c for c in catalog_doc["catalogs"] if c["key"] == ckey)
        doms = cat["domains"]
        n = len(doms)
        matrix = np.zeros((4, n))
        for row, lk in enumerate(level_keys):
            shed = set(findings["plans"][ckey]["set_by_level"][lk])
            for j, d in enumerate(doms):
                matrix[row, j] = 1 if d["id"] in shed else 0
        ax.imshow(matrix, cmap=matplotlib.colors.ListedColormap([RETAIN, SHED]),
                  aspect="auto", vmin=0, vmax=1, interpolation="nearest")
        for row, lk in enumerate(level_keys):
            k = findings["plans"][ckey]["k_by_level"][lk]
            ax.text(n + 0.15, row, f"k={k}", va="center", ha="left", fontsize=10,
                    color=RED if k else MUTED, fontweight="bold")
        ax.set_yticks(range(4))
        ax.set_yticklabels([f"{lk}×" for lk in level_keys])
        ax.set_xticks(range(n))
        if ckey == "n6":
            ax.set_xticklabels([d["name"] for d in doms], fontsize=9)
        else:
            ax.set_xticklabels([d["id"][1:] for d in doms], fontsize=7.5, rotation=90)
        for j, d in enumerate(doms):
            ax.get_xticklabels()[j].set_color(TIER_COLOR[d["tier"]])
        ax.set_xlim(-0.5, n + 1.6)
        ax.set_title(f"D_{n} 降级顺序集合（|D_{n}| = 可独立降级能力域数 {n}）；橙格=该过载档激活摘除的前缀 S_L",
                     fontweight="bold", fontsize=11)
        ax.grid(False)
    handles = [Patch(facecolor=SHED, label="激活摘除（503 降级前缀 S_L）"),
               Patch(facecolor=RETAIN, edgecolor=GRAY, label="保留服务")]
    fig.legend(handles=handles, loc="lower center", ncol=2, bbox_to_anchor=(0.5, 0.045),
               fontsize=10, columnspacing=2.4)
    fig.text(0.5, 0.012, "列名颜色：蓝=核心域 · 青=重要域 · 橙=非核心域（与图3/图5 tier 配色一致）",
             ha="center", fontsize=9, color=MUTED)
    fig.tight_layout(rect=(0, 0.09, 1, 1))
    return save(fig, outdir, "fig4-degradation-set.png")


def fig5_protection_cost(mon, outdir):
    fig, axes = plt.subplots(1, 2, figsize=(11.5, 4.6), sharey=True)
    tiers = ["core", "important", "noncore"]
    x = np.arange(3)
    w = 0.36
    for ax, ckey in zip(axes, ("n6", "n20")):
        flat = tier_steady_from_mon(mon, f"{ckey}-flat-L3")
        tiered = tier_steady_from_mon(mon, f"{ckey}-tiered-L3")
        bf = ax.bar(x - w / 2, [100 * flat[t] for t in tiers], w, color=RED,
                    edgecolor=SURFACE, linewidth=1.2, label="不分级 flat（稳态）")
        bt = ax.bar(x + w / 2, [100 * tiered[t] for t in tiers], w, color=GREEN,
                    edgecolor=SURFACE, linewidth=1.2, label="分级 tiered（稳态 t≥2s）")
        for bars in (bf, bt):
            for b in bars:
                h = b.get_height()
                ax.annotate(f"{h:.0f}%", (b.get_x() + b.get_width() / 2, max(h, 1.5)),
                            textcoords="offset points", xytext=(0, 2), ha="center", fontsize=9,
                            color=INK, fontweight="bold")
        ax.set_xticks(x)
        ax.set_xticklabels([TIER_CN[t] for t in tiers])
        ax.set_ylim(0, 112)
        ax.set_title(f"{CAT_CN[ckey]} · 3× 过载")
        ax.legend(loc="upper right")
        if ckey == "n6":
            ax.set_ylabel("稳态可用性（%）")
        ax.annotate("代价：非核心整体不可用\n（全部域被摘除）", xy=(2 + w / 2, 2), xytext=(1.15, 38),
                    fontsize=9, color=ORANGE, fontweight="bold",
                    arrowprops=dict(arrowstyle="->", color=ORANGE, lw=1.4))
        ax.annotate("核心 100% 保住", xy=(0 + w / 2, 100), xytext=(0 + w / 2, 107),
                    ha="center", fontsize=10, color=GREEN, fontweight="bold")
    fig.suptitle("证明二：按级限流+降级集保住核心（100% 可用），代价是非核心功能整体不可用（0%）",
                 fontsize=13, fontweight="bold", y=1.02)
    fig.tight_layout()
    return save(fig, outdir, "fig5-protection-cost.png")


def fig6_collapse_timeline(dbsec, ladder, summary, outdir):
    fig, axes = plt.subplots(2, 1, figsize=(11, 6.4), sharex=True)
    for ax, sid, color, title in (
        (axes[0], "n6-flat-L3", RED, "不分级 n6-flat-L3：共享 DB 在第 1 秒崩塌并持续"),
        (axes[1], "n6-tiered-L3", BLUE, "分级 n6-tiered-L3：降级梯在 0.2–0.6s 摘满前缀，DB 全程未崩塌"),
    ):
        rows = [r for r in dbsec if r["scenario"] == sid]
        rows.sort(key=lambda r: r["t_sec"])
        secs = [r["t_sec"] for r in rows]
        qmax = [r["db_queued_max"] for r in rows]
        ax.bar(secs, qmax, width=0.7, color=color, alpha=0.35, edgecolor=color, linewidth=0.8,
               label="秒内排队峰值（连接等待队列）")
        ax.plot(secs, qmax, color=color, lw=1.8, marker="o", ms=4)
        res = summary["results"][sid]
        qcrit = res["db"]["first_queue_crit_ms"] / 1000.0
        coll = res["db"]["first_collapse_ms"] / 1000.0 if res["db"]["first_collapse_ms"] > 0 else None
        ax.axhline(160, color=MUTED, ls=":", lw=1.3)
        ax.text(20.2, 160, "崩塌排队阈值 160", color=MUTED, fontsize=8, va="center", ha="left")
        if coll is not None:
            ax.axvspan(coll, 20.9, color=RED, alpha=0.07)
            ax.axvline(coll, color=RED, ls="--", lw=1.6)
            ax.annotate(f"DB 崩塌 t={coll:.0f}s", (coll, ax.get_ylim()[1] * 0.92),
                        xytext=(coll + 0.3, ax.get_ylim()[1] * 0.92), color=RED, fontsize=9, fontweight="bold")
        else:
            traces = [e for e in ladder if e["scenario"] == sid and e["event"] == "raise"]
            for e in traces[:4]:
                t = e["t_ms"] / 1000.0
                ax.axvline(t, color=GREEN, ls="--", lw=1.2, alpha=0.8)
            if traces:
                ax.annotate(f"降级摘域 k→{res['final_k']}（绿色虚线为升档时刻）",
                            (traces[-1]["t_ms"] / 1000.0, max(qmax) * 0.9),
                            xytext=(traces[-1]["t_ms"] / 1000.0 + 0.4, max(qmax) * 0.95),
                            color=GREEN, fontsize=9, fontweight="bold")
        ax.set_ylabel("DB 排队长度（请求数）")
        ax.set_title(title, fontweight="bold", fontsize=11)
        ax.legend(loc="upper right", frameon=True, framealpha=0.92, edgecolor="none")
    axes[1].set_xlabel("仿真时间（秒）")
    axes[1].set_xlim(-0.6, 21.6)
    qcrit_ms = summary["results"]["n6-flat-L3"]["db"]["first_queue_crit_ms"]
    fig.suptitle(f"证明一的时序证据：最先越过阈值的是共享下游 DB（队列临界 {qcrit_ms:.0f}ms），接口错误是其后果",
                 fontsize=13, fontweight="bold", y=0.995)
    fig.tight_layout(rect=(0, 0, 1, 0.97))
    return save(fig, outdir, "fig6-collapse-timeline.png")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--dir", default="artifacts/overload")
    args = ap.parse_args()
    outdir = args.dir
    os.makedirs(os.path.join(outdir, "figures"), exist_ok=True)
    setup_style()
    catalog_doc, summary, findings, mon, dbsec, ladder = load(outdir)
    paths = [
        fig1_four_levels(findings, outdir),
        fig2_core_drag_sweep(findings, outdir),
        fig3_flat_uniformity(catalog_doc, summary, outdir),
        fig4_degradation_set(catalog_doc, findings, outdir),
        fig5_protection_cost(mon, outdir),
        fig6_collapse_timeline(dbsec, ladder, summary, outdir),
    ]
    for p in paths:
        print("wrote", p)


if __name__ == "__main__":
    main()
