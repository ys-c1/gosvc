package audit

import (
	"errors"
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
