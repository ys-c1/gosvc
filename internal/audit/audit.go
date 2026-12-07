// Package audit 记审计事件、做字段脱敏，并在写入失败时降级计数。
package audit

import (
	"sort"
	"strings"

	"gosvc/internal/model"
)

// SoDConflictKey 是同一执行人兼任多个互斥角色时写入 Extra 的留痕键。
const SoDConflictKey = "sod_conflict"

// Event 是一条审计事件。
type Event struct {
	Actor  string
	Action string
	Target string
	// Roles 记录本次业务事务中各角色的实际执行人：角色 -> 执行人。
	// 同一执行人出现在多个角色里（如申请人==审批人）不会被静默放行，
	// RecordTx 会自动打上 SoDConflictKey 留痕标记。
	Roles map[string]string
	Extra map[string]string
}

// Sink 是审计落地函数。
type Sink func(Event) error

// TxCtx 是事务式落地：一批事件要么全写、要么全不写，由 sink 实现保证原子性。
type TxCtx func([]Event) error

// Recorder 记录审计并统计失败。
type Recorder struct {
	sink   Sink
	sinkTx TxCtx
	fail   int
	total  int
}

// New 建记录器。
func New(sink Sink) (*Recorder, error) {
	if sink == nil {
		return nil, model.ErrBadRequest
	}
	return &Recorder{sink: sink}, nil
}

// NewTx 建带事务式落地的记录器。sinkTx 可为 nil，此时退化为逐条写入。
func NewTx(sink Sink, sinkTx TxCtx) (*Recorder, error) {
	if sink == nil {
		return nil, model.ErrBadRequest
	}
	return &Recorder{sink: sink, sinkTx: sinkTx}, nil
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

// SoDConflicts 反查角色兼任：返回 执行人 -> 其兼任的角色列表（仅保留兼任数>=2 的）。
func SoDConflicts(roles map[string]string) map[string][]string {
	actorRoles := map[string][]string{}
	for role, actor := range roles {
		actorRoles[actor] = append(actorRoles[actor], role)
	}
	for actor, rs := range actorRoles {
		if len(rs) < 2 {
			delete(actorRoles, actor)
			continue
		}
		sort.Strings(rs)
		actorRoles[actor] = rs
	}
	return actorRoles
}

// markSoD 给兼任事件打留痕标记，返回是否存在兼任。
func markSoD(e *Event) bool {
	conflicts := SoDConflicts(e.Roles)
	if len(conflicts) == 0 {
		return false
	}
	if e.Extra == nil {
		e.Extra = map[string]string{}
	}
	parts := make([]string, 0, len(conflicts))
	actors := make([]string, 0, len(conflicts))
	for actor := range conflicts {
		actors = append(actors, actor)
	}
	sort.Strings(actors)
	for _, actor := range actors {
		parts = append(parts, actor+"=" + strings.Join(conflicts[actor], "+"))
	}
	// 已有标记时保留历史并追加，不能覆盖掉兼任事实。
	if prev := e.Extra[SoDConflictKey]; prev != "" {
		e.Extra[SoDConflictKey] = prev + ";" + strings.Join(parts, ";")
	} else {
		e.Extra[SoDConflictKey] = strings.Join(parts, ";")
	}
	return true
}

// RecordTx 把一个业务事务的审计事件作为一批写入：
// 先对每条事件做角色分离检查并留痕，再交给事务式 sink 原子落地；
// 没有事务式 sink 时退化为逐条写，任一失败整批记一次失败。
// 返回是否整批成功与本批中被标记兼任的事件数。
func (r *Recorder) RecordTx(events []Event) (ok bool, conflicts int) {
	if len(events) == 0 {
		return false, 0
	}
	r.total += len(events)
	batch := make([]Event, len(events))
	copy(batch, events)
	for i := range batch {
		if batch[i].Actor == "" || batch[i].Action == "" {
			r.fail += len(events)
			return false, conflicts
		}
		if markSoD(&batch[i]) {
			conflicts++
		}
	}
	if r.sinkTx != nil {
		if err := r.sinkTx(batch); err != nil {
			r.fail += len(events)
			return false, conflicts
		}
		return true, conflicts
	}
	for _, e := range batch {
		if err := r.sink(e); err != nil {
			r.fail += len(events)
			return false, conflicts
		}
	}
	return true, conflicts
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
	cp := Event{Actor: e.Actor, Action: e.Action, Target: e.Target, Roles: e.Roles, Extra: map[string]string{}}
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
