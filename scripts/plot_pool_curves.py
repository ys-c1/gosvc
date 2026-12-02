#!/usr/bin/env python3
"""plot_pool_curves.py — 读取 cmd/connlab 产出的 artifacts/data，
按 dataviz 规范画四张图到 artifacts/charts：

  fig1-hold-proof-timeline.png  持连时间恒等式的时间轴证明（现状 vs 移出 M）
  fig2-four-groups-curves.png   四组远程耗时各自的占用连接监控曲线（2x2 小多联）
  fig3-reconciliation.png       Little 理论需求 vs 监控平台均值对账哑铃图
  fig4-architecture-curves.png  三种事务边界架构的 busy / queue 监控曲线

数字全部来自 Go 仿真产物，脚本只做绘制，不重新计算业务数字。
运行：python3 -I scripts/plot_pool_curves.py --data artifacts/data --out artifacts/charts
"""
from __future__ import annotations

import argparse
import csv
import json
from pathlib import Path

import matplotlib

matplotlib.use("Agg")
import matplotlib.font_manager as fm
import matplotlib.pyplot as plt
from matplotlib.lines import Line2D
from matplotlib.patches import Patch

# ---- 设计令牌（dataviz 参考调色板，light surface #fcfcfb）----
SURFACE = "#fcfcfb"
PAGE = "#f9f9f7"
INK = "#0b0b0b"
INK2 = "#52514e"
MUTED = "#898781"
GRID = "#e1e0d9"
BASELINE = "#c3c2b7"
POOL_LINE = "#52514e"
WATER = "#c98500"
CRITICAL = "#d03b3b"
SQL_GRAY = "#c3c2b7"
SQL_EDGE = "#898781"
HOLD_FILL = "#cde2fb"
HOLD_EDGE = "#2a78d6"

# 四组固定分类色（调色板 slot 1-4 顺序，校验通过）：G1 蓝 / G2 橙 / G3 青 / G4 黄
GROUP_COLOR = {
    "G1": "#2a78d6",
    "G2": "#eb6834",
    "G3": "#1baf7a",
    "G4": "#eda100",
}
GROUP_EDGE = {"G4": "#c98500", "G3": "#128a63"}  # 浅色色块的描边加深
ARCH_COLOR = {
    "in_tx_all": "#2a78d6",
    "move_readonly_set": "#1baf7a",
    "saga_compensable_writes": "#6250d6",
}
ARCH_STYLE = {
    "in_tx_all": "-",
    "move_readonly_set": (0, (5, 3)),
    "saga_compensable_writes": (0, (6, 2, 1.5, 2)),
}
ARCH_SHORT = {
    "in_tx_all": "现状·全部在事务内 (持连1412ms)",
    "move_readonly_set": "移出 M={G1,G2} (持连562ms)",
    "saga_compensable_writes": "再移出可补偿写G3 (持连362ms)",
}

FONT_CANDIDATES = [
    "/home/ys/.local/share/fonts/NotoSansCJKsc-Regular.ttf",
    "/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc",
    "/usr/share/fonts/truetype/noto/NotoSansCJK-Regular.ttc",
]


def setup_style() -> None:
    for fp in FONT_CANDIDATES:
        if Path(fp).exists():
            try:
                fm.fontManager.addfont(fp)
            except Exception:
                pass
    plt.rcParams.update(
        {
            "font.family": ["Noto Sans CJK SC", "DejaVu Sans"],
            "axes.unicode_minus": False,
            "figure.facecolor": SURFACE,
            "axes.facecolor": SURFACE,
            "savefig.facecolor": SURFACE,
            "axes.edgecolor": BASELINE,
            "axes.labelcolor": INK2,
            "text.color": INK,
            "xtick.color": INK2,
            "ytick.color": INK2,
            "axes.titlecolor": INK,
            "grid.color": GRID,
            "grid.linewidth": 0.8,
            "font.size": 10,
            "axes.titlesize": 12.5,
            "axes.titleweight": "bold",
        }
    )


def style_ax(ax) -> None:
    ax.grid(True, axis="y", zorder=0)
    ax.grid(True, axis="x", color=GRID, linewidth=0.6, zorder=0)
    ax.spines["top"].set_visible(False)
    ax.spines["right"].set_visible(False)
    ax.spines["left"].set_color(BASELINE)
    ax.spines["bottom"].set_color(BASELINE)
    ax.tick_params(length=3, colors=INK2)


def ms(seg: dict, key: str) -> float:
    return seg[key] / 1_000_000.0


def load_csv(path: Path) -> list[dict]:
    with path.open(newline="", encoding="utf-8") as f:
        return list(csv.DictReader(f))


def draw_segments(ax, segs: list[dict], y: float, h: float, x0_shift: float = 0.0,
                  label: bool = True, fs: int = 8) -> None:
    """在 y 行上画顺序分段；远程段按组着色，SQL 段灰色。"""
    for s in segs:
        start = ms(s, "start_ns") + x0_shift
        end = ms(s, "end_ns") + x0_shift
        dur = end - start
        kind = s.get("kind")
        group = s.get("group") or ""
        if kind == "remote" and group in GROUP_COLOR:
            color = GROUP_COLOR[group]
            edge = GROUP_EDGE.get(group, "white")
            text_color = "#ffffff" if group != "G4" else INK
        else:
            color = SQL_GRAY
            edge = SQL_EDGE
            text_color = INK2
        ax.broken_barh([(start, dur)], (y - h / 2, h),
                       facecolors=color, edgecolors=edge, linewidth=0.8, zorder=3)
        if label and dur >= 28:  # 太窄的段不塞文字，靠标题/图例
            txt = f"{dur:.0f}" if kind == "remote" else f"{dur:.0f}"
            ax.text(start + dur / 2, y, txt, ha="center", va="center",
                    fontsize=fs, color=text_color, zorder=4, fontweight="bold")


# ---------------------------------------------------------------- Fig 1
def fig_timeline(data: dict, out: Path) -> None:
    proof = data["proof"]
    canon = proof["canonical_segments"]
    moved_pre = proof["moved_pre_remote_segments"]
    moved_conn = proof["moved_conn_segments"]
    pre_ms = proof["moved_pre_remote_outside_conn_ms"]

    fig, (ax1, ax2) = plt.subplots(
        2, 1, figsize=(11.5, 5.8), dpi=150,
        gridspec_kw={"height_ratios": [1.0, 1.15]},
    )
    xmax = proof["canonical_hold_ms"] + 60

    # ---- 上：现状：连接条为底，事务分段嵌在其中 ----
    ax1.barh([0.0], [proof["canonical_hold_ms"]], height=0.56, left=0,
              color=HOLD_FILL, edgecolor=HOLD_EDGE, linewidth=1.6, zorder=1)
    draw_segments(ax1, canon, y=0.0, h=0.32, label=True, fs=8.5)
    ax1.text(proof["canonical_hold_ms"] + 8, 0.0,
             f"连接持有 T_hold = {proof['canonical_hold_ms']}ms\n= 本地SQL 12ms + 远程 1400ms",
             va="center", ha="left", fontsize=9.5, color=HOLD_EDGE, fontweight="bold")
    ax1.set_title("① 现状：四个远程调用全部在事务内 —— 连接在整个远程等待期间被占用（远程占 99.15%）",
                  loc="left", pad=10)
    ax1.set_xlim(-10, xmax + 250)
    ax1.set_ylim(-0.55, 0.75)
    ax1.set_yticks([0.0])
    ax1.set_yticklabels(["现状事务"], fontsize=10)
    ax1.set_xlabel("虚拟时间 (ms)", fontsize=9)
    style_ax(ax1)
    ax1.grid(axis="y", visible=False)

    # ---- 下：移出 M 后（连续墙钟：先事务外远程，再短事务持连接）----
    pre_ms = proof["moved_pre_remote_outside_conn_ms"]
    conn_hold = proof["moved_conn_hold_ms"]
    # 上行：事务外 M 远程 [0, pre_ms]，无连接条
    draw_segments(ax2, moved_pre, y=1.05, h=0.42, label=True, fs=8.5)
    ax2.text(pre_ms / 2, 1.38, "事务外执行 M={G1,G2}：不借用 DB 连接（850ms）",
             ha="center", va="bottom", fontsize=9.5, color=INK2, fontweight="bold")
    # 下行：短事务连接条从 pre_ms 平移，分段嵌在条内
    ax2.barh([0.0], [conn_hold], height=0.56, left=pre_ms,
             color=HOLD_FILL, edgecolor=HOLD_EDGE, linewidth=1.6, zorder=1)
    draw_segments(ax2, moved_conn, y=0.0, h=0.32, x0_shift=pre_ms, label=True, fs=8.5)
    ax2.text(pre_ms + conn_hold + 8, 0.0,
             f"连接持有仅 {conn_hold}ms\n（每请求释放 "
             f"{proof['conn_hold_reduction_ms']}ms）",
             va="center", ha="left", fontsize=9.5, color=HOLD_EDGE, fontweight="bold")
    ax2.axvline(pre_ms, color=CRITICAL, linestyle="--", linewidth=1.2, zorder=2)
    ax2.text(pre_ms, 1.62, "M 组移出事务的边界", color=CRITICAL, fontsize=9,
             ha="center", va="bottom", fontweight="bold")
    ax2.set_title("② 把 M（只读且可补偿：G1 50ms + G2 800ms）移出事务 —— 总墙钟不变，连接占用窗口缩短 850ms",
                  loc="left", pad=10)
    ax2.set_xlim(-10, xmax + 250)
    ax2.set_ylim(-0.6, 1.85)
    ax2.set_yticks([1.05, 0.0])
    ax2.set_yticklabels(["事务外远程", "短事务(持连接)"], fontsize=9.5)
    ax2.set_xlabel("虚拟墙钟时间 (ms)：两段先后执行；蓝色轨道才是连接被借出的区间", fontsize=9)
    style_ax(ax2)
    ax2.grid(axis="y", visible=False)

    # 颜色图例（调用 -> 耗时）
    handles = []
    for g in data["catalog"]:
        handles.append(Patch(facecolor=GROUP_COLOR[g["group"]],
                             edgecolor=GROUP_EDGE.get(g["group"], "white"),
                             label=f'{g["group"]} {g["call"]} {g["duration_ms"]}ms'
                                   f'{" · ∈M" if g["in_move_set"] else ""}'))
    handles.append(Patch(facecolor=SQL_GRAY, edgecolor=SQL_EDGE, label="本地 SQL/提交 合计 12ms"))
    fig.legend(handles=handles, loc="lower center", ncol=3, frameon=False,
               fontsize=8.6, bbox_to_anchor=(0.5, -0.02))
    fig.tight_layout(rect=(0, 0.06, 1, 1))
    fig.savefig(out / "fig1-hold-proof-timeline.png", bbox_inches="tight")
    plt.close(fig)


# ---------------------------------------------------------------- Fig 2
def fig_four_groups(curves: dict[str, list[dict]], data: dict, out: Path) -> None:
    catalog = {g["group"]: g for g in data["catalog"]}
    plateau = {g["group"]: g["sim_plateau_busy_avg"] for g in data["groups"]}
    halo = dict(facecolor=SURFACE, edgecolor="none", pad=1.4)
    fig, axes = plt.subplots(2, 2, figsize=(12, 7.6), dpi=150, sharex=True, sharey=True)
    axes = axes.flatten()
    for ax, gid in zip(axes, ["G1", "G2", "G3", "G4"]):
        rows = curves[gid]
        t = [float(r["t_s"]) / 60.0 for r in rows]
        avg = [float(r["busy_avg"]) for r in rows]
        little = [float(r["little_busy"]) for r in rows]
        color = GROUP_COLOR[gid]
        ax.axvspan(10, 20, color=PAGE, zorder=0)  # 峰值平台 600-1200s
        ax.axhline(20, color=MUTED, linestyle=":", linewidth=1.6, zorder=1)
        ax.axhline(16, color=WATER, linestyle="--", linewidth=1.3, zorder=1)
        ax.plot(t, little, color=INK2, linestyle=(0, (4, 3)), linewidth=1.4, zorder=2)
        ax.plot(t, avg, color=color, linewidth=2.2, zorder=3)
        g = catalog[gid]
        ax.set_title(f'{gid}  {g["call"]}（{g["zh"]}）· 远程耗时 {g["duration_ms"]}ms'
                     f'{"  ·  ∈M" if g["in_move_set"] else ""}', loc="left", fontsize=11)
        style_ax(ax)
        ax.set_ylim(0, 26)
        ax.set_yticks([0, 5, 10, 15, 20, 25])
        ax.set_xlim(0, 30)
        pavg = plateau[gid]
        if gid == "G2":
            ax.annotate("池上限 20：监控曲线贴顶；Little 需求 24 越线，差额转为排队",
                        xy=(14.5, 22.2), xytext=(0.4, 25.1),
                        fontsize=8.8, color=CRITICAL, fontweight="bold", va="center",
                        bbox=dict(facecolor=SURFACE, edgecolor="none", pad=2.2),
                        arrowprops=dict(arrowstyle="-", color=CRITICAL, lw=1))
            ax.text(19.3, 20.9, f"平台均值 {pavg:.1f}（封顶）", color=CRITICAL,
                    fontsize=9.5, fontweight="bold", va="center", bbox=halo, zorder=6)
        else:
            ax.text(19.3, pavg + 0.55, f"平台均值 {pavg:.2f}", color=color,
                    fontsize=9.5, fontweight="bold", va="bottom", bbox=halo, zorder=6)
        if gid in ("G1", "G3"):
            ax.text(0.4, 16.7, "80%水位=16", color=WATER, fontsize=8)
    for ax in axes[2:]:
        ax.set_xlabel("晚高峰时间 (min)，灰带=λ=30 req/s 峰值平台", fontsize=9.5)
    for ax in axes[[0, 2]]:
        ax.set_ylabel("占用连接数", fontsize=10)
    legend_handles = [
        Line2D([], [], color=INK, lw=2.2, label="监控曲线：桶内平均占用（颜色=本组）"),
        Line2D([], [], color=INK2, ls=(0, (4, 3)), lw=1.4, label="Little 模型预测 N=λ·d"),
        Line2D([], [], color=MUTED, ls=":", lw=1.6, label="池上限 P=20"),
        Line2D([], [], color=WATER, ls="--", lw=1.3, label="80% 告警水位=16"),
    ]
    fig.legend(handles=legend_handles, loc="upper center", ncol=4, frameon=False,
               fontsize=9, bbox_to_anchor=(0.5, 1.02))
    fig.suptitle("四组远程耗时的占用连接数 vs 晚高峰监控曲线（池大小 20，峰值 λ=30 req/s，种子 20261203）",
                 fontsize=13.5, fontweight="bold", y=1.075)
    fig.tight_layout(rect=(0, 0, 1, 0.97))
    fig.savefig(out / "fig2-four-groups-curves.png", bbox_inches="tight")
    plt.close(fig)


# ---------------------------------------------------------------- Fig 3
def fig_reconciliation(data: dict, out: Path) -> None:
    groups = data["groups"]
    fig, ax = plt.subplots(figsize=(11.5, 5.6), dpi=150)
    ypos = {g["group"]: 3 - i for i, g in enumerate(groups)}  # G1 在上
    ax.axvline(20, color=POOL_LINE, linewidth=1.7, zorder=1)
    ax.axvline(16, color=WATER, linestyle="--", linewidth=1.4, zorder=1)
    ax.text(20, 3.62, "池上限 P=20", ha="center", color=POOL_LINE, fontsize=9.5, fontweight="bold")
    ax.text(16, -0.72, "80% 水位=16", ha="center", color=WATER, fontsize=9)

    for g in groups:
        y = ypos[g["group"]]
        little = g["little_peak_busy"]
        mon = g["sim_plateau_busy_avg"]
        color = GROUP_COLOR[g["group"]]
        ax.plot([mon, little], [y, y], color=BASELINE, linewidth=2.2, zorder=2)
        ax.scatter([little], [y], marker="s", s=52, color=INK, zorder=4, label="_nolegend_")
        ax.scatter([mon], [y], marker="o", s=110, facecolor=color,
                   edgecolor="white", linewidth=1.6, zorder=5)
        ax.text(little + 0.35, y + 0.16, f"Little {little:.2f}", fontsize=9.5,
                color=INK, fontweight="bold", va="bottom")
        if mon < 3:
            ax.text(mon + 0.25, y - 0.24, f"监控 {mon:.2f}", fontsize=9.5,
                    color=color if g["group"] != "G4" else "#a97400",
                    fontweight="bold", ha="left", va="top")
        else:
            ax.text(mon - 0.35, y - 0.2, f"监控 {mon:.2f}", fontsize=9.5,
                    color=color if g["group"] != "G4" else "#a97400",
                    fontweight="bold", ha="right", va="top")
        dev = g["dev_model_monitor_pct"]
        if g["over_pool"]:
            ax.text(26.6, y, f"超标：{g['duration_ms']}ms {g['call']}\n"
                            f"需求占池 {g['little_ratio_pct']:.0f}%，偏差 {dev:+.1f}%（封顶转排队）",
                    fontsize=9.3, color=CRITICAL, fontweight="bold", va="center")
        else:
            ax.text(max(little, mon) + 2.6, y, f"对账偏差 {dev:+.1f}%",
                    fontsize=9, color=INK2, va="center")

    ax.set_yticks(list(ypos.values()))
    ax.set_yticklabels([f'{g["group"]}  {g["call"]}（{g["zh"]}）· {g["duration_ms"]}ms'
                        for g in groups], fontsize=10)
    ax.set_xlim(0, 33)
    ax.set_ylim(-0.8, 3.9)
    ax.set_xlabel("峰值平台占用连接数（个）", fontsize=10.5)
    ax.set_title("四组远程耗时：Little 理论需求与监控曲线平台均值对账（λ=30 req/s，P=20）",
                 loc="left", pad=26)
    style_ax(ax)
    ax.grid(axis="y", visible=False)
    handles = [
        Line2D([], [], marker="s", color=INK, linestyle="None", markersize=8,
               label="Little 理论需求 N=λ·d"),
        Line2D([], [], marker="o", markerfacecolor=MUTED, markeredgecolor="white",
               linestyle="None", markersize=11, label="监控仿真平台桶均（颜色=组）"),
        Line2D([], [], color=POOL_LINE, lw=1.7, label="池上限 20"),
        Line2D([], [], color=WATER, ls="--", lw=1.4, label="80% 水位 16"),
    ]
    ax.legend(handles=handles, loc="lower right", frameon=False, fontsize=9)
    fig.tight_layout()
    fig.savefig(out / "fig3-reconciliation.png", bbox_inches="tight")
    plt.close(fig)


# ---------------------------------------------------------------- Fig 4
def fig_architecture(curves: dict[str, list[dict]], data: dict, out: Path) -> None:
    arch_plateau = {a["mode"]: a["sim_plateau_busy_avg"] for a in data["architectures"]}
    halo = dict(facecolor=SURFACE, edgecolor="none", pad=1.4)
    fig, (axT, axQ) = plt.subplots(2, 1, figsize=(12, 8.2), dpi=150, sharex=True,
                                   gridspec_kw={"height_ratios": [1.25, 1]})
    for mode in ["in_tx_all", "move_readonly_set", "saga_compensable_writes"]:
        rows = curves[mode]
        t = [float(r["t_s"]) / 60.0 for r in rows]
        avg = [float(r["busy_avg"]) for r in rows]
        qavg = [float(r["queue_avg"]) for r in rows]
        color = ARCH_COLOR[mode]
        axT.plot(t, avg, color=color, linestyle=ARCH_STYLE[mode], linewidth=2.2,
                 label=ARCH_SHORT[mode], zorder=3)
        axQ.plot(t, qavg, color=color, linestyle=ARCH_STYLE[mode], linewidth=2.0,
                 zorder=3)
        # 峰值平台均值直标（取值与 reconciliation.json 同源），加表面色衬底
        pval = arch_plateau[mode]
        yoff = 0.55 if mode == "in_tx_all" else 0.0
        axT.text(19.2, pval + yoff, f"{pval:.1f}", color=color, fontsize=10,
                 fontweight="bold", va="center", bbox=halo, zorder=6)

    axT.axhline(20, color=MUTED, linestyle=":", linewidth=1.6, zorder=1)
    axT.axhline(16, color=WATER, linestyle="--", linewidth=1.2, zorder=1)
    axT.text(0.3, 20.4, "池上限 P=20", color=MUTED, fontsize=9)
    axT.text(0.3, 16.4, "80% 水位=16", color=WATER, fontsize=8.5)
    axT.set_ylim(0, 23)
    axT.set_ylabel("占用连接数（桶均）", fontsize=10.5)
    axT.set_title("三种事务边界的晚高峰监控曲线：远程调用留在事务内 → 池打满；移出 M → 回到水位内",
                  loc="left", pad=10)
    axT.legend(loc="upper right", frameon=False, fontsize=9.2)
    style_ax(axT)

    axQ.axhline(0, color=BASELINE, linewidth=1)
    axQ.set_ylabel("平均排队长度（请求）", fontsize=10.5)
    axQ.set_xlabel("晚高峰时间 (min)", fontsize=10.5)
    axQ.set_xlim(0, 30)
    style_ax(axQ)
    axQ.text(0.3, axQ.get_ylim()[1] * 0.92,
             "现状架构积压上万请求、P99 等待约 959s；移出 M 后最大排队仅 17",
             fontsize=9.5, color=CRITICAL, fontweight="bold")

    fig.tight_layout()
    fig.savefig(out / "fig4-architecture-curves.png", bbox_inches="tight")
    plt.close(fig)


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--data", default="artifacts/data")
    ap.add_argument("--out", default="artifacts/charts")
    args = ap.parse_args()
    data_dir = Path(args.data)
    out_dir = Path(args.out)
    out_dir.mkdir(parents=True, exist_ok=True)
    setup_style()

    data = json.loads((data_dir / "reconciliation.json").read_text(encoding="utf-8"))
    group_rows = load_csv(data_dir / "group_curves.csv")
    arch_rows = load_csv(data_dir / "arch_curves.csv")
    group_curves: dict[str, list[dict]] = {}
    for r in group_rows:
        group_curves.setdefault(r["group"], []).append(r)
    arch_curves: dict[str, list[dict]] = {}
    for r in arch_rows:
        arch_curves.setdefault(r["mode"], []).append(r)

    fig_timeline(data, out_dir)
    fig_four_groups(group_curves, data, out_dir)
    fig_reconciliation(data, out_dir)
    fig_architecture(arch_curves, data, out_dir)
    for p in sorted(out_dir.glob("fig*.png")):
        print("wrote", p)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
