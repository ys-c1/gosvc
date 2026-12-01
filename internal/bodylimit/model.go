// Package bodylimit 把「请求体上限」这件事写成可复算的模型与实验：
//
//	解析行为 = 先按上限 L 把报文切成前 L 字节（SliceAtLimit），再交给 JSON 解析器；
//	上限过小（L < 报文全长 M）时报文被切断，结构化解析必然失败。
//
// 包内同时提供：四组 2×2 网格（报文长度 {64,256} KiB × 上限 {32,128} KiB）、
// 真实回环 HTTP 网关记录、慢速连接占用实测、上限—截断率区间反解与日志对账。
// 仅使用 Go 标准库。
package bodylimit

import (
	"encoding/json"
	"fmt"
	"strings"
)

// 字节单位（题面的 KB/MB 按二进制 KiB/MiB 计，与网关/Go 的字节口径一致）。
const (
	KiB int64 = 1024
	MiB int64 = 1024 * KiB
)

// Group 是四组网格中的一格：一条（或一批）长度为 MsgBytes 的合法报文，
// 经过上限为 LimitBytes 的网关。
type Group struct {
	ID         string `json:"id"`
	MsgKiB     int    `json:"msg_kib"`
	LimitKiB   int    `json:"limit_kib"`
	MsgBytes   int64  `json:"msg_bytes"`
	LimitBytes int64  `json:"limit_bytes"`
	Role       string `json:"role"` // 设计意图说明
}

// DefaultGroups 返回题面指定的完整 2×2 网格。
// 顺序与题面列举顺序一致：报文长度先 64 后 256 KiB，上限先 32 后 128 KiB，
// 即 G1=(64,32) G2=(64,128) G3=(256,32) G4=(256,128)。
func DefaultGroups() []Group {
	return []Group{
		{ID: "G1", MsgKiB: 64, LimitKiB: 32, MsgBytes: 64 * KiB, LimitBytes: 32 * KiB,
			Role: "64KiB 合法报文 + 32KiB 紧上限：报文被切一半"},
		{ID: "G2", MsgKiB: 64, LimitKiB: 128, MsgBytes: 64 * KiB, LimitBytes: 128 * KiB,
			Role: "64KiB 合法报文 + 128KiB 松上限：整包通过"},
		{ID: "G3", MsgKiB: 256, LimitKiB: 32, MsgBytes: 256 * KiB, LimitBytes: 32 * KiB,
			Role: "256KiB 最大示例合法报文 + 32KiB 紧上限：只留下 1/8"},
		{ID: "G4", MsgKiB: 256, LimitKiB: 128, MsgBytes: 256 * KiB, LimitBytes: 128 * KiB,
			Role: "256KiB 合法报文 + 128KiB 上限：仍被切去一半"},
	}
}

// Envelope 是示例报文的业务信封；Pad 是用于把报文精确撑到目标长度的填充字段。
type Envelope struct {
	ReqID  string `json:"req_id"`
	Tenant string `json:"tenant"`
	Kind   string `json:"kind"`
	Pad    string `json:"pad"`
	Seq    int    `json:"seq"`
	OK     bool   `json:"ok"`
}

// SampleBody 生成恰好 target 字节、整体合法的 JSON 请求体。
// 填充内容是一长串连续的 'p'：一旦在填充段被切断，JSON 必然处于未闭合状态，
// 解析器一定报语法/EOF 错误——这正是「按上限切片再解析」要观测的行为。
func SampleBody(seq int, target int64) []byte {
	head := fmt.Sprintf(
		`{"req_id":"BL-%04d","tenant":"acme","kind":"body-limit-probe","pad":"`, seq)
	tail := `","seq":1,"ok":true}`
	padLen := target - int64(len(head)+len(tail))
	if padLen < 0 {
		panic(fmt.Sprintf("SampleBody: target=%d 小于信封固定开销 %d", target, len(head)+len(tail)))
	}
	return []byte(head + strings.Repeat("p", int(padLen)) + tail)
}

// SliceAtLimit 是「按上限切片」的纯函数形式：上限 L 只保留前 L 字节；
// 报文不超过 L 时原样返回。边界约定为 M == L 不切（上限允许恰好 L 字节）。
func SliceAtLimit(body []byte, limit int64) []byte {
	if limit < 0 {
		return nil
	}
	if int64(len(body)) <= limit {
		return body
	}
	return body[:limit]
}

// ParseResult 记录一次「切片 → 解析」的完整结果。
type ParseResult struct {
	FullLen  int64  `json:"full_len"`  // 原始报文全长 M
	Limit    int64  `json:"limit"`     // 上限 L
	SeenLen  int64  `json:"seen_len"`  // 实际交给解析器的字节数（min(M,L)）
	Cut      bool   `json:"cut"`       // 是否发生切断（M > L）
	CutBytes int64  `json:"cut_bytes"` // 被切掉的字节数（max(0,M-L)）
	ParseOK  bool   `json:"parse_ok"`  // 切片能否通过 JSON 解析
	ParseErr string `json:"parse_err,omitempty"`
}

// ParseBody 解析已经切好的字节片。
func ParseBody(sliced []byte) ParseResult {
	var env Envelope
	if err := json.Unmarshal(sliced, &env); err != nil {
		return ParseResult{ParseOK: false, ParseErr: err.Error()}
	}
	return ParseResult{ParseOK: true}
}

// ParseSliced 是题面要求的解析行为的直接实现：先按上限切片，再解析切片。
func ParseSliced(body []byte, limit int64) ParseResult {
	full := int64(len(body))
	seen := SliceAtLimit(body, limit)
	pr := ParseBody(seen)
	pr.FullLen = full
	pr.Limit = limit
	pr.SeenLen = int64(len(seen))
	pr.Cut = full > limit
	if pr.Cut {
		pr.CutBytes = full - limit
	}
	return pr
}

// CellEval 是四组网格中一格的确定性解析结果（用该组的标准示例报文）。
type CellEval struct {
	Group Group       `json:"group"`
	Eval  ParseResult `json:"eval"`
}

// EvaluateGrid 对四组各生成一条精确长度的示例报文并做切片解析。
func EvaluateGrid() []CellEval {
	gs := DefaultGroups()
	out := make([]CellEval, 0, len(gs))
	for i, g := range gs {
		body := SampleBody(i+1, g.MsgBytes)
		out = append(out, CellEval{Group: g, Eval: ParseSliced(body, g.LimitBytes)})
	}
	return out
}

// PredictedTrunc 给出一组在 n 条同长报文下的确定性截断次数：
// 切片执行是确定的——只要 M>L，该组每条报文都被切一次；否则一条都不切。
func PredictedTrunc(g Group, n int) int {
	if g.MsgBytes > g.LimitBytes {
		return n
	}
	return 0
}
