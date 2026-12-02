#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
从 tables/ 与 logs/ 生成自包含 HTML 仪表盘 report/dashboard.html：
  图1 P1 写死地址故障时间线（中断 == L，零 DNS 查询）
  图2 P2 四组 TTL × 两次切换的残留窗口 W 与 TTL/TTL半值参照
  图3 TTL=600 基线 vs 加固的 W 坍缩
  图4 重解析事件集合矩阵（observed/effective 三态）
调色板经 validate_palette.js 校验；身份同时由颜色+直接标注承载。
"""
import csv
import html
import json
import os

ROOT = os.path.dirname(os.path.abspath(__file__))
TAB = os.path.join(ROOT, "tables")
LOG = os.path.join(ROOT, "logs")
OUT = os.path.join(ROOT, "report")

BLUE, ORANGE, AQUA, RED = "#2a78d6", "#eb6834", "#1baf7a", "#e34948"
BLUE_D, ORANGE_D, AQUA_D, RED_D = "#3987e5", "#d95926", "#199e70", "#e66767"


def read_csv(name):
    with open(os.path.join(TAB, name)) as f:
        return list(csv.DictReader(f))


def esc(s):
    return html.escape(str(s))


# ---------------- SVG 基础元件 ----------------
def text(x, y, s, cls="ink-2", size=12, anchor="middle", weight=None):
    w = f' font-weight="{weight}"' if weight else ""
    return (f'<text x="{x}" y="{y}" class="{cls}" font-size="{size}" '
            f'text-anchor="{anchor}"{w}>{esc(s)}</text>')


def chart_frame(title, w, h, body, note=""):
    return (f'<div class="card"><h3>{esc(title)}</h3>'
            f'<svg viewBox="0 0 {w} {h}" role="img" aria-label="{esc(title)}">'
            f'{body}</svg>'
            f'{f"<p class=note>{esc(note)}</p>" if note else ""}</div>')


# ---------------- 图1 P1 时间线 ----------------
def fig_p1():
    W, H = 860, 230
    x0, x1, y0 = 70, 820, 60
    tmax = 560
    sx = lambda t: x0 + (x1 - x0) * t / tmax
    bands = [(43, 163), (211, 511)]
    b = [f'<line x1="{x0}" y1="{y0+70}" x2="{x1}" y2="{y0+70}" class="axis"/>']
    for t in range(0, tmax + 1, 80):
        b += [f'<line x1="{sx(t)}" y1="{y0+66}" x2="{sx(t)}" y2="{y0+74}" class="axis"/>',
              text(sx(t), y0 + 92, t, "ink-3", 11)]
    b.append(text((x0 + x1) / 2, H - 8, "时间 t（秒）", "ink-3", 11))
    for i, (f, r) in enumerate(bands):
        y = y0 + i * 46
        b.append(f'<rect x="{sx(f)}" y="{y}" width="{sx(r)-sx(f)}" height="26" '
                 f'rx="4" class="band-red"/>')
        b.append(text((sx(f) + sx(r)) / 2, y + 18,
                      f"中断 {r-f}s = L", "on-red", 12, weight=600))
        b.append(text(sx(f) - 6, y + 18, f"f={f}", "ink-2", 11, anchor="end"))
        b.append(text(sx(r) + 6, y + 18, f"恢复={r}", "ink-2", 11, anchor="start"))
    b.append(text(x0 - 8, y0 + 14, "全程 DNS 查询 = 0", "ink-2", 12, anchor="start", weight=600))
    return chart_frame("图1 写死地址：两次切换的中断带与配置生效延迟严格相等",
                       W, H, "".join(b),
                       "证据：logs/hardcoded.jsonl 中无 dns_query 行；恢复行均为 config_change。")


# ---------------- 图2 W vs TTL ----------------
def fig_p2(ledger):
    rows = [r for r in ledger if r["run"].startswith("domain_ttl")
            and "hardened" not in r["run"] and "micro" not in r["run"]]
    W, H = 860, 300
    x0, y0, y1 = 70, 60, 240
    ttl_max = 600
    sy = lambda v: y1 - (y1 - y0) * v / ttl_max
    n = len(rows)
    slot = (W - 120) / n
    bw = 30
    b = [f'<line x1="{x0}" y1="{y1}" x2="{W-30}" y2="{y1}" class="axis"/>']
    for v in range(0, 601, 100):
        b += [f'<line x1="{x0}" y1="{sy(v)}" x2="{W-30}" y2="{sy(v)}" class="grid"/>',
              text(x0 - 8, sy(v) + 4, v, "ink-3", 10, anchor="end")]
    for i, r in enumerate(rows):
        cx = x0 + slot * (i + 0.5)
        ttl, wval = int(r["ttl_s"]), int(r["stale_window_s"])
        color = [BLUE, ORANGE, AQUA, RED][[5, 30, 300, 600].index(ttl)]
        b.append(f'<rect x="{cx-bw/2}" y="{sy(wval)}" width="{bw}" '
                 f'height="{y1-sy(wval)}" rx="4" fill="{color}"/>')
        b.append(text(cx, sy(wval) - 8, f"{wval}s", "ink-1", 11, weight=600))
        b.append(text(cx, y1 + 16, f"TTL{ttl}", "ink-2", 11))
        b.append(text(cx, y1 + 30, f"#{r['failover']}", "ink-3", 10))
        # TTL 上限与 TTL/2 参照
        b.append(f'<line x1="{cx-bw/2-4}" y1="{sy(ttl)}" x2="{cx+bw/2+4}" '
                 f'y2="{sy(ttl)}" class="cap"/>')
        b.append(f'<line x1="{cx-bw/2-4}" y1="{sy(ttl/2)}" x2="{cx+bw/2+4}" '
                 f'y2="{sy(ttl/2)}" class="half"/>')
        b.append(text(cx, sy(wval) - 22, f"{r['window_share_of_ttl_pct']}%", "ink-3", 10))
    b.append(text(26, (y0 + y1) / 2, "秒", "ink-3", 11))
    b.append(f'<line x1="{W-150}" y1="20" x2="{W-130}" y2="20" class="cap"/>'
             + text(W - 126, 24, "TTL 上界（W 必不超过）", "ink-3", 10, anchor="start"))
    b.append(f'<line x1="{W-150}" y1="38" x2="{W-130}" y2="38" class="half"/>'
             + text(W - 126, 42, "TTL/2（惰性解析期望）", "ink-3", 10, anchor="start"))
    return chart_frame("图2 域名基线：四组存活时长 × 两次切换的残留窗口 W（0 &lt; W ≤ TTL）",
                       W, H, "".join(b),
                       "柱顶百分比为 W/TTL；偏差列见 failure_ledger.csv 的 deviation_vs_ttl_half_pct。")


# ---------------- 图3 基线 vs 加固 ----------------
def fig_p3(ledger):
    sel = [r for r in ledger if r["run"] in
           ("domain_ttl600", "domain_ttl600_hardened")]
    W, H = 860, 260
    x0, y0, y1 = 80, 50, 210
    vmax = 450
    sy = lambda v: y1 - (y1 - y0) * v / vmax
    slot = (W - 140) / 4
    bw = 46
    b = [f'<line x1="{x0}" y1="{y1}" x2="{W-30}" y2="{y1}" class="axis"/>']
    for v in range(0, 451, 75):
        b += [f'<line x1="{x0}" y1="{sy(v)}" x2="{W-30}" y2="{sy(v)}" class="grid"/>',
              text(x0 - 8, sy(v) + 4, v, "ink-3", 10, anchor="end")]
    for i, r in enumerate(sel):
        cx = x0 + slot * (i + 0.5)
        wval = int(r["stale_window_s"])
        hardened = "hardened" in r["run"]
        color = AQUA if hardened else RED
        b.append(f'<rect x="{cx-bw/2}" y="{sy(wval)}" width="{bw}" '
                 f'height="{max(2,y1-sy(wval))}" rx="4" fill="{color}"/>')
        b.append(text(cx, sy(wval) - 8, f"{wval}s", "ink-1", 12, weight=600))
        b.append(text(cx, y1 + 16, ("加固" if hardened else "基线") + f" #{r['failover']}",
                      "ink-2", 11))
        b.append(text(cx, y1 + 31, f"失败 {r['failures']} 次", "ink-3", 10))
    b.append(text(28, (y0 + y1) / 2, "残留窗口（秒）", "ink-3", 11))
    return chart_frame("图3 同 TTL=600：接入全部 5 个重解析事件后 W 从数百秒坍缩到 ≤3s",
                       W, H, "".join(b),
                       "加固组两次切换分别由 E1（拨号失败）、E2（健康检查）主导恢复。")


# ---------------- 图4 事件集合矩阵 ----------------
def fig_p4(events):
    cols = ["hardcoded", "baseline\n(domain_ttl600)", "hardened\n(主Run+E4微场景)"]
    evs = ["E1", "E2", "E3", "E4", "E5"]
    names = {"E1": "E1 拨号失败", "E2": "E2 健康检查失败", "E3": "E3 冷启动",
             "E4": "E4 退避重置", "E5": "E5 TTL到期"}
    cw, ch, x0, y0 = 200, 42, 200, 70
    W, H = 860, 90 + ch * 5
    b = []
    for j, c in enumerate(cols):
        b.append(text(x0 + cw * (j + 0.5), 46, c.replace("\n", " "), "ink-1", 12, weight=600))
    for i, ev in enumerate(evs):
        y = y0 + i * ch
        b.append(text(x0 - 12, y + ch / 2 + 4, names[ev], "ink-2", 12, anchor="end"))
        for j, col in enumerate(cols):
            key = ["hardcoded", "domain_ttl600", "hardened"][j]
            obs, eff = events[key][ev]
            x = x0 + j * cw
            if eff > 0:
                fill, cls, label = BLUE, "on-blue", f"有效 ×{eff}"
            elif obs > 0:
                fill, cls, label = ORANGE, "on-orange", f"仅观察 ×{obs}"
            else:
                fill, cls, label = "var(--cell-zero)", "ink-3", "—"
            b.append(f'<rect x="{x+6}" y="{y+4}" width="{cw-12}" height="{ch-8}" '
                     f'rx="6" fill="{fill}"/>')
            b.append(text(x + cw / 2, y + ch / 2 + 5, label, cls, 12, weight=600))
    b.append(f'<rect x="{x0+6}" y="{H-30}" width="14" height="14" rx="3" fill="{BLUE}"/>'
             + text(x0 + 26, H - 18, "有效触发重解析", "ink-3", 11, anchor="start"))
    b.append(f'<rect x="{x0+170}" y="{H-30}" width="14" height="14" rx="3" fill="{ORANGE}"/>'
             + text(x0 + 190, H - 18, "事件发生但策略未接入", "ink-3", 11, anchor="start"))
    b.append(f'<rect x="{x0+380}" y="{H-30}" width="14" height="14" rx="3" fill="var(--cell-zero)" stroke="var(--grid)"/>'
             + text(x0 + 400, H - 18, "未发生", "ink-3", 11, anchor="start"))
    return chart_frame("图4 重连条件集合 R（|R|=5）：事件在三种策略下的 observed/effective 矩阵",
                       W, H, "".join(b),
                       "重连条件集合 == 可触发重新解析的事件集合；基线只接 {E3,E5}，写死地址为空集。")


def build_event_matrix(ev_rows):
    m = {"hardcoded": {e: [0, 0] for e in ("E1", "E2", "E3", "E4", "E5")},
         "domain_ttl600": {e: [0, 0] for e in ("E1", "E2", "E3", "E4", "E5")},
         "hardened": {e: [0, 0] for e in ("E1", "E2", "E3", "E4", "E5")}}
    for r in ev_rows:
        if r["run"] in m:
            e = r["event"]
            m[r["run"]][e][0] += int(r["observed"])
            m[r["run"]][e][1] += int(r["effective"])
        if r["run"] in ("domain_ttl600_hardened", "domain_e4_micro"):
            e = r["event"]
            m["hardened"][e][0] += int(r["observed"])
            m["hardened"][e][1] += int(r["effective"])
    return m


def table_html(rows, cols, title):
    th = "".join(f"<th>{esc(c)}</th>" for c in cols)
    trs = []
    for r in rows:
        trs.append("<tr>" + "".join(f"<td>{esc(r[c])}</td>" for c in cols) + "</tr>")
    return (f'<div class="card"><h3>{esc(title)}</h3><div class=tbl><table>'
            f"<thead><tr>{th}</tr></thead><tbody>{''.join(trs)}</tbody></table></div></div>")


def main():
    os.makedirs(OUT, exist_ok=True)
    ledger = read_csv("failure_ledger.csv")
    ev_rows = read_csv("trigger_events.csv")
    matrix = build_event_matrix(ev_rows)

    figs = fig_p1() + fig_p2(ledger) + fig_p3(ledger) + fig_p4(matrix)
    ledger_tbl = table_html(
        ledger,
        ["run", "ttl_s", "failover", "failover_at", "stale_window_s", "failures",
         "window_share_of_ttl_pct", "deviation_vs_ttl_half_pct", "active_triggers"],
        "表1 失败台账：存活时长、重连条件与占比偏差（13 个故障段全量）")
    ev_tbl = table_html(
        ev_rows, ["run", "event", "observed", "effective", "in_policy"],
        "表2 重解析事件 observed / effective 计数")

    doc = f"""<!doctype html><html lang="zh"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>主备切换连接行为验证仪表盘</title>
<style>
:root {{
  --surface:#fcfcfb; --page:#f9f9f7; --ink1:#0b0b0b; --ink2:#52514e; --ink3:#898781;
  --grid:#e1e0d9; --axis:#c3c2b7; --ring:rgba(11,11,11,.10);
  --blue:{BLUE}; --orange:{ORANGE}; --aqua:{AQUA}; --red:{RED}; --cell-zero:#f0efec;
}}
@media (prefers-color-scheme: dark) {{ :root:not([data-theme]) {{
  --surface:#1a1a19; --page:#0d0d0d; --ink1:#f0efec; --ink2:#c3c2b7; --ink3:#898781;
  --grid:#2c2c2a; --axis:#383835; --ring:rgba(255,255,255,.10);
  --blue:{BLUE_D}; --orange:{ORANGE_D}; --aqua:{AQUA_D}; --red:{RED_D}; --cell-zero:#262624;
}}}}
:root[data-theme="dark"] {{
  --surface:#1a1a19; --page:#0d0d0d; --ink1:#f0efec; --ink2:#c3c2b7; --ink3:#898781;
  --grid:#2c2c2a; --axis:#383835; --ring:rgba(255,255,255,.10);
  --blue:{BLUE_D}; --orange:{ORANGE_D}; --aqua:{AQUA_D}; --red:{RED_D}; --cell-zero:#262624;
}}
* {{ box-sizing:border-box; }}
body {{ margin:0; background:var(--page); color:var(--ink1);
  font:14px/1.6 system-ui,-apple-system,"Segoe UI",sans-serif; }}
.wrap {{ max-width:920px; margin:0 auto; padding:28px 20px 60px; }}
h1 {{ font-size:22px; margin:0 0 4px; }} h2 {{ font-size:17px; margin:28px 0 10px; }}
.sub {{ color:var(--ink2); margin:0 0 18px; }}
.card {{ background:var(--surface); border:1px solid var(--ring); border-radius:12px;
  padding:16px 18px; margin:14px 0; }}
.card h3 {{ font-size:14px; margin:0 0 8px; }}
svg {{ width:100%; height:auto; display:block; }}
.ink-1 {{ fill:var(--ink1); }} .ink-2 {{ fill:var(--ink2); }} .ink-3 {{ fill:var(--ink3); }}
.on-red {{ fill:#fff; }} .on-blue {{ fill:#fff; }} .on-orange {{ fill:#fff; }}
.axis {{ stroke:var(--axis); stroke-width:1.5; }}
.grid {{ stroke:var(--grid); stroke-width:1; }}
.cap {{ stroke:var(--ink1); stroke-width:1.5; }} .half {{ stroke:var(--ink3); stroke-dasharray:4 3; }}
.band-red {{ fill:var(--red); }}
.note {{ color:var(--ink3); font-size:12px; margin:8px 0 0; }}
.tbl {{ overflow-x:auto; }} table {{ border-collapse:collapse; width:100%; font-size:12px; }}
th,td {{ border-bottom:1px solid var(--grid); padding:6px 8px; text-align:left;
  font-variant-numeric:tabular-nums; white-space:nowrap; }}
th {{ color:var(--ink2); font-weight:600; }}
button {{ float:right; border:1px solid var(--axis); background:var(--surface);
  color:var(--ink1); border-radius:8px; padding:6px 12px; cursor:pointer; font:inherit; }}
</style></head><body><div class="wrap">
<button onclick="(function(){{var r=document.documentElement;var d=r.dataset.theme==='dark'||(!r.dataset.theme&&matchMedia('(prefers-color-scheme: dark)').matches);r.dataset.theme=d?'light':'dark';}})()">明暗切换</button>
<h1>数据库主备切换：连接地址行为验证</h1>
<p class="sub">确定性离散事件仿真（时间单位 1 秒）· 四组 TTL × 两次切换 · 数据来源 logs/*.jsonl 与 tables/*.csv</p>
<h2>一、图形证据</h2>{figs}
<h2>二、表格证据</h2>{ledger_tbl}{ev_tbl}
<p class="sub" style="margin-top:18px">复算：<code>python3 -I sim.py &amp;&amp; python3 -I verify.py &amp;&amp; python3 -I audit.py &amp;&amp; python3 -I dashboard.py</code></p>
</div></body></html>"""
    path = os.path.join(OUT, "dashboard.html")
    with open(path, "w") as f:
        f.write(doc)
    print("dashboard ->", path)


if __name__ == "__main__":
    main()
