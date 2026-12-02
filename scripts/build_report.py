#!/usr/bin/env python3
"""汇总 artifacts/dbexp/*.csv，生成自包含的监控曲线报告 report.html。"""
import csv
import json
import re
from pathlib import Path

DIR = Path("artifacts/dbexp")
GROUPS = [10, 50, 100, 200]
MODES = ["nosplit", "split"]
METRICS = [
    ("write_wait_avg_ms", "写请求平均等待 (ms)", 1000),
    ("writes_timed_out", "写超时数 / 100ms 桶", None),
    ("primary_inuse", "主库连接占用 (条)", 20),
    ("replica_lag_ms", "副本复制延迟（监控采样，ms）· 路由决定谁承担", None),
]


def load_series():
    data, t = {}, None
    for r in GROUPS:
        for mode in MODES:
            path = DIR / f"series_r{r:03d}_{mode}.csv"
            with path.open() as f:
                rows = list(csv.DictReader(f))
            if t is None:
                t = [int(row["t_ms"]) for row in rows]
            for key, _, _ in METRICS:
                data.setdefault(key, {}).setdefault(r, {})[mode] = [
                    float(row[key]) for row in rows
                ]
    return {"t": t, "metrics": data}


def load_summary():
    with (DIR / "summary.csv").open() as f:
        return list(csv.DictReader(f))


def queued_notes():
    """从 summary.md 抽出排队组明细列表项。"""
    md = (DIR / "summary.md").read_text()
    sec = md.split("### 排队组明细", 1)[-1]
    items = []
    for line in sec.splitlines():
        line = line.strip()
        if not line.startswith("- "):
            if items:
                break
            continue
        body = line[2:].replace("**", "")
        items.append(body)
    return items


def stat_tiles(summary):
    def row(mode, conc):
        return next(r for r in summary if r["mode"] == mode and int(r["report_conc"]) == conc)

    ns200, sp200 = row("nosplit", 200), row("split", 200)
    ns100 = row("nosplit", 100)
    tiles = [
        ("未分离 R=200 写超时", f"{ns200['writes_timed_out']} 次", "读写分离后 0 次", True),
        ("分离后写平均等待", "0ms", f"未分离 R=100 为 {float(ns100['write_wait_avg_ms']):.0f}ms", True),
        ("分离后报表数据延迟", f"{float(sp200['staleness_avg_ms']):.0f}ms", "落后主库一个复制延迟", False),
        ("连接路由规则数", "3", "= 可识别查询类型数", None),
    ]
    out = []
    for label, value, delta, good in tiles:
        cls = "" if good is None else ("good" if good else "bad")
        out.append(
            f'<div class="tile"><div class="tile-label">{label}</div>'
            f'<div class="tile-value">{value}</div>'
            f'<div class="tile-delta {cls}">{delta}</div></div>'
        )
    return "\n".join(out)


def summary_table(summary):
    head = ("<tr><th>模式</th><th>报表并发</th><th>写完成</th><th>写超时</th>"
            "<th>写等待 avg (ms)</th><th>写等待 p95 (ms)</th><th>完成写占比</th>"
            "<th>占比偏差 (pp)</th><th>报表数据延迟 (ms)</th></tr>")
    rows = []
    for r in summary:
        rows.append(
            "<tr>"
            f"<td>{r['mode']}</td><td>{r['report_conc']}</td>"
            f"<td>{r['writes_completed']}</td><td>{r['writes_timed_out']}</td>"
            f"<td>{float(r['write_wait_avg_ms']):.0f}</td>"
            f"<td>{float(r['write_wait_p95_ms']):.0f}</td>"
            f"<td>{float(r['write_share_actual_pct']):.1f}%</td>"
            f"<td>{float(r['share_deviation_pp']):+.1f}</td>"
            f"<td>{float(r['staleness_avg_ms']):.0f}</td>"
            "</tr>"
        )
    return f"<table><thead>{head}</thead><tbody>{''.join(rows)}</tbody></table>"


TEMPLATE = """<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>读写分离实验 · 监控曲线</title>
<style>
.viz-root {
  color-scheme: light;
  --surface-1: #fcfcfb; --page: #f9f9f7;
  --text-primary: #0b0b0b; --text-secondary: #52514e; --muted: #898781;
  --series-1: #2a78d6; --series-2: #eb6834;
  --grid: #e1e0d9; --baseline: #c3c2b7;
  --border: rgba(11,11,11,0.10);
  --good: #006300; --bad: #d03b3b;
}
@media (prefers-color-scheme: dark) {
  :root:where(:not([data-theme="light"])) .viz-root {
    color-scheme: dark;
    --surface-1: #1a1a19; --page: #0d0d0d;
    --text-primary: #f0efec; --text-secondary: #c3c2b7; --muted: #898781;
    --series-1: #3987e5; --series-2: #d95926;
    --grid: #2c2c2a; --baseline: #383835;
    --border: rgba(255,255,255,0.10);
    --good: #0ca30c; --bad: #e66767;
  }
}
:root[data-theme="dark"] .viz-root {
  color-scheme: dark;
  --surface-1: #1a1a19; --page: #0d0d0d;
  --text-primary: #f0efec; --text-secondary: #c3c2b7; --muted: #898781;
  --series-1: #3987e5; --series-2: #d95926;
  --grid: #2c2c2a; --baseline: #383835;
  --border: rgba(255,255,255,0.10);
  --good: #0ca30c; --bad: #e66767;
}
body { margin: 0; background: var(--page); }
.viz-root {
  font-family: system-ui, -apple-system, "Segoe UI", sans-serif;
  color: var(--text-primary); max-width: 1180px; margin: 0 auto; padding: 24px 20px 48px;
}
h1 { font-size: 20px; margin: 0 0 4px; }
h2 { font-size: 15px; margin: 28px 0 8px; }
.sub { color: var(--text-secondary); font-size: 13px; margin: 0 0 16px; }
.topbar { display: flex; justify-content: space-between; align-items: baseline; gap: 12px; flex-wrap: wrap; }
button.theme { font: inherit; font-size: 12px; color: var(--text-secondary); background: var(--surface-1);
  border: 1px solid var(--border); border-radius: 6px; padding: 4px 10px; cursor: pointer; }
.tiles { display: grid; grid-template-columns: repeat(auto-fit, minmax(200px, 1fr)); gap: 12px; margin: 16px 0; }
.tile { background: var(--surface-1); border: 1px solid var(--border); border-radius: 8px; padding: 12px 14px; }
.tile-label { font-size: 12px; color: var(--text-secondary); }
.tile-value { font-size: 28px; font-weight: 600; margin: 4px 0 2px; }
.tile-delta { font-size: 12px; color: var(--text-secondary); }
.tile-delta.good { color: var(--good); } .tile-delta.bad { color: var(--bad); }
.legend { display: flex; gap: 20px; align-items: center; font-size: 13px; color: var(--text-primary);
  background: var(--surface-1); border: 1px solid var(--border); border-radius: 8px; padding: 8px 14px; margin: 8px 0 4px; }
.legend .key { display: inline-block; width: 18px; height: 0; border-top: 2px solid; vertical-align: middle; margin-right: 6px; border-radius: 1px; }
.grid { display: grid; grid-template-columns: repeat(4, 1fr); gap: 10px; }
@media (max-width: 900px) { .grid { grid-template-columns: repeat(2, 1fr); } }
.panel { background: var(--surface-1); border: 1px solid var(--border); border-radius: 8px; padding: 8px 8px 4px; position: relative; }
.panel h3 { font-size: 12px; font-weight: 600; margin: 0 0 2px; color: var(--text-secondary); }
.panel svg { display: block; width: 100%; height: auto; }
.tip { position: absolute; pointer-events: none; background: var(--surface-1); border: 1px solid var(--border);
  border-radius: 6px; padding: 6px 8px; font-size: 12px; display: none; z-index: 5; box-shadow: 0 2px 8px var(--border); min-width: 120px; }
.tip .t { color: var(--muted); margin-bottom: 2px; }
.tip .row { display: flex; align-items: center; gap: 6px; }
.tip .row .v { font-weight: 600; margin-left: auto; padding-left: 10px; }
.tip .key { display: inline-block; width: 12px; height: 0; border-top: 2px solid; border-radius: 1px; }
.rowlabel { font-size: 13px; color: var(--text-secondary); margin: 14px 0 6px; }
details { margin: 6px 0 4px; }
summary { cursor: pointer; font-size: 13px; color: var(--text-secondary); }
table { border-collapse: collapse; width: 100%; font-size: 12px; margin: 8px 0; background: var(--surface-1); }
th, td { border: 1px solid var(--border); padding: 4px 8px; text-align: right; font-variant-numeric: tabular-nums; }
th:first-child, td:first-child { text-align: left; }
thead th { color: var(--text-secondary); font-weight: 600; }
ul.notes { font-size: 13px; color: var(--text-primary); line-height: 1.7; padding-left: 18px; }
.note { font-size: 12px; color: var(--muted); }
</style>
</head>
<body>
<div class="viz-root">
  <div class="topbar">
    <div>
      <h1>读写分离连接路由实验 · 监控曲线</h1>
      <p class="sub">主库 20 连接 / 只读库 20 连接 · 报表单条 200ms · 下单事务 10ms、排队超时 1s · 写请求占三成 · 复制延迟 300ms · 每组 4s</p>
    </div>
    <button class="theme" id="themeBtn">切换深浅色</button>
  </div>

  <div class="tiles">
__TILES__
  </div>

  <div class="legend" id="legend"></div>
  <div id="charts"></div>

  <h2>排队组明细（并发 / 规则 / 占比偏差）</h2>
  <ul class="notes">
__NOTES__
  </ul>

  <h2>四组比对汇总表</h2>
__SUMMARY_TABLE__

  <p class="note">数据源：同目录 series_r*_*.csv 与 summary.csv；分析见 summary.md。每个曲线区可展开表格视图。</p>
</div>

<script>
const DATA = __DATA__;
const GROUPS = __GROUPS__;
const METRICS = __METRICS__;
const MODES = [["nosplit", "未分离"], ["split", "读写分离"]];
const SERIES_COLOR = { nosplit: "var(--series-1)", split: "var(--series-2)" };

// 图例（两个系列，固定实体色）
const legend = document.getElementById("legend");
for (const [mode, name] of MODES) {
  const item = document.createElement("span");
  const key = document.createElement("span");
  key.className = "key"; key.style.borderColor = SERIES_COLOR[mode];
  item.appendChild(key);
  item.appendChild(document.createTextNode(name));
  legend.appendChild(item);
}

const NS = "http://www.w3.org/2000/svg";
function el(tag, attrs) {
  const e = document.createElementNS(NS, tag);
  for (const k in attrs) e.setAttribute(k, attrs[k]);
  return e;
}
function niceStep(ymax) {
  for (const s of [1, 2, 5, 10, 20, 25, 50, 100, 250, 500, 1000]) {
    if (ymax / s <= 4) return s;
  }
  return 1000;
}
function fmt(v) {
  return Math.abs(v) >= 100 ? Math.round(v).toString() : (Math.round(v * 10) / 10).toString();
}

function renderPanel(host, metric, R) {
  const cfg = METRICS.find(m => m.key === metric);
  const t = DATA.t, n = t.length;
  let ymax = cfg.ymax;
  if (!ymax) {
    ymax = 1;
    for (const g of GROUPS) for (const [mode] of MODES) {
      for (const v of DATA.metrics[metric][g][mode]) ymax = Math.max(ymax, v);
    }
    ymax = niceStep(ymax) * 4;
  }
  const W = 260, H = 148, ml = 34, mr = 6, mt = 6, mb = 20;
  const pw = W - ml - mr, ph = H - mt - mb;
  const xs = i => ml + pw * i / (n - 1);
  const ys = v => mt + ph * (1 - Math.min(v, ymax) / ymax);

  const svg = el("svg", { viewBox: `0 0 ${W} ${H}`, role: "img" });
  const step = niceStep(ymax);
  for (let v = 0; v <= ymax + 1e-9; v += step) {
    svg.appendChild(el("line", { x1: ml, x2: W - mr, y1: ys(v), y2: ys(v), stroke: "var(--grid)", "stroke-width": 1 }));
    const lab = el("text", { x: ml - 4, y: ys(v) + 3, "text-anchor": "end", "font-size": 9, fill: "var(--muted)" });
    lab.textContent = fmt(v);
    lab.style.fontVariantNumeric = "tabular-nums";
    svg.appendChild(lab);
  }
  for (let s = 0; s <= 4; s++) {
    const lab = el("text", { x: ml + pw * s / 4, y: H - 6, "text-anchor": "middle", "font-size": 9, fill: "var(--muted)" });
    lab.textContent = s + "s";
    svg.appendChild(lab);
  }

  const paths = {};
  for (const [mode] of MODES) {
    const vals = DATA.metrics[metric][R][mode];
    let d = "";
    vals.forEach((v, i) => { d += (i ? "L" : "M") + xs(i).toFixed(1) + " " + ys(v).toFixed(1); });
    const p = el("path", { d, fill: "none", stroke: SERIES_COLOR[mode], "stroke-width": 2, "stroke-linejoin": "round", "stroke-linecap": "round" });
    svg.appendChild(p);
    paths[mode] = vals;
  }

  // 未分离且窗口内写全部超时：等待曲线为 0 是因为没有完成写，加注释避免误读
  if (metric === "write_wait_avg_ms") {
    const to = DATA.metrics["writes_timed_out"][R].nosplit.reduce((a, b) => a + b, 0);
    const done = DATA.metrics["write_wait_avg_ms"][R].nosplit.every(v => v === 0);
    if (to > 0 && done) {
      const note = el("text", { x: ml + pw / 2, y: mt + ph / 2, "text-anchor": "middle", "font-size": 10, fill: "var(--muted)" });
      note.textContent = "写全部超时，无完成写";
      svg.appendChild(note);
    }
  }

  const cross = el("line", { y1: mt, y2: mt + ph, stroke: "var(--baseline)", "stroke-width": 1, visibility: "hidden" });
  svg.appendChild(cross);
  const hit = el("rect", { x: ml, y: mt, width: pw, height: ph, fill: "transparent", tabindex: 0 });
  svg.appendChild(hit);

  const tip = document.createElement("div");
  tip.className = "tip";
  host.appendChild(tip);

  function show(i, px) {
    cross.setAttribute("x1", xs(i)); cross.setAttribute("x2", xs(i));
    cross.setAttribute("visibility", "visible");
    tip.textContent = "";
    const head = document.createElement("div");
    head.className = "t"; head.textContent = "t=" + (t[i] / 1000).toFixed(2) + "s";
    tip.appendChild(head);
    for (const [mode, name] of MODES) {
      const row = document.createElement("div"); row.className = "row";
      const key = document.createElement("span"); key.className = "key"; key.style.borderColor = SERIES_COLOR[mode];
      const nm = document.createElement("span"); nm.textContent = name;
      const v = document.createElement("span"); v.className = "v"; v.textContent = fmt(paths[mode][i]);
      row.append(key, nm, v);
      tip.appendChild(row);
    }
    tip.style.display = "block";
    const rect = host.getBoundingClientRect();
    const x = px !== undefined ? px : (xs(i) / W) * rect.width;
    tip.style.left = Math.min(Math.max(x + 10, 0), rect.width - 130) + "px";
    tip.style.top = "30px";
  }
  function hide() { cross.setAttribute("visibility", "hidden"); tip.style.display = "none"; }
  let idx = 0;
  hit.addEventListener("pointermove", e => {
    const rect = svg.getBoundingClientRect();
    const px = (e.clientX - rect.left) * (W / rect.width);
    idx = Math.max(0, Math.min(n - 1, Math.round((px - ml) / pw * (n - 1))));
    show(idx, e.clientX - rect.left);
  });
  hit.addEventListener("pointerleave", hide);
  hit.addEventListener("focus", () => show(idx));
  hit.addEventListener("blur", hide);
  hit.addEventListener("keydown", e => {
    if (e.key === "ArrowLeft") { idx = Math.max(0, idx - 1); show(idx); e.preventDefault(); }
    if (e.key === "ArrowRight") { idx = Math.min(n - 1, idx + 1); show(idx); e.preventDefault(); }
  });
  host.appendChild(svg);
}

function renderTable(host, metric) {
  const cfg = METRICS.find(m => m.key === metric);
  const det = document.createElement("details");
  const sum = document.createElement("summary");
  sum.textContent = "表格视图：" + cfg.label;
  det.appendChild(sum);
  const table = document.createElement("table");
  const thead = document.createElement("thead");
  const hr = document.createElement("tr");
  const th0 = document.createElement("th"); th0.textContent = "t (s)"; hr.appendChild(th0);
  for (const g of GROUPS) for (const [mode, name] of MODES) {
    const th = document.createElement("th"); th.textContent = "R=" + g + " " + name; hr.appendChild(th);
  }
  thead.appendChild(hr); table.appendChild(thead);
  const tb = document.createElement("tbody");
  DATA.t.forEach((tv, i) => {
    const tr = document.createElement("tr");
    const td = document.createElement("td"); td.textContent = (tv / 1000).toFixed(2); tr.appendChild(td);
    for (const g of GROUPS) for (const [mode] of MODES) {
      const c = document.createElement("td"); c.textContent = fmt(DATA.metrics[metric][g][mode][i]); tr.appendChild(c);
    }
    tb.appendChild(tr);
  });
  table.appendChild(tb);
  det.appendChild(table);
  host.appendChild(det);
}

const charts = document.getElementById("charts");
for (const cfg of METRICS) {
  const label = document.createElement("div");
  label.className = "rowlabel"; label.textContent = cfg.label;
  charts.appendChild(label);
  const grid = document.createElement("div");
  grid.className = "grid";
  for (const g of GROUPS) {
    const panel = document.createElement("div");
    panel.className = "panel";
    const h = document.createElement("h3"); h.textContent = "报表并发 R=" + g;
    panel.appendChild(h);
    grid.appendChild(panel);
    renderPanel(panel, cfg.key, g);
  }
  charts.appendChild(grid);
  renderTable(charts, cfg.key);
}

// 深浅色切换
document.getElementById("themeBtn").addEventListener("click", () => {
  const r = document.documentElement;
  r.dataset.theme = r.dataset.theme === "dark" ? "light" : "dark";
});
</script>
</body>
</html>
"""


def main():
    data = load_series()
    summary = load_summary()
    metrics_js = [{"key": k, "label": label, "ymax": ymax} for k, label, ymax in METRICS]
    notes = "\n".join(f"    <li>{n}</li>" for n in queued_notes())
    html = (TEMPLATE
            .replace("__TILES__", stat_tiles(summary))
            .replace("__NOTES__", notes)
            .replace("__SUMMARY_TABLE__", summary_table(summary))
            .replace("__DATA__", json.dumps(data))
            .replace("__GROUPS__", json.dumps(GROUPS))
            .replace("__METRICS__", json.dumps(metrics_js)))
    out = DIR / "report.html"
    out.write_text(html)
    print(f"wrote {out} ({len(html)} bytes)")


if __name__ == "__main__":
    main()
