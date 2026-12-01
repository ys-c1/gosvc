package bench

import (
	"testing"
	"time"
)

// 四组对照：三个正常档位外加一组白名单声明 basic、实际按 premium 运行的漂移租户。
// 正常档位在饱和后必须被反解回原档；漂移租户必须被判为“超一档”。
func TestFourGroupComparison(t *testing.T) {
	tiers := ExampleTiers()
	groups := ExampleGroups()
	if len(groups) != 4 {
		t.Fatalf("应为四组对照，实为 %d", len(groups))
	}
	rows := Compare(groups, tiers, 300, []time.Duration{
		5 * time.Second, 30 * time.Second, 5 * time.Minute, 30 * time.Minute,
	})
	for _, r := range rows {
		if !r.Saturated {
			continue
		}
		switch r.Group {
		case "g-basic", "g-standard", "g-premium":
			if r.InferredTier != r.Declared {
				t.Errorf("%s @%v 应判为本档 %s，实为 %s", r.Group, r.Duration, r.Declared, r.InferredTier)
			}
		}
	}
	bad := OverOneTierMisjudged(rows)
	if len(bad) == 0 {
		t.Fatal("漂移租户应被识别为超一档误判")
	}
	for _, r := range bad {
		if r.Group != "g-drift" {
			t.Errorf("只有 g-drift 应超一档，%s 也被判超档", r.Group)
		}
		if r.TierDist != 2 {
			t.Errorf("g-drift 偏离应为两档，实为 %d", r.TierDist)
		}
		t.Logf("g-drift @%v inferred=%.2f/s deviation=%+.2f/s", r.Duration, r.Inferred, r.Deviation)
	}
}

// 可反解集合随时长单调变宽，并在网格上饱和。
func TestGridDisambiguationWidens(t *testing.T) {
	grid := Grid([]float64{5, 20, 100}, []float64{25, 100, 500})
	if len(grid) != 9 {
		t.Fatalf("3×3 网格应为 9 组，实为 %d", len(grid))
	}
	prev := -1
	for _, d := range []time.Duration{1 * time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second, 30 * time.Minute} {
		dist, total := CountDistinguishable(grid, 300, d)
		t.Logf("%8.0fs  可区分 %d/%d 对", d.Seconds(), dist, total)
		if dist < prev {
			t.Fatalf("可区分对数应单调不减：%v 从 %d 降到 %d", d, prev, dist)
		}
		prev = dist
	}
	if prev != 36 {
		t.Fatalf("长测应能区分全部 36 对，实为 %d", prev)
	}
}

// 别名只出现在反序档之间：同序（容量与速率同向、如全部 C=5r）时 T* 为负，任何时长都分得开。
func TestAliasRequiresReversedOrder(t *testing.T) {
	proportional := []Pair{{Rate: 5, Capacity: 25}, {Rate: 20, Capacity: 100}, {Rate: 100, Capacity: 500}}
	for i := range proportional {
		for j := i + 1; j < len(proportional); j++ {
			if ts, ok := AliasTime(proportional[i], proportional[j]); ok {
				t.Fatalf("同序档不应有别名时长，%v↔%v 得到 %v", proportional[i], proportional[j], ts)
			}
		}
	}
	// 反序档：高速率小容量 vs 低速率大容量，T*=400/15。
	if ts, ok := AliasTime(Pair{Rate: 5, Capacity: 500}, Pair{Rate: 20, Capacity: 100}); !ok || ts < 26*time.Second || ts > 27*time.Second {
		t.Fatalf("反序档别名时长应约 26.67s，实为 %v ok=%v", ts, ok)
	}
}
