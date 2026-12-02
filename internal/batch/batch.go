// Package batch 定义批量导入的返回码与结果结构契约。
//
// 核心约束：一次批量导入调用的结果空间被划分为且仅被划分为四个互斥分类，
// 每个分类对应唯一一条「返回码 + 响应结构 + 调用方动作」映射，
// 即映射集合的基数等于结果分类数（|M| = |C| = 4），不允许一个码压平多个分类。
//
//	CatAllOK     全部成功（failed == 0）              -> 200 BatchResult{succeeded}
//	CatPartial   部分成功（0 < succeeded < total）   -> 207 BatchResult{partial}
//	CatAllFailed  全部失败（succeeded == 0，请求已逐项处理） -> 422 BatchResult{failed}
//	CatRejected  请求级拒绝（未进入逐项处理：400/401/429/5xx…）-> ErrorEnvelope
package batch

import (
	"encoding/json"
	"errors"
	"fmt"

	"gosvc/internal/model"
)

// 契约版本与响应 schema 名。
const (
	SchemaBatchResult = "gosvc.batch/v1"
	SchemaErrorEnvelope = "gosvc.error/v1"

	// MaxBatchSize 是单批记录数上限（示例批次均为 100 条）。
	MaxBatchSize = 1000
)

// 标准返回码。CatRejected 是一个分类，其具体码由中间件/入口校验给出，
// 规范码取 400，码族见 Mapping.CodeFamily。
const (
	CodeAllOK      = 200
	CodePartial    = 207 // Multi-Status：逐项结果异构
	CodeAllFailed  = 422 // Unprocessable Entity：整批每条记录都不可处理
	CodeRejected   = 400 // 请求级拒绝的规范码；实测族含 400/401/403/429/500
)

var (
	// ErrEmptyBatch 批次没有记录。
	ErrEmptyBatch = errors.New("批次为空")
	// ErrBatchTooLarge 批次超过上限。
	ErrBatchTooLarge = fmt.Errorf("批次超过上限 %d 条", MaxBatchSize)
)

// Category 是批量导入调用的结果分类。
type Category int

const (
	CatAllOK Category = iota + 1
	CatPartial
	CatAllFailed
	CatRejected
)

// Categories 按映射表顺序返回全部结果分类。
func Categories() []Category {
	return []Category{CatAllOK, CatPartial, CatAllFailed, CatRejected}
}

// String 返回分类的机器可读名。
func (c Category) String() string {
	switch c {
	case CatAllOK:
		return "all_ok"
	case CatPartial:
		return "partial"
	case CatAllFailed:
		return "all_failed"
	case CatRejected:
		return "rejected"
	default:
		return "unknown"
	}
}

// Label 返回中文分类名。
func (c Category) Label() string {
	switch c {
	case CatAllOK:
		return "全部成功"
	case CatPartial:
		return "部分成功"
	case CatAllFailed:
		return "全部失败"
	case CatRejected:
		return "请求级拒绝"
	default:
		return "未知"
	}
}

// Mapping 是一条「结果分类 -> 返回码 + 结果结构 + 调用方动作」映射。
type Mapping struct {
	Category     Category `json:"category"`
	CategoryName string   `json:"category_name"`
	Code         int      `json:"code"`          // 规范返回码
	CodeFamily   string   `json:"code_family,omitempty"` // CatRejected 的实际码族
	HTTPStatus   string   `json:"http_status"`
	Schema       string   `json:"schema"`        // 响应体结构名
	Outcome      string   `json:"outcome"`       // BatchResult.outcome 取值
	CallerAction string   `json:"caller_action"` // 调用方据此采取的动作
	Retryable    bool     `json:"retryable"`     // 该分类下整批调用是否可原样重试
}

// MappingSet 返回完整映射集合。映射数恒等于结果分类数 4，且一一对应。
func MappingSet() []Mapping {
	return []Mapping{
		{
			Category: CatAllOK, CategoryName: CatAllOK.Label(),
			Code: CodeAllOK, HTTPStatus: "OK",
			Schema: SchemaBatchResult, Outcome: "succeeded",
			CallerAction: "登记批次完成，不重试；按 record_key 归档",
			Retryable:    false,
		},
		{
			Category: CatPartial, CategoryName: CatPartial.Label(),
			Code: CodePartial, HTTPStatus: "Multi-Status",
			Schema: SchemaBatchResult, Outcome: "partial",
			CallerAction: "按 failures[].record_key 只重试 retryable=true 的失败项（稳定键 + upsert），不重跑成功项",
			Retryable:    true,
		},
		{
			Category: CatAllFailed, CategoryName: CatAllFailed.Label(),
			Code: CodeAllFailed, HTTPStatus: "Unprocessable Entity",
			Schema: SchemaBatchResult, Outcome: "failed",
			CallerAction: "按 failures[].code 定位系统性原因（配置/引用/字段），修复后用同一 batch_id 幂等整批重投",
			Retryable:    false,
		},
		{
			Category: CatRejected, CategoryName: CatRejected.Label(),
			Code: CodeRejected, CodeFamily: "400|401|403|429|500",
			HTTPStatus: "Bad Request（码族随中间件）",
			Schema: SchemaErrorEnvelope, Outcome: "rejected",
			CallerAction: "请求未执行：401/403 修凭证，429 退避后用同一 batch 幂等键重试，400 改请求，5xx 可幂等重试整个请求",
			Retryable:    true,
		},
	}
}

// MappingFor 返回某分类的唯一映射。
func MappingFor(c Category) (Mapping, bool) {
	for _, m := range MappingSet() {
		if m.Category == c {
			return m, true
		}
	}
	return Mapping{}, false
}

// CodeFor 返回某分类的规范返回码。
func CodeFor(c Category) int {
	m, ok := MappingFor(c)
	if !ok {
		return 500
	}
	return m.Code
}

// ItemResult 是单条记录的处理结果。
type ItemResult struct {
	Index     int    `json:"index"`
	RecordKey string `json:"record_key"`
	Status    string `json:"status"` // ok | failed
	Code      string `json:"code,omitempty"`
	Message   string `json:"message,omitempty"`
	Retryable bool   `json:"retryable,omitempty"`
}

// Failure 是失败项的结构化明细（与 ItemResult 中 failed 项同构，便于调用方直接消费）。
type Failure struct {
	Index     int    `json:"index"`
	RecordKey string `json:"record_key"`
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

// Result 是 BatchResult 结构（M1/M2/M3 共用，靠 outcome 与码区分分类）。
type Result struct {
	Schema    string       `json:"schema"`
	BatchID   string       `json:"batch_id"`
	RequestID string       `json:"request_id,omitempty"`
	Outcome   string       `json:"outcome"` // succeeded | partial | failed
	Total     int          `json:"total"`
	Succeeded int          `json:"succeeded"`
	Failed    int          `json:"failed"`
	Items     []ItemResult `json:"items,omitempty"`
	Failures  []Failure    `json:"failures,omitempty"`
}

// ErrorBody 是 ErrorEnvelope 的错误体。
type ErrorBody struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id,omitempty"`
	Retryable bool   `json:"retryable"`
}

// ErrorEnvelope 是请求级拒绝（M4）的响应结构。
type ErrorEnvelope struct {
	Schema string    `json:"schema"`
	Error  ErrorBody `json:"error"`
}

// ValidateRequest 校验批次信封：非空且不超上限。
func ValidateRequest(total int) error {
	if total <= 0 {
		return ErrEmptyBatch
	}
	if total > MaxBatchSize {
		return ErrBatchTooLarge
	}
	return nil
}

// Classify 按计数把「已逐项处理完」的批次分到三个处理类之一。
// Rejected 不经过这里——它由中间件/入口在校验阶段产生。
func Classify(total, succeeded int) (Category, error) {
	if err := ValidateRequest(total); err != nil {
		return CatRejected, err
	}
	if succeeded < 0 || succeeded > total {
		return CatRejected, fmt.Errorf("成功数 %d 越界（total=%d）", succeeded, total)
	}
	switch {
	case succeeded == total:
		return CatAllOK, nil
	case succeeded == 0:
		return CatAllFailed, nil
	default:
		return CatPartial, nil
	}
}

// NewResult 由逐项结果构造 BatchResult，并自动计数、分类、填 outcome。
func NewResult(batchID string, items []ItemResult) (*Result, Category) {
	r := &Result{
		Schema:  SchemaBatchResult,
		BatchID: batchID,
		Total:   len(items),
		Items:   items,
	}
	for _, it := range items {
		if it.Status == "ok" {
			r.Succeeded++
			continue
		}
		r.Failed++
		r.Failures = append(r.Failures, Failure{
			Index:     it.Index,
			RecordKey: it.RecordKey,
			Code:      it.Code,
			Message:   it.Message,
			Retryable: it.Retryable,
		})
	}
	cat, _ := Classify(r.Total, r.Succeeded)
	m, _ := MappingFor(cat)
	r.Outcome = m.Outcome
	return r, cat
}

// EncodeResult 序列化 BatchResult 并返回映射后的返回码。
func EncodeResult(r *Result) (int, []byte, error) {
	cat, err := Classify(r.Total, r.Succeeded)
	if err != nil {
		return CodeRejected, nil, err
	}
	body, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return 500, nil, err
	}
	return CodeFor(cat), body, nil
}

// HTTPErrorCode 把中间件 HTTP 码映射为机器可读错误码。
func HTTPErrorCode(httpCode int) string {
	switch httpCode {
	case 400:
		return "BAD_REQUEST"
	case 401:
		return "UNAUTHORIZED"
	case 403:
		return "FORBIDDEN"
	case 404:
		return "NOT_FOUND"
	case 429:
		return "RATE_LIMITED"
	case 500:
		return "INTERNAL_ERROR"
	case 503:
		return "SERVICE_UNAVAILABLE"
	default:
		return "ERROR"
	}
}

// EncodeError 构造 ErrorEnvelope 并返回原 HTTP 码（M4 码族）。
func EncodeError(httpCode int, message, requestID string, retryable bool) (int, []byte, error) {
	e := ErrorEnvelope{
		Schema: SchemaErrorEnvelope,
		Error: ErrorBody{
			Code:      HTTPErrorCode(httpCode),
			Message:   message,
			RequestID: requestID,
			Retryable: retryable,
		},
	}
	body, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return 500, nil, err
	}
	return httpCode, body, nil
}

// Respond 把 BatchResult 写进服务上下文（对接 api.App / model.Ctx）。
func Respond(c *model.Ctx, r *Result) {
	code, body, err := EncodeResult(r)
	if err != nil {
		code, body, _ = EncodeError(400, err.Error(), c.Get("req_id"), false)
	}
	c.Resp.Code = code
	c.Resp.Body = body
}

// RespondError 把 ErrorEnvelope 写进服务上下文。
func RespondError(c *model.Ctx, httpCode int, message string, retryable bool) {
	code, body, err := EncodeError(httpCode, message, c.Get("req_id"), retryable)
	if err != nil {
		c.Abort(500)
		return
	}
	c.Resp.Code = code
	c.Resp.Body = body
}
