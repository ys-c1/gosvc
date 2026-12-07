package audit

import (
	"reflect"
	"testing"
)

func TestDefaultComparisonHeadlineNumbers(t *testing.T) {
	rep, w := Compare(DefaultSimConfig())

	if rep.Cases != 200 || rep.Entities != 120 {
		t.Fatalf("画像规模不对：entities=%d cases=%d", rep.Entities, rep.Cases)
	}
	if rep.OrderOnlyCases != 60 {
		t.Fatalf("order_only 应恰为 60（3/10 标定），got=%d", rep.OrderOnlyCases)
	}
	if rep.Rows != len(w.Rows) || rep.Rows == 0 {
		t.Fatalf("行数应与世界一致：rep=%d world=%d", rep.Rows, len(w.Rows))
	}
	if rep.TailCollisions != 0 {
		t.Fatalf("默认画像订单后四位应无碰撞，got=%d", rep.TailCollisions)
	}

	u, c, a := rep.UniformCS, rep.TieredCS, rep.TieredAuditor
	// 题述 headline：全量脱敏排查失败占比三成。
	if u.Failed != 60 || u.Resolved != 140 || u.FailureRate != 0.30 {
		t.Fatalf("全量版应为 140 成功/60 失败/30%%，got %d/%d rate=%.4f",
			u.Resolved, u.Failed, u.FailureRate)
	}
	if n := u.FailByArchetype[string(ArchetypeOrderOnly)]; n != 60 {
		t.Fatalf("60 个失败应全部归因为 order_only，map=%v", u.FailByArchetype)
	}
	if u.AuditSurfaceReachable != 0 {
		t.Fatalf("全量版审计面应 0 可关联，got=%d", u.AuditSurfaceReachable)
	}
	// 分级两角色全部排查成功，且审计面独立可达全部工单。
	for name, st := range map[string]VersionStat{"cs": c, "auditor": a} {
		if st.Failed != 0 || st.Resolved != 200 || st.FailureRate != 0 {
			t.Fatalf("分级 %s 应 200/200 成功，got resolved=%d failed=%d rate=%.4f",
				name, st.Resolved, st.Failed, st.FailureRate)
		}
		if st.AuditSurfaceReachable != 200 {
			t.Fatalf("分级 %s 审计面应 200 可关联，got=%d", name, st.AuditSurfaceReachable)
		}
	}
	// 序号覆盖：每条链都从 1 起严格递增。
	if rep.Seq.ChainsTotal != 120 || rep.Seq.ChainsOK != 120 {
		t.Fatalf("序号覆盖应为 120/120，got %d/%d", rep.Seq.ChainsOK, rep.Seq.ChainsTotal)
	}
}

func TestSimulationDeterministic(t *testing.T) {
	w1 := BuildWorld(DefaultSimConfig())
	w2 := BuildWorld(DefaultSimConfig())
	if !reflect.DeepEqual(w1.Rows, w2.Rows) {
		t.Fatal("固定种子两次生成的行应完全一致")
	}
	if !reflect.DeepEqual(w1.Cases, w2.Cases) {
		t.Fatal("固定种子两次生成的工单应完全一致")
	}
}

func TestCorrelateViaAuditMechanics(t *testing.T) {
	w := BuildWorld(DefaultSimConfig())
	// 取一张 order_only 工单。
	var oc TicketCase
	found := false
	for _, c := range w.Cases {
		if c.Archetype == ArchetypeOrderOnly {
			oc = c
			found = true
			break
		}
	}
	if !found {
		t.Fatal("测试画像中应有 order_only 工单")
	}
	if ok, how := CorrelateViaAudit(oc, w, VersionUniform, RoleCS); ok || how != "order_id_fully_redacted" {
		t.Fatalf("全量版应无法关联：ok=%v how=%s", ok, how)
	}
	if ok, how := CorrelateViaAudit(oc, w, VersionTiered, RoleCS); !ok || how != "order_tail4_unique" {
		t.Fatalf("客服分级版应尾四位唯一关联：ok=%v how=%s", ok, how)
	}
	if ok, how := CorrelateViaAudit(oc, w, VersionTiered, RoleAuditor); !ok || how != "order_plain_exact" {
		t.Fatalf("审计分级版应原文精确关联：ok=%v how=%s", ok, how)
	}
	// 尾号唯一性是后四位方案成立的前提。
	for tail, owners := range w.TailOwners {
		if len(owners) > 1 {
			t.Fatalf("尾号 %s 碰撞：%v", tail, owners)
		}
	}
}

func TestCustomProfileChangesRate(t *testing.T) {
	// 极端画像：全部 order_only → 全量版失败率 100%，分级版仍 0。
	cfg := DefaultSimConfig()
	cfg.Cases = 100
	cfg.OrderOnlyNum = 1
	cfg.OrderOnlyDen = 1 // i%1==0 < 1 恒真
	rep, _ := Compare(cfg)
	if rep.OrderOnlyCases != 100 {
		t.Fatalf("应全部 order_only，got=%d", rep.OrderOnlyCases)
	}
	if rep.UniformCS.FailureRate != 1.0 || rep.UniformCS.Failed != 100 {
		t.Fatalf("全量版应 100%% 失败，got %.2f failed=%d", rep.UniformCS.FailureRate*100, rep.UniformCS.Failed)
	}
	if rep.TieredCS.Failed != 0 {
		t.Fatalf("分级版应仍全部成功，failed=%d", rep.TieredCS.Failed)
	}
}
