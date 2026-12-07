package audit

import (
	"errors"
	"strings"
	"testing"
)

func TestRecordAndFail(t *testing.T) {
	fail := false
	r, err := New(func(Event) error {
		if fail {
			return errors.New("x")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Record(Event{Actor: "u", Action: "pay"}) {
		t.Fatal("应成功")
	}
	fail = true
	if r.Record(Event{Actor: "u", Action: "pay"}) {
		t.Fatal("sink 失败应返回 false")
	}
	total, bad := r.Stats()
	if total != 2 || bad != 1 {
		t.Fatalf("统计不对：%d %d", total, bad)
	}
}

func TestMask(t *testing.T) {
	if got := Mask("13800138000"); got != "13*******00" {
		t.Fatalf("脱敏不对：%s", got)
	}
	if got := Mask("abc"); got != "***" {
		t.Fatalf("短串应全遮：%s", got)
	}
}

func TestMaskFieldsKeepsOthers(t *testing.T) {
	e := Event{Actor: "u", Action: "a", Extra: map[string]string{"phone": "13800138000", "note": "ok"}}
	got := MaskFields(e, []string{"phone"})
	if got.Extra["note"] != "ok" || got.Extra["phone"] == "13800138000" {
		t.Fatalf("脱敏范围不对：%v", got.Extra)
	}
}

func TestSoDConflictMarkedAndTraced(t *testing.T) {
	var got Event
	r, err := New(func(e Event) error { got = e; return nil })
	if err != nil {
		t.Fatal(err)
	}
	// 同一人兼任申请人与审批人：必须留痕，且不能阻止业务事实被记录。
	ev := Event{
		Actor:  "alice",
		Action: "approve",
		Target: "refund-1",
		Roles:  map[string]string{"requester": "alice", "approver": "alice"},
	}
	ok, conflicts := r.RecordTx([]Event{ev})
	if !ok || conflicts != 1 {
		t.Fatalf("兼任事件应写入并计数：ok=%v conflicts=%d", ok, conflicts)
	}
	mark := got.Extra[SoDConflictKey]
	if mark == "" || !strings.Contains(mark, "alice") ||
		!strings.Contains(mark, "approver") || !strings.Contains(mark, "requester") {
		t.Fatalf("兼任留痕内容不对：%q", mark)
	}
}

func TestNoConflictWhenRolesSeparated(t *testing.T) {
	r, _ := New(func(Event) error { return nil })
	ev := Event{
		Actor: "bob", Action: "approve", Target: "refund-2",
		Roles: map[string]string{"requester": "alice", "approver": "bob"},
	}
	ok, conflicts := r.RecordTx([]Event{ev})
	if !ok || conflicts != 0 {
		t.Fatalf("角色分离时不应有兼任标记：ok=%v conflicts=%d", ok, conflicts)
	}
}

func TestRecordTxAtomicOnSinkFailure(t *testing.T) {
	var written int
	r, _ := NewTx(
		func(Event) error { written++; return nil },
		func([]Event) error { return errors.New("tx down") },
	)
	events := []Event{
		{Actor: "a", Action: "x", Roles: map[string]string{"r1": "a", "r2": "a"}},
		{Actor: "b", Action: "y"},
	}
	ok, conflicts := r.RecordTx(events)
	if ok || conflicts != 1 {
		t.Fatalf("事务落地失败应整体失败但仍报告兼任数：ok=%v conflicts=%d", ok, conflicts)
	}
	if written != 0 {
		t.Fatal("事务式 sink 失败时不应退化成逐条写")
	}
	total, bad := r.Stats()
	if total != 2 || bad != 2 {
		t.Fatalf("失败计数应按整批计：total=%d bad=%d", total, bad)
	}
}

func TestRecordTxRejectsIncompleteEvent(t *testing.T) {
	r, _ := New(func(Event) error { return nil })
	if ok, _ := r.RecordTx([]Event{{Actor: "no-action"}}); ok {
		t.Fatal("缺 Action 的事件必须拒绝")
	}
	if ok, _ := r.RecordTx(nil); ok {
		t.Fatal("空批次必须拒绝")
	}
}

func TestSoDConflictsStructure(t *testing.T) {
	got := SoDConflicts(map[string]string{
		"requester": "alice", "approver": "alice", "reviewer": "bob",
	})
	if len(got) != 1 {
		t.Fatalf("只应有 alice 一人兼任：%v", got)
	}
	if rs := got["alice"]; len(rs) != 2 {
		t.Fatalf("alice 应兼任两角色：%v", rs)
	}
}

func TestMaskFieldsKeepsRoles(t *testing.T) {
	roles := map[string]string{"requester": "alice"}
	e := Event{Actor: "u", Action: "a", Roles: roles, Extra: map[string]string{"phone": "13800138000"}}
	got := MaskFields(e, []string{"phone"})
	if got.Roles["requester"] != "alice" {
		t.Fatal("脱敏不应丢掉角色信息")
	}
}
