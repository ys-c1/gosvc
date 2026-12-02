#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
读取 cb_granularity_model.py 产出的 model_results.json，
生成双面板对比图 artifacts/circuit-granularity/granularity-impact-cost.png。

面板 A：四组粒度的熔断切断接口数（堆叠 = 真实传导 TP + 牵连 FP），
        虚线为故障记录真值 T=6。
面板 B：配置成本分组柱（熔断策略/键数 vs 接口×依赖矩阵格 I×D）。
两个面板各自单轴（不做双轴），配色使用 dataviz 校验通过的默认色板。
"""

from __future__ import annotations

import json
from pathlib import Path

import matplotlib

matplotlib.use("Agg")
import matplotlib.pyplot as plt
from matplotlib.patches import Patch

ROOT = Path(__file__).resolve().parent.parent
OUT = ROOT / "artifacts" / "circuit-granularity"
data = json.loads((OUT / "model_results.json").read_text(encoding="utf-8"))

# ---- dataviz 参考色板（light surface #fcfcfb，配色已经 validator 校验） ----
SURFACE = "#fcfcfb"
INK = "#0b0b0b"
INK2 = "#52514e"
MUTED = "#898781"
GRID = "#e1e0d9"
BASELINE = "#c3c2b7"
BLUE = "#2a78d6"      # categorical slot 1：真实传导 / 熔断策略数
ORANGE = "#eb6834"    # categorical slot 2：矩阵配置面
RED = "#d03b3b"       # status critical：牵连

plt.rcParams["font.family"] = "sans-serif"
plt.rcParams["font.sans-serif"] = ["Noto Sans CJK SC", "DejaVu Sans", "sans-serif"]
plt.rcParams["axes.unicode_minus"] = False
plt.rcParams["font.size"] = 10

recon = data["reconciliation"]
const = data["constants"]
T = const["truth_T"]
I = const["I"]
D = const["D"]

labels = [f"{r['gid']}\n{r['dimension']}" for r in recon]
x = list(range(len(recon)))
tp = [r["TP_matched"] for r in recon]          # 与故障记录一致的真实传导
fp = [r["FP_collateral"] for r in recon]       # 被牵连
cut = [r["K_cut_interfaces"] for r in recon]
keys = [r["key_space"] for r in recon]         # 熔断键/策略数
matrix = [r["matrix_cells"] for r in recon]    # 该方案必需的 I×D 绑定矩阵格

fig, (ax1, ax2) = plt.subplots(1, 2, figsize=(12.4, 5.4), facecolor=SURFACE)
fig.suptitle(
    f"熔断粒度：影响面核对与配置成本（事故 {data['incident']['id']}｜I={I} 个接口，D={D} 个依赖）",
    fontsize=15, color=INK, y=0.98,
)

# ============================ 面板 A：影响面核对 ============================
ax1.set_facecolor(SURFACE)
w = 0.62
b1 = ax1.bar(x, tp, width=w, color=BLUE, edgecolor=SURFACE, linewidth=1.4,
             label="真实传导（与故障记录一致 TP）", zorder=3)
b2 = ax1.bar(x, fp, width=w, bottom=tp, color=RED, edgecolor=SURFACE, linewidth=1.4,
             label="牵连接口（粗粒度放大 FP）", zorder=3)

# 故障记录真值参考线（T=6，与蓝色段顶齐平）；标注放在面板中部空白区
ax1.axhline(T, color=INK2, linestyle=(0, (5, 3)), linewidth=1.5, zorder=2)
ax1.plot([0.30, 0.40], [0.475, 0.475], transform=ax1.transAxes,
         color=INK2, linestyle=(0, (5, 3)), linewidth=1.5, clip_on=False)
ax1.text(0.415, 0.475, f"故障记录真实受影响 T={T}（占接口 {T/I:.0%}）",
         transform=ax1.transAxes, ha="left", va="center", fontsize=9.5, color=INK2)

# 段内标签
for i in x:
    if tp[i] > 0:
        ax1.text(i, tp[i] / 2, str(tp[i]), ha="center", va="center",
                 color="white", fontsize=11)
    if fp[i] > 0:
        ax1.text(i, tp[i] + fp[i] / 2, str(fp[i]), ha="center", va="center",
                 color="white", fontsize=13)
    ax1.text(i, cut[i] + 0.7, str(cut[i]), ha="center", va="bottom",
             fontsize=12, color=INK)

ax1.set_title("① 四组粒度的影响接口数 vs 故障记录", fontsize=12.5,
              color=INK, pad=12, loc="left")
ax1.set_ylabel("接口数（个）", color=INK2, fontsize=10.5)
ax1.set_xticks(x)
ax1.set_xticklabels(labels, color=INK)
ax1.set_ylim(0, 23)
ax1.set_xlim(-0.65, 3.65)
ax1.yaxis.grid(True, color=GRID, linewidth=0.9, zorder=0)
ax1.set_axisbelow(True)
for spine in ("top", "right"):
    ax1.spines[spine].set_visible(False)
for spine in ("left", "bottom"):
    ax1.spines[spine].set_color(BASELINE)
ax1.tick_params(colors=MUTED, length=0)
ax1.legend(loc="upper right", frameon=False, fontsize=9.2, labelcolor=INK2,
           handlelength=1.4, handleheight=1.0, borderaxespad=0.2)

# ============================ 面板 B：配置成本 ============================
ax2.set_facecolor(SURFACE)
gw = 0.36
ba = ax2.bar([i - gw / 2 for i in x], keys, width=gw, color=BLUE,
             edgecolor=SURFACE, linewidth=1.2, label="熔断键 / 策略数", zorder=3)
bb = ax2.bar([i + gw / 2 for i in x], matrix, width=gw, color=ORANGE,
             edgecolor=SURFACE, linewidth=1.2, label="接口×依赖绑定矩阵格 C=I×D", zorder=3)

for bars in (ba, bb):
    for rect in bars:
        h = rect.get_height()
        if h > 0:
            ax2.text(rect.get_x() + rect.get_width() / 2, h + 1.2, f"{int(h)}",
                     ha="center", va="bottom", fontsize=10.5, color=INK)
        else:
            ax2.text(rect.get_x() + rect.get_width() / 2, 1.2, "—",
                     ha="center", va="bottom", fontsize=9, color=MUTED)

# D×I 增长律标注
ax2.annotate("细化到依赖：\nC = D × I = 4 × 20 = 80",
             xy=(1 + gw / 2, 80), xytext=(2.05, 60),
             fontsize=9.5, color=INK2,
             arrowprops=dict(arrowstyle="->", color=MUTED, lw=1.2),
             bbox=dict(boxstyle="round,pad=0.35", fc=SURFACE, ec=BASELINE, lw=0.9))

ax2.set_title("② 配置成本随粒度细化增长（I=20, D=4）", fontsize=12.5,
              color=INK, pad=12, loc="left")
ax2.set_ylabel("配置项（个）", color=INK2, fontsize=10.5)
ax2.set_xticks(x)
ax2.set_xticklabels(labels, color=INK)
ax2.set_ylim(0, 96)
ax2.set_xlim(-0.65, 3.9)
ax2.yaxis.grid(True, color=GRID, linewidth=0.9, zorder=0)
ax2.set_axisbelow(True)
for spine in ("top", "right"):
    ax2.spines[spine].set_visible(False)
for spine in ("left", "bottom"):
    ax2.spines[spine].set_color(BASELINE)
ax2.tick_params(colors=MUTED, length=0)
ax2.legend(loc="upper left", frameon=False, fontsize=9.2, labelcolor=INK2,
           handlelength=1.4, handleheight=1.0, borderaxespad=0.2)

fig.text(0.5, 0.015,
         "数据来源：analysis/cb_granularity_model.py 确定性复算；故障记录见 artifacts/circuit-granularity/fault_records.csv",
         ha="center", fontsize=8.5, color=MUTED)

fig.subplots_adjust(left=0.06, right=0.985, top=0.88, bottom=0.16, wspace=0.24)
out_png = OUT / "granularity-impact-cost.png"
fig.savefig(out_png, dpi=170, facecolor=SURFACE)
print("written:", out_png)
