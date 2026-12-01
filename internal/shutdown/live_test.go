package shutdown

import (
	"testing"
)

// TestRealSocketOrderingProof 在真实回环 TCP + net/http 上验证顺序命题，
// 时长按题面 30s/600s 等比缩小到毫秒档，整个演练通常 2 秒内完成。
func TestRealSocketOrderingProof(t *testing.T) {
	proof, err := RunLiveProof()
	if err != nil {
		t.Fatalf("RunLiveProof: %v", err)
	}
	for _, sc := range proof.Scenarios {
		t.Logf("scenario %s pass=%v admitted_after_announce=%v got_200=%v drained=%v remaining=%d elapsed=%dms err=%q",
			sc.ID, sc.Pass, sc.AdmittedAfterAnnounce,
			sc.ClientGotResponse && sc.ClientStatusCode == 200,
			sc.Drained, sc.TrackedRemainingAtDeadline, sc.ElapsedMS, sc.ClientError)
		for _, c := range sc.Checks {
			if !c.Pass {
				t.Errorf("  check %s 失败: %s (%s)", c.ID, c.Desc, c.Detail)
			}
		}
		if !sc.Pass {
			t.Errorf("场景 %s 未观测到定理预测的结果", sc.ID)
		}
	}
	if !proof.AllPassed {
		t.Fatal("真实套接字顺序证据存在未通过断言")
	}
}
