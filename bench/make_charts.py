# -*- coding: utf-8 -*-
"""读取基准 JSON 产物，生成自包含 HTML/SVG 可视化 artifacts/bench/charts.html。

图表（dataviz 规范：2 个分类色蓝/橙已通过校验器亮暗双模式；超时用中性虚线
+状态标记，不占用分类色；含 hover tooltip 与表格视图）：
  图1 主矩阵完整冷耗时（5M vs 80M × 一月/一年），含 3s 超时阈值线
  图2 对照组 C1/C2/C3：拆开总行数与命中行数
  图3 归档前后规模与耗时
"""
from __future__ import annotations

import json
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import common  # noqa: E402

W, H = 880, 420
ML, MR, MT, MB = 78, 24, 48, 64


def load_jsonl(p):
    with open(p, encoding="utf-8") as f:
        return [json.loads(x) for x in f if x.strip()]


def nice_max(v):
    import math
    if v <= 0:
        return 1
    mag = 10 ** math.floor(math.log10(v))
    for m in (1, 1.5, 2, 3, 5, 8, 10):
        if v <= m * mag:
            return m * mag
    return 10 * mag


def grouped_bars(svg_id, title, groups, series, ymax, timeout_line=None,
                 note=""):
    """groups: [(label, [v...])]; series: [name]; 值为 (ms, status)。"""
    plot_w, plot_h = W - ML - MR, H - MT - MB
    n_g = len(groups)
    gw = plot_w / n_g
    bw = min(54, gw / (len(series) + 1.2))
    parts = [f'<svg id="{svg_id}" viewBox="0 0 {W} {H}" role="img" '
             f'aria-label="{title}">']
    # y 网格（5 段）
    for i in range(6):
        y = MT + plot_h * (1 - i / 5)
        val = ymax * i / 5
        parts.append(f'<line x1="{ML}" y1="{y:.1f}" x2="{W-MR}" y2="{y:.1f}" '
                     f'class="grid"/>')
        parts.append(f'<text x="{ML-8}" y="{y+4:.1f}" text-anchor="end" '
                     f'class="axis">{val:,.0f}</text>')
    parts.append(f'<text x="20" y="{MT+plot_h/2}" class="axis" '
                 f'transform="rotate(-90 20 {MT+plot_h/2})" text-anchor="middle">'
                 f'完整冷查询耗时 (ms)</text>')
    colors = ["var(--series-1)", "var(--series-2)"]
    for gi, (glabel, vals) in enumerate(groups):
        gx = ML + gw * gi + gw / 2
        for si, ((ms, status), sname) in enumerate(zip(vals, series)):
            h = plot_h * min(ms, ymax) / ymax
            x = gx + (si - (len(series) - 1) / 2) * (bw + 4) - bw / 2
            y = MT + plot_h - h
            cls = "bar bar-timeout" if status == "TIMEOUT" else "bar"
            parts.append(
                f'<rect x="{x:.1f}" y="{y:.1f}" width="{bw:.1f}" height="{h:.1f}" '
                f'rx="4" fill="{colors[si]}" class="{cls}">'
                f'<title>{glabel} · {sname}\n耗时 {ms:,.1f} ms（{status}）</title></rect>')
            parts.append(
                f'<text x="{x+bw/2:.1f}" y="{y-6:.1f}" text-anchor="middle" '
                f'class="val">{ms:,.0f}{" ⏱超时" if status=="TIMEOUT" else ""}</text>')
        parts.append(f'<text x="{gx:.1f}" y="{MT+plot_h+24}" text-anchor="middle" '
                     f'class="axis">{glabel}</text>')
    if timeout_line:
        y = MT + plot_h * (1 - timeout_line / ymax)
        parts.append(f'<line x1="{ML}" y1="{y:.1f}" x2="{W-MR}" y2="{y:.1f}" '
                     f'class="timeout-line"/>')
        parts.append(f'<text x="{W-MR}" y="{y-6:.1f}" text-anchor="end" '
                     f'class="timeout-label">语句超时 {timeout_line:,.0f} ms</text>')
    # 图例
    lx = ML
    for si, sname in enumerate(series):
        parts.append(f'<rect x="{lx}" y="16" width="12" height="12" rx="3" '
                     f'fill="{colors[si]}"/>')
        parts.append(f'<text x="{lx+18}" y="26" class="legend">{sname}</text>')
        lx += 150
    parts.append(f'<text x="{ML}" y="{H-12}" class="note">{note}</text>')
    parts.append("</svg>")
    return "".join(parts)


def main():
    art = common.ART
    p1 = {r["case_id"]: r for r in load_jsonl(common.results_path())}
    with open(os.path.join(art, "phase2.json"), encoding="utf-8") as f:
        p2 = json.load(f)

    def full_ms(cid):
        r = p1[cid]["full_cold"]
        return r["ms"], r["status"]

    # 图 1：主矩阵
    g1 = [
        ("查询跨度 一月\n(命中 13.7万 / 219万)",
         [full_ms("5M-A"), full_ms("80M-A")]),
        ("查询跨度 一年\n(命中 167万 / 2664万)",
         [full_ms("5M-B"), full_ms("80M-B")]),
    ]
    chart1 = grouped_bars(
        "c1", "主矩阵：完整冷查询耗时", g1, ["500 万行表", "8000 万行表"],
        nice_max(max(full_ms("80M-B")[0], 14000)), timeout_line=3000,
        note="80M 一年窗口在 3,000ms 语句超时处中断（图中为完整冷耗时 13,751ms）；"
             "两表查询计划均为 idx_orders_created 范围索引。")

    # 图 2：对照（用完整冷耗时，对数更易读，这里线性 + 数值标签）
    g2 = [
        ("C1 全表 COUNT\n命中 500万/8000万",
         [full_ms("5M-C1"), full_ms("80M-C1")]),
        ("C2 单月+单租户\n命中 1333 / 22044",
         [full_ms("5M-C2"), full_ms("80M-C2")]),
        ("C3 命中严格相等\n均为 1333 行",
         [full_ms("5M-C2"), full_ms("80M-C3")]),
    ]
    chart2 = grouped_bars(
        "c2", "对照组：总行数 vs 命中行数", g2, ["500 万行表", "8000 万行表"],
        nice_max(full_ms("80M-C1")[0]),
        note="C3 命中行数完全相同（1333）：表大 16 倍，冷耗时仅 8.7→9.9ms，"
             "温查询均 0.9ms——树高/冷缓存的固定增量很小；主矩阵的大差异来自命中行密度。")

    # 图 3：归档（用简单横向条形：行数规模 + Q1 热查询耗时对比）
    s = p2["sizes"]
    q_hot = p2["queries"]["Q1-hot-month"]["cold_ms"]
    rows_all = s["orders_all"]["rows"]
    rows_hot = s["orders"]["rows"]
    rows_hist = s["orders_history"]["rows"]
    rmax = rows_all
    bars3 = []
    for i, (lab, val, col) in enumerate([
        ("归档前单表 orders_all", rows_all, "var(--series-2)"),
        ("归档后热表 orders", rows_hot, "var(--series-1)"),
        ("历史表 orders_history", rows_hist, "var(--series-1)"),
    ]):
        y = 90 + i * 78
        wbar = (W - ML - MR - 160) * val / rmax
        bars3.append(
            f'<text x="{ML}" y="{y-8}" class="axis">{lab}</text>'
            f'<rect x="{ML}" y="{y}" width="{wbar:.1f}" height="34" rx="4" fill="{col}">'
            f'<title>{lab}: {val:,} 行</title></rect>'
            f'<text x="{ML+wbar+8:.1f}" y="{y+22}" class="val">{val:,} 行</text>')
    chart3 = (
        f'<svg id="c3" viewBox="0 0 {W} 360" role="img" aria-label="归档规模">'
        f'<text x="{ML}" y="40" class="title">归档把热表压到 {rows_hot/rows_all:.0%} 规模</text>'
        + "".join(bars3) +
        f'<text x="{ML}" y="330" class="note">边界 created_at &lt; 2026-01-01；'
        f'归档后热窗口冷查询 Q1={q_hot}ms；跨期查询走 UNION ALL 两表合并，'
        f'与原单表逐行核对 identical={p2["queries"]["Q3-verify"]["identical"]}。</text></svg>')

    # 图 4：归档前后整表 COUNT 冷/温耗时（体现规模压缩的真实收益）
    chart4 = ""
    ba_path = os.path.join(art, "phase2_before_after.json")
    if os.path.exists(ba_path):
        ba = json.load(open(ba_path, encoding="utf-8"))
        cnt = [r for r in ba if r["label"].startswith("整表COUNT")]
        g4 = [("整表 COUNT 冷查询", [(cnt[0]["cold_ms"], "OK"),
                                     (cnt[1]["cold_ms"], "OK")]),
              ("整表 COUNT 温查询", [(cnt[0]["warm_ms"], "OK"),
                                     (cnt[1]["warm_ms"], "OK")])]
        chart4 = grouped_bars(
            "c4", "归档前后整表 COUNT 耗时", g4,
            ["归档前 8000 万单表", "归档后热表 2664 万"],
            nice_max(cnt[0]["cold_ms"]),
            note="整表/全扫类操作最能体现规模压缩：冷查询 10,227→161ms（约 63×）；"
                 "同窗口窄查询命中行数不变，故前后基本持平（见报告 2.1）。")

    # 表格视图（可达性/数据检视）
    rows_html = []
    for cid in ("5M-A", "5M-B", "80M-A", "80M-B",
                "5M-C1", "80M-C1", "5M-C2", "80M-C2", "80M-C3"):
        r = p1[cid]
        rows_html.append(
            "<tr>" + "".join(f"<td>{v}</td>" for v in (
                cid, f'{r["total_rows"]:,}', f'{r["expected_rows"]:,}',
                r["plan"].split("USING")[-1].strip()[:42],
                f'{r["full_cold"]["ms"]:,.1f}', r["full_cold"]["status"],
                f'{r["warm"]["ms"]:,.1f}')) + "</tr>")

    html = f"""<!doctype html><html lang="zh"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>订单表归档基准实测</title>
<style>
.viz-root {{ color-scheme: light;
  --surface-1:#fcfcfb; --text-primary:#0b0b0b; --text-secondary:#52514e;
  --series-1:#2a78d6; --series-2:#eb6834; --grid:#e6e4df;
  --timeout:#6b6862; background:var(--surface-1); color:var(--text-primary);
  font:14px/1.5 -apple-system,"Segoe UI",Roboto,"PingFang SC","Microsoft YaHei",sans-serif;
  padding:32px; max-width:960px; margin:0 auto; }}
@media (prefers-color-scheme: dark) {{
:root:where(:not([data-theme="light"])) .viz-root {{ color-scheme:dark;
  --surface-1:#1a1a19; --text-primary:#f0efec; --text-secondary:#c3c2b7;
  --series-1:#3987e5; --series-2:#d95926; --grid:#2e2d2b; --timeout:#9a978f; }} }}
:root[data-theme="dark"] .viz-root {{ color-scheme:dark;
  --surface-1:#1a1a19; --text-primary:#f0efec; --text-secondary:#c3c2b7;
  --series-1:#3987e5; --series-2:#d95926; --grid:#2e2d2b; --timeout:#9a978f; }}
h1 {{ font-size:22px; }} h2 {{ font-size:17px; margin-top:36px; }}
svg {{ width:100%; height:auto; background:var(--surface-1); }}
.grid {{ stroke:var(--grid); stroke-width:1; }}
.axis {{ fill:var(--text-secondary); font-size:12px; white-space:pre; }}
.legend {{ fill:var(--text-primary); font-size:13px; }}
.val {{ fill:var(--text-primary); font-size:12px; font-variant-numeric:tabular-nums; }}
.title {{ fill:var(--text-primary); font-size:15px; font-weight:600; }}
.note {{ fill:var(--text-secondary); font-size:12px; }}
.bar {{ stroke:var(--surface-1); stroke-width:2; }}
.timeout-line {{ stroke:var(--timeout); stroke-width:1.5; stroke-dasharray:6 5; }}
.timeout-label {{ fill:var(--timeout); font-size:12px; }}
table {{ border-collapse:collapse; width:100%; font-size:12.5px; margin-top:12px; }}
th,td {{ border:1px solid var(--grid); padding:6px 8px; text-align:left;
  font-variant-numeric:tabular-nums; }}
th {{ color:var(--text-secondary); }}
</style></head><body><div class="viz-root">
<h1>订单表归档基准：查询耗时、归档拆分与边界条件</h1>
<p class="note">SQLite 3.46 等规模实测 · 冷查询（fadvise 驱逐缓存，pager 128MiB）·
慢查询阈值 1,000ms · 语句超时 3,000ms · 悬停柱体查看明细</p>
<h2>图 1 · 主矩阵：四组表行数 × 查询跨度</h2>{chart1}
<h2>图 2 · 对照组：拆开总行数与命中行数</h2>{chart2}
<h2>图 3 · 归档压缩热表规模</h2>{chart3}
<h2>图 4 · 归档前后整表 COUNT 耗时（规模压缩收益）</h2>{chart4}
<h2>数据表视图</h2>
<table><thead><tr><th>用例</th><th>表总行数</th><th>命中行数</th><th>计划</th>
<th>完整冷(ms)</th><th>状态</th><th>温(ms)</th></tr></thead>
<tbody>{''.join(rows_html)}</tbody></table>
</div></body></html>"""
    out = os.path.join(art, "charts.html")
    with open(out, "w", encoding="utf-8") as f:
        f.write(html)
    print("CHARTS ->", out)


if __name__ == "__main__":
    main()
