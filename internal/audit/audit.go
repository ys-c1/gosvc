// Package audit 记审计事件、做字段脱敏，并在写入失败时降级计数。
package audit

import (
	"strings"

	"gosvc/internal/model"
)

// Event 是一条审计事件。
type Event struct {
	// Kind 是记录分级（security/financial/operation）；
	// 留空时由落地侧按 operation 处理。
	Kind   Kind
	Actor  string
	Action string
	Target string
	Extra  map[string]string
}

// Sink 是审计落地函数。
type Sink func(Event) error

// Recorder 记录审计并统计失败。
type Recorder struct {
	sink  Sink
	fail  int
	total int
}

// New 建记录器。
func New(sink Sink) (*Recorder, error) {
	if sink == nil {
		return nil, model.ErrBadRequest
	}
	return &Recorder{sink: sink}, nil
}

// Record 写一条审计，返回是否成功。
func (r *Recorder) Record(e Event) bool {
	r.total++
	if e.Actor == "" || e.Action == "" {
		r.fail++
		return false
	}
	if err := r.sink(e); err != nil {
		r.fail++
		return false
	}
	return true
}

// Stats 返回总数与失败数。
func (r *Recorder) Stats() (int, int) { return r.total, r.fail }

// Mask 对敏感字段做中段遮挡：长度不足四时整体遮挡。
func Mask(v string) string {
	n := len([]rune(v))
	if n == 0 {
		return ""
	}
	if n <= 4 {
		return strings.Repeat("*", n)
	}
	rs := []rune(v)
	keep := 2
	out := make([]rune, 0, n)
	out = append(out, rs[:keep]...)
	out = append(out, []rune(strings.Repeat("*", n-2*keep))...)
	out = append(out, rs[n-keep:]...)
	return string(out)
}

// MaskFields 对指定字段脱敏，返回新事件。
func MaskFields(e Event, fields []string) Event {
	if len(e.Extra) == 0 {
		return e
	}
	cp := Event{Kind: e.Kind, Actor: e.Actor, Action: e.Action, Target: e.Target, Extra: map[string]string{}}
	for k, v := range e.Extra {
		cp.Extra[k] = v
	}
	for _, f := range fields {
		if v, ok := cp.Extra[f]; ok {
			cp.Extra[f] = Mask(v)
		}
	}
	return cp
}
