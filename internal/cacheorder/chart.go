package cacheorder

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// 图表色板取自 dataviz 技能的已验证参考色（light surface #fcfcfb），
// 两系列相邻对已通过 validate_palette.js 全部门槛（CVD ΔE 24.7 / 正常视觉 33.6）。
const (
	svgSurface  = "#fcfcfb"
	svgInk      = "#0b0b0b"
	svgInk2     = "#52514e"
	svgMuted    = "#898781"
	svgGrid     = "#e1e0d9"
	svgBaseline = "#c3c2b7"
	svgTrue     = "#2a78d6" // 真实不一致片段（地面真相）
	svgRecon    = "#eb6834" // 对账记录
)

// chartShort 是 x 轴上每组的两行短标签（控制在 92px 类带宽度内）。
var chartShort = map[GroupID][2]string{
	G1DeleteThenDB:      {"删缓存后写库", "τ1 读回填"},
	G2DBThenDeleteRetry: {"写库后删缓存", "τ3 删除重试"},
	G3DBThenSet:         {"写库后写缓存", "τ2 写后回填"},
	G4DBThenDeleteRecon: {"写库后删缓存", "τ4 周期对账"},
}

// WriteChartSVG 生成主比对图：两个面板（C=10 / C=1000），
// 每组两根柱：真实不一致片段数 vs 对账记录数。
func WriteChartSVG(path string, cells []*CellResult) error {
	byC := map[int][]*CellResult{10: nil, 1000: nil}
	for _, r := range cells {
		byC[r.Config.Concurrency] = append(byC[r.Config.Concurrency], r)
	}
	for c := range byC {
		// 按 Groups 固定顺序排列，避免 map 遍历抖动。
		sorted := make([]*CellResult, 0, len(byC[c]))
		for _, g := range Groups {
			for _, r := range byC[c] {
				if r.Group.ID == g.ID {
					sorted = append(sorted, r)
				}
			}
		}
		byC[c] = sorted
	}

	var s strings.Builder
	s.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" width="1000" height="612" viewBox="0 0 1000 612" role="img" aria-label="四组双写顺序在并发10与1000下的真实不一致片段数与对账记录数对比">`)
	s.WriteString(fmt.Sprintf(`<rect width="1000" height="612" fill="%s"/>`, svgSurface))
	s.WriteString(`<style>text{font-family:system-ui,-apple-system,"Segoe UI","PingFang SC","Microsoft YaHei",sans-serif}` +
		`.num{font-variant-numeric:tabular-nums}</style>`)
	s.WriteString(`<title>四组双写顺序：真实不一致片段 vs 对账记录</title>`)
	s.WriteString(`<desc>左面板并发客户端 C=10，右面板 C=1000；蓝柱为仿真地面真相台账的不一致片段条数，橙柱为周期对账器写出的对账记录条数。TTL=60s，对账周期 5s，主实验种子 20261203。</desc>`)

	// 标题与副标题。
	s.WriteString(text(64, 38, 21, 700, svgInk, "缓存—数据库双写四组顺序：不一致片段条数 vs 对账记录条数"))
	s.WriteString(text(64, 64, 12.5, 400, svgInk2, "主实验固定种子 20261203 · 缓存 TTL=60s · 对账扫描周期 5s · 虚拟时钟离散事件模拟（明细见 episodes.csv / reconcile_records.csv）"))

	// 图例（两系列，>=2 系列必须有图例；柱顶另有直接数值标签，身份不靠颜色 alone）。
	s.WriteString(legendSwatch(64, 86, svgTrue))
	s.WriteString(text(88, 98, 13, 500, svgInk, "真实不一致片段（地面真相）"))
	s.WriteString(legendSwatch(430, 86, svgRecon))
	s.WriteString(text(454, 98, 13, 500, svgInk, "对账记录（扫描发现并回填）"))

	panelX := []float64{64, 534}
	for pi, c := range []int{10, 1000} {
		xs := panelX[pi]
		rs := byC[c]
		maxV := 0
		for _, r := range rs {
			maxV = maxInt(maxV, r.Summary.TrueEpisodes, r.Summary.ReconRecords)
		}
		ticks, niceMax := niceTicks(maxV)
		plotL := xs + 46
		plotR := xs + 414
		plotTop := 140.0
		plotBottom := 462.0
		plotH := plotBottom - plotTop

		// 面板标题。
		s.WriteString(text(plotL, 126, 15, 700, svgInk, fmt.Sprintf("并发 C = %d 个读客户端", c)))
		s.WriteString(textf(plotR, 126, 11.5, 400, svgMuted, "end", "每组独立运行"))

		// 网格与 y 轴刻度。
		for _, tk := range ticks {
			y := plotBottom - float64(tk)/float64(niceMax)*plotH
			s.WriteString(line(plotL, y, plotR, y, svgGrid, 1))
			s.WriteString(textf(plotL-9, y+4, 11, 400, svgMuted, "end", fmt.Sprintf("%d", tk)))
		}
		s.WriteString(line(plotL, plotBottom, plotR, plotBottom, svgBaseline, 1.4))

		// 四组类别。
		band := (plotR - plotL) / 4
		bw := 25.0
		pairGap := 6.0
		for gi, r := range rs {
			cx := plotL + band*float64(gi) + band/2
			vTrue := r.Summary.TrueEpisodes
			vRecon := r.Summary.ReconRecords
			hTrue := float64(vTrue) / float64(niceMax) * plotH
			hRecon := float64(vRecon) / float64(niceMax) * plotH
			xTrue := cx - pairGap/2 - bw
			xRecon := cx + pairGap/2

			s.WriteString(roundedBar(xTrue, plotBottom-hTrue, bw, hTrue, 3, svgTrue))
			s.WriteString(roundedBar(xRecon, plotBottom-hRecon, bw, hRecon, 3, svgRecon))

			// 柱顶数值（0 也标注，避免“看不见”被误读为缺失）。
			lyT := plotBottom - hTrue - 7
			if vTrue == 0 {
				lyT = plotBottom - 7
			}
			s.WriteString(barLabel(xTrue+bw/2, lyT, fmt.Sprintf("%d", vTrue)))
			lyR := plotBottom - hRecon - 7
			if vRecon == 0 {
				lyR = plotBottom - 7
			}
			s.WriteString(barLabel(xRecon+bw/2, lyR, fmt.Sprintf("%d", vRecon)))

			// x 轴组标签（编码 + 顺序 + 触发点，三行）。
			short := chartShort[r.Group.ID]
			s.WriteString(textf(cx, plotBottom+22, 13, 700, svgInk, "middle", r.Group.Code))
			s.WriteString(textf(cx, plotBottom+42, 11, 400, svgInk2, "middle", short[0]))
			s.WriteString(textf(cx, plotBottom+60, 10.5, 400, svgMuted, "middle", short[1]))
		}
	}

	// 页脚说明。
	s.WriteString(line(64, 556, 954, 556, svgGrid, 1))
	s.WriteString(text(64, 578, 11.5, 400, svgMuted,
		"占比偏差 =（对账记录数 − 真实片段数）/ 真实片段数；对账器每 5s 扫描并立即回填，短于扫描间隔的毫秒级窗口不会产生对账记录。"))
	s.WriteString(text(64, 596, 11.5, 400, svgMuted,
		"两组并发使用同一套延迟/失败参数与同构工作负载；多种子复制统计见 sweep_stats.csv 与 REPORT.md。"))
	s.WriteString(`</svg>`)

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(s.String()), 0o644)
}

// niceTicks 给出 0..max 内“好看”的刻度与上限（1/2/5×10^k 步长，约 4 个间隔）。
func niceTicks(max int) ([]int, int) {
	if max <= 0 {
		return []int{0, 1}, 1
	}
	rawStep := float64(max) / 4.0
	pow := math.Pow(10, math.Floor(math.Log10(rawStep)))
	norm := rawStep / pow
	var mult float64
	switch {
	case norm <= 1:
		mult = 1
	case norm <= 2:
		mult = 2
	case norm <= 5:
		mult = 5
	default:
		mult = 10
	}
	stepV := int(mult * pow)
	niceMax := ((max + stepV - 1) / stepV) * stepV
	var ticks []int
	for v := 0; v <= niceMax; v += stepV {
		ticks = append(ticks, v)
	}
	return ticks, niceMax
}

// barLabel 是柱顶直接数值标签：居中、等宽数字、次要墨色。
func barLabel(x, y float64, content string) string {
	return fmt.Sprintf(
		`<text x="%.1f" y="%.1f" font-size="11.5" font-weight="700" fill="%s" text-anchor="middle" class="num">%s</text>`,
		x, y, svgInk2, esc(content))
}

func maxInt(xs ...int) int {
	m := 0
	for _, x := range xs {
		if x > m {
			m = x
		}
	}
	return m
}

func esc(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}

func text(x, y float64, size float64, weight int, fill, content string) string {
	return textf(x, y, size, weight, fill, "start", content)
}

func textf(x, y float64, size float64, weight int, fill, anchor, content string) string {
	return fmt.Sprintf(
		`<text x="%.1f" y="%.1f" font-size="%.1f" font-weight="%d" fill="%s" text-anchor="%s">%s</text>`,
		x, y, size, weight, fill, anchor, esc(content))
}

func line(x1, y1, x2, y2 float64, stroke string, width float64) string {
	return fmt.Sprintf(`<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="%s" stroke-width="%.1f"/>`,
		x1, y1, x2, y2, stroke, width)
}

func legendSwatch(x, y float64, fill string) string {
	return fmt.Sprintf(`<rect x="%.0f" y="%.0f" width="15" height="15" rx="3" fill="%s"/>`, x, y, fill)
}

// roundedBar 画顶部圆角、底部贴基线的柱（避免 rect 四角圆角导致基线处空隙）。
func roundedBar(x, y, w, h, r float64, fill string) string {
	if h <= 0 {
		// 零高度：画一条 2px 的基线色小标记？不画柱，数值标签已在基线上方。
		return ""
	}
	if h < 2*r {
		r = h / 2
	}
	bottom := y + h
	d := fmt.Sprintf(
		"M %.1f %.1f L %.1f %.1f Q %.1f %.1f %.1f %.1f L %.1f %.1f Q %.1f %.1f %.1f %.1f L %.1f %.1f L %.1f %.1f Z",
		x, bottom, // 左下
		x, y+r, // 左边到圆角起点
		x, y, x+r, y, // 左上圆角
		x+w-r, y, // 顶边
		x+w, y, x+w, y+r, // 右上圆角
		x+w, bottom, // 右边到底
		x, bottom) // 底边闭合
	return fmt.Sprintf(`<path d="%s" fill="%s"/>`, d, fill)
}
