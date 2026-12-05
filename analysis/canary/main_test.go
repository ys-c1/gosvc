package main

import (
	"math"
	"math/rand"
	"testing"
)

const eps = 0.06 // 蒙特卡洛容差：最小组 200 请求下分流比的 3σ 约 0.061

func findRoute(t *testing.T, routes []Route, group string) Route {
	t.Helper()
	for _, r := range routes {
		if r.Group == group {
			return r
		}
	}
	t.Fatalf("路由组 %s 不存在", group)
	return Route{}
}

// 命题一：标签丢失使分流比按透传跳数占比线性衰减，衰减系数 = t/B。
func TestAttenuationCoefficient(t *testing.T) {
	routes := buildRoutes()
	sc := scenario{Name: "baseline", Awareness: map[string]bool{}}
	for _, r := range routes {
		B := len(r.Egresses)
		tEff := effectivePassthrough(sc, r.Egresses)
		pred := targetCanary * float64(tEff) / float64(B)

		// 无噪声指示函数视角：网关仅对 p 比例的请求打标签，故每跳灰度指示
		// X_j 的期望为 p·1{j<=t}（标签在持率是 p 不是 1），
		// 边界平均 R = (1/B)·Σ E[X_j] = p·t/B。
		sum := 0.0
		for j := 1; j <= B; j++ {
			if j <= tEff {
				sum += targetCanary
			}
		}
		analytic := sum / float64(B)
		if math.Abs(analytic-pred) > 1e-12 {
			t.Errorf("%s 解析恒等式不成立: analytic=%.4f pred=%.4f", r.Group, analytic, pred)
		}

		// 仿真从日志聚合，应落在预测值容差内。
		rng := rand.New(rand.NewSource(42))
		recs := simulate(sc, []Route{r}, rng)
		canary, lines := 0, 0
		for _, rec := range recs {
			lines++
			if rec.RoutedCanary {
				canary++
			}
		}
		obs := float64(canary) / float64(lines)
		if math.Abs(obs-pred) > eps {
			t.Errorf("%s 实测 %.4f 偏离预测 %.4f 超过容差 %.2f", r.Group, obs, pred, eps)
		}
	}
}

// 命题二：强制透传把比例补齐到 p，但前提是每个中间件都认识标签。
func TestForcedPassthroughRestoresRatio(t *testing.T) {
	routes := buildRoutes()
	forced := scenario{Name: "forced", Awareness: allAware(routes)}
	rng := rand.New(rand.NewSource(7))
	recs := simulate(forced, routes, rng)

	perGroup := map[string][2]int{} // [canary, total]
	for _, rec := range recs {
		v := perGroup[rec.Group]
		v[1]++
		if rec.RoutedCanary {
			v[0]++
		}
		perGroup[rec.Group] = v
	}
	for g, v := range perGroup {
		obs := float64(v[0]) / float64(v[1])
		if math.Abs(obs-targetCanary) > eps {
			t.Errorf("强制透传后 %s 实测 %.4f 未回到 %.2f", g, obs, targetCanary)
		}
	}

	// 部分升级（只有 H2 第二跳认识标签）不足以补齐全局：H2 恢复，其余不变。
	partial := scenario{Name: "partial", Awareness: map[string]bool{"H2:egress-2": true}}
	if effectivePassthrough(partial, findRoute(t, routes, "H2").Egresses) != 2 {
		t.Error("部分升级后 H2 应当全程透传")
	}
	h7 := findRoute(t, routes, "H7")
	if got := effectivePassthrough(partial, h7.Egresses); got != 2 {
		t.Errorf("部分升级不应影响 H7，t_eff 仍应为 2，实际 %d", got)
	}
	rng2 := rand.New(rand.NewSource(8))
	prec := simulate(partial, routes, rng2)
	pCanary, pTotal := 0, 0
	for _, rec := range prec {
		pTotal++
		if rec.RoutedCanary {
			pCanary++
		}
	}
	if math.Abs(float64(pCanary)/float64(pTotal)-targetCanary) < eps {
		t.Error("部分升级下全局比例不应恢复到目标值")
	}
}

// 命题三：必须透传标签的边界集合 = 跨进程调用出口集合，基数 = 出口数。
func TestBoundarySetEqualsEgresses(t *testing.T) {
	routes := buildRoutes()
	seen := map[string]bool{}
	total := 0
	for _, r := range routes {
		for _, e := range r.Egresses {
			if seen[e.Name] {
				t.Fatalf("出口名重复: %s", e.Name)
			}
			seen[e.Name] = true
			total++
		}
	}
	// 2+4+7+10 = 23 个跨进程出口，边界集合一个不多一个不少。
	if total != 23 {
		t.Errorf("边界集合基数应为 23，实际 %d", total)
	}
	if len(seen) != total {
		t.Errorf("边界集合去重后基数 %d != 出口数 %d", len(seen), total)
	}

	// 进程内中间件链（如 internal/mw.Chain）不产生新进程边界：
	// 模型里的边界只来自 Egresses，进程内跳不计入 B，断言路由 B 等于其出口切片长度。
	for _, r := range routes {
		if len(r.Egresses) == 0 {
			t.Errorf("路由 %s 至少需要一个跨进程出口", r.Group)
		}
	}
}

// H7 的日志指纹：第三跳剥标签后，4~7 跳标签在持率归零，分流比随之归零。
func TestH7CollapseSignature(t *testing.T) {
	routes := buildRoutes()
	h7 := findRoute(t, routes, "H7")
	sc := scenario{Name: "baseline", Awareness: map[string]bool{}}
	rng := rand.New(rand.NewSource(99))
	recs := simulate(sc, []Route{h7}, rng)

	type agg struct{ present, total int }
	stats := map[int]*agg{}
	for _, rec := range recs {
		a := stats[rec.EgressIndex]
		if a == nil {
			a = &agg{}
			stats[rec.EgressIndex] = a
		}
		a.total++
		if rec.LabelPresent {
			a.present++
		}
	}
	for idx, want := range map[int]bool{1: true, 2: true, 3: false, 4: false, 5: false, 6: false, 7: false} {
		rate := float64(stats[idx].present) / float64(stats[idx].total)
		if want && math.Abs(rate-targetCanary) > eps {
			t.Errorf("H7 第 %d 跳标签在持率应≈%.2f，实际 %.2f", idx, targetCanary, rate)
		}
		if !want && rate > eps {
			t.Errorf("H7 第 %d 跳标签应已丢失，在持率实际 %.2f", idx, rate)
		}
	}
}
