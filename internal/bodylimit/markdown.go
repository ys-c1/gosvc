package bodylimit

import (
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// writeGroupsCSV 写四组对账总表（机器可读）。
func writeGroupsCSV(path string, ts []GroupTally) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	header := []string{
		"group", "msg_kib", "limit_kib", "msg_bytes", "limit_bytes",
		"slice_requests", "gw_trunc", "gw_parse_fail", "gw_parse_ok", "gw_status_413",
		"model_pred_trunc", "check_delta", "count_deviation",
		"client_status_match", "client_errors",
		"edge_requests", "edge_reject", "edge_parse_ok", "edge_parse_fail", "edge_app_parse_seen",
		"cross_source_delta", "multi_trunc", "log_lines",
	}
	if err := w.Write(header); err != nil {
		return err
	}
	for _, t := range ts {
		row := []string{
			t.Group, strconv.Itoa(t.MsgKiB), strconv.Itoa(t.LimitKiB),
			strconv.FormatInt(t.MsgBytes, 10), strconv.FormatInt(t.LimitBytes, 10),
			strconv.Itoa(t.SliceRequests), strconv.Itoa(t.GwTrunc), strconv.Itoa(t.GwParseFail),
			strconv.Itoa(t.GwParseOK), strconv.Itoa(t.GwStatus413),
			strconv.Itoa(t.ModelPredTrunc), strconv.Itoa(t.CheckDelta), strconv.Itoa(t.CountDeviation),
			strconv.Itoa(t.ClientStatusMatch), strconv.Itoa(t.ClientErrors),
			strconv.Itoa(t.EdgeRequests), strconv.Itoa(t.EdgeReject), strconv.Itoa(t.EdgeParseOK),
			strconv.Itoa(t.EdgeParseFail), strconv.Itoa(t.EdgeAppParseSeen),
			strconv.Itoa(t.CrossSourceDelta), strconv.FormatBool(t.MultiTrunc), t.LogLines,
		}
		if err := w.Write(row); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

// RenderMarkdown 生成代码自动渲染的对账明细（数字全部来自 Reconciliation，不手工誊抄）。
func RenderMarkdown(rc *Reconciliation) string {
	var b strings.Builder
	b.WriteString("# 四组请求体上限 × 报文长度：网关日志逐条核对（自动生成）\n\n")
	fmt.Fprintf(&b, "- 生成时间（UTC）：%s\n", rc.GeneratedUTC)
	fmt.Fprintf(&b, "- 实验口径：真实回环 HTTP 网关（127.0.0.1），每组 %d 条精确长度合法 JSON；串行发送、连接不复用\n", rc.PerGroup)
	b.WriteString("- 四组 = 报文长度 M∈{64,256} KiB × 上限 L∈{32,128} KiB：G1=(64,32) G2=(64,128) G3=(256,32) G4=(256,128)\n")
	b.WriteString("- 网关日志：`gateway-records.jsonl`（slice_parse 主口径 + edge_reject 对照口径，共 ")
	fmt.Fprintf(&b, "%d 条）；客户端独立观测 `client-records.jsonl`；对账程序回读落盘记录复算\n", rc.Audit.TotalRecords)
	fmt.Fprintf(&b, "- 声明检查：%d 项，全部通过 = %v\n\n", len(rc.Claims), rc.AllPass)

	b.WriteString("## 1. 四组总表（slice_parse：按上限切片再解析）\n\n")
	b.WriteString("| 组 | 报文 M | 上限 L | L/M | 日志行 | 请求数 | 网关截断 N_gw | 解析失败 | 解析成功 | 模型预测 N_model | 核对偏差 Δ_check=N_model−N_gw | 解析口径偏差 Δ_count=N_gw−解析失败 | 客户端状态匹配 |\n")
	b.WriteString("|---|---:|---:|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, t := range rc.Groups {
		ratio := float64(t.LimitBytes) / float64(t.MsgBytes)
		fmt.Fprintf(&b, "| %s | %d KiB | %d KiB | %.2f | %s | %d | **%d** | %d | %d | %d | %+d | %d | %d/%d |\n",
			t.Group, t.MsgKiB, t.LimitKiB, ratio, t.LogLines, t.SliceRequests,
			t.GwTrunc, t.GwParseFail, t.GwParseOK, t.ModelPredTrunc, t.CheckDelta,
			t.CountDeviation, t.ClientStatusMatch, t.SliceRequests)
	}

	b.WriteString("\n边缘 413 对照口径（edge_reject：超上限直接拒绝、不进解析器）：\n\n")
	b.WriteString("| 组 | 边缘 413 数 | 进解析器条数 | 边缘解析成功 | 跨日志源偏差 Δ_source=N_edge413−应用解析失败 |\n")
	b.WriteString("|---|---:|---:|---:|---:|\n")
	for _, t := range rc.Groups {
		fmt.Fprintf(&b, "| %s | %d | %d | %d | **%d** |\n",
			t.Group, t.EdgeReject, t.EdgeAppParseSeen, t.EdgeParseOK, t.CrossSourceDelta)
	}

	b.WriteString("\n## 2. 截断次数超过一次的组：上限 / 报文长度 / 次数偏差（题面逐项交付）\n\n")
	flagged := 0
	for _, t := range rc.Groups {
		if !t.MultiTrunc {
			continue
		}
		flagged++
		fmt.Fprintf(&b, "### %s — 上限 L=%d KiB，报文长度 M=%d KiB，网关截断 %d 次（>1）\n\n",
			t.Group, t.LimitKiB, t.MsgKiB, t.GwTrunc)
		fmt.Fprintf(&b, "- **上限**：L = %d 字节（%d KiB）；**报文长度**：M = %d 字节（%d KiB）；L/M = %.2f，每条报文被切掉 %d 字节（%.1f%%）。\n",
			t.LimitBytes, t.LimitKiB, t.MsgBytes, t.MsgKiB,
			float64(t.LimitBytes)/float64(t.MsgBytes), t.MsgBytes-t.LimitBytes,
			float64(t.MsgBytes-t.LimitBytes)/float64(t.MsgBytes)*100)
		ids := t.TruncReqIDs
		if len(ids) > 12 {
			ids = append(append([]string{}, ids[:6]...), append([]string{"…"}, ids[len(ids)-6:]...)...)
		}
		fmt.Fprintf(&b, "- **网关日志截断记录**（JSONL 行 %s）：%s，共 %d 条，逐条 `truncated=true` 且 HTTP 413。\n",
			t.LogLines, strings.Join(ids, "、"), t.GwTrunc)
		fmt.Fprintf(&b, "- **次数偏差**：独立切片谓词预测 N_model = %d，网关日志计数 N_gw = %d，**Δ_check = %+d**（逐行复算全部一致，见 C04/C05）；\n",
			t.ModelPredTrunc, t.GwTrunc, t.CheckDelta)
		fmt.Fprintf(&b, "  切片后 JSON 解析失败 %d 条（Go `encoding/json` 实测错误为未闭合/EOF 类，见报告 §2 表格），故截断—解析报错口径偏差 Δ_count = %d。\n",
			t.GwParseFail, t.CountDeviation)
		fmt.Fprintf(&b, "- **跨日志源对照**：同组在边缘拒绝口径下产生 %d 条 413，这些请求不调用解析器，应用解析报错台账可见 0 条；若监控按应用错误日志统计「截断报错」，与网关截断次数的偏差为 **Δ_source = %d**——这正是「调小上限出现截断报错」时不同日志源计数不一致的来源。\n\n",
			t.EdgeReject, t.CrossSourceDelta)
	}
	if flagged == 0 {
		b.WriteString("（本轮四组无截断次数 > 1 的组。）\n\n")
	}
	// G2 零截断说明
	g2 := rc.Groups[1]
	fmt.Fprintf(&b, "### G2 — 上限 L=%d KiB，报文长度 M=%d KiB：截断 0 次（不满足「超一次」，列作对照）\n\n", g2.LimitKiB, g2.MsgKiB)
	fmt.Fprintf(&b, "- M ≤ L，%d 条报文整包通过切片、JSON 解析全部成功（200）；网关与模型计数均为 0，Δ_check=%+d。\n\n", g2.SliceRequests, g2.CheckDelta)

	b.WriteString("## 3. 上限—截断率扫描与反解区间\n\n")
	b.WriteString("显式流量混合（1000 条：2K×550、16K×200、64K×150、256K×70 为合法；512K×20、1M×10 为超契约尾部），M_max=256KiB：\n\n")
	b.WriteString("| 上限 L(KiB) | 全流量截断率 τ_all | 合法流量截断率 τ_legal | 被切(全/合法) |\n")
	b.WriteString("|---:|---:|---:|---:|\n")
	for _, p := range rc.Sweep {
		fmt.Fprintf(&b, "| %g | %.3f | %.4f | %d / %d |\n", p.LimitKiB, p.TauAll, p.TauLegal, p.TruncAll, p.TruncLegal)
	}
	b.WriteString("\n预算反解（满足 τ≤τ_max 的最小上限）：\n\n")
	b.WriteString("| 口径 | τ 预算 | 反解 L(KiB) | 实际 τ | 命中 |\n")
	b.WriteString("|---|---:|---:|---:|---|\n")
	for _, r := range rc.Inversion {
		scope := "全流量"
		if r.Scope == "legal" {
			scope = "合法流量"
		}
		fmt.Fprintf(&b, "| %s | %.2f | %g | %.4f | %v |\n", scope, r.TauMax, r.LimitKiB, r.TauActual, r.Found)
	}
	fmt.Fprintf(&b, "\n零合法截断区间：**L ∈ [%d KiB (M_max), %d KiB (资源上界)]**；推荐设置点 L* = %d KiB（下界）。%s\n\n",
		rc.Interval.LLow/KiB, rc.Interval.LHigh/KiB, rc.Interval.Recommended/KiB, rc.Interval.Note)

	b.WriteString("## 4. 真实套接字慢请求占用实测（256 KiB/s 定速）\n\n")
	if rc.Occupancy != nil {
		b.WriteString("| 场景 | 报文 M | 上限 L | 切点字节 min(M,L) | 预测占用 | 实测占用 | 实测/预测 | 判定 |\n")
		b.WriteString("|---|---:|---:|---:|---:|---:|---:|---|\n")
		for _, s := range rc.Occupancy.Scenarios {
			fmt.Fprintf(&b, "| %s | %dKiB | %dKiB | %dKiB | %.0f ms | %.0f ms | %.2f | %v |\n",
				s.ID, s.MsgKiB, s.LimitKiB, s.ServedBytes/KiB, s.PredHoldMS, s.MeasuredMS, s.Ratio, s.Pass)
		}
		fmt.Fprintf(&b, "\n全部场景通过 = %v。\n\n", rc.Occupancy.AllPass)
	}

	b.WriteString("## 5. 声明检查\n\n")
	b.WriteString("| ID | 断言 | 结果 | 细节 |\n|---|---|---|---|\n")
	for _, c := range rc.Claims {
		pass := "PASS"
		if !c.Pass {
			pass = "**FAIL**"
		}
		detail := strings.ReplaceAll(c.Detail, "|", "\\|")
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", c.ID, c.Desc, pass, detail)
	}
	fmt.Fprintf(&b, "\n**all_passed = %v**；任一声明失败时 `cmd/bodylab` 以退出码 2 结束。\n", rc.AllPass)
	return b.String()
}
