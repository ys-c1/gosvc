package softdel

import "testing"

func TestNameKeyConflictsEqualRecreateAttempts(t *testing.T) {
	// UNIQUE(name)：删除只改 deleted_at，名字仍在键上，所以每一次软删后的
	// 重建都会撞一次。K 次创建 = 1 次首次 + (K-1) 次重建 ⇒ 冲突 K-1。
	for k := 2; k <= 12; k++ {
		st := NewStore(SchemeName, 1)
		for i := 0; i < k; i++ {
			if ok, _ := st.Create("acme", "同名商品"); ok {
				st.SoftDelete("acme", "同名商品")
			}
		}
		if got, want := st.CreateConflicts, k-1; got != want {
			t.Fatalf("k=%d: 冲突次数=%d, 期望=%d", k, got, want)
		}
		if st.LiveCount("acme", "同名商品") != 0 {
			t.Fatalf("k=%d: 冲突后仍留下活行", k)
		}
	}
}

func TestSoftDeleteKeepsRowSoKeyIsOccupied(t *testing.T) {
	st := NewStore(SchemeName, 1)
	if ok, _ := st.Create("acme", "礼盒"); !ok {
		t.Fatal("首次创建应成功")
	}
	if n, _ := st.SoftDelete("acme", "礼盒"); n != 1 {
		t.Fatalf("软删应标记 1 行，实为 %d", n)
	}
	rows := st.Rows()
	if len(rows) != 1 || rows[0].Live() {
		t.Fatalf("软删后行应仍在表里且已标记：%+v", rows)
	}
	if ok, _ := st.Create("acme", "礼盒"); ok {
		t.Fatal("软删行仍占名，同名重建应被唯一键拒绝")
	}
}

func TestDelFlagUnlocksRecreate(t *testing.T) {
	st := NewStore(SchemeFlag, 1)
	for i := 0; i < 10; i++ {
		if ok, _ := st.Create("acme", "水壶"); !ok {
			t.Fatalf("第 %d 次重建应成功", i+1)
		}
		if _, conflicts := st.SoftDelete("acme", "水壶"); len(conflicts) != 0 {
			t.Fatalf("第 %d 次软删不应冲突", i+1)
		}
	}
	if st.CreateConflicts != 0 || st.DeleteConflicts != 0 {
		t.Fatalf("del_flag 方案不应有冲突：create=%d delete=%d", st.CreateConflicts, st.DeleteConflicts)
	}
	if got := st.HistoryCount("acme", "水壶"); got != 1 {
		t.Fatalf("同一名字只能保留一条历史，实为 %d 条", got)
	}
	if got := st.LiveCount("acme", "水壶"); got != 0 {
		t.Fatalf("末尾应无活行，实为 %d", got)
	}
}

func TestStampKeyLosesLiveUniqueness(t *testing.T) {
	// UNIQUE(name, deleted_at)：活行 deleted_at 为 NULL，NULLS DISTINCT
	// 使两条活行的键不相等，于是同名重复创建全部被放行。
	live := ProbeLiveUniqueness(SchemeStamp, "acme", "香薰")
	if live != 2 {
		t.Fatalf("时间戳方案应放行 2 条同名活行，实为 %d", live)
	}
}

func TestFilteredKeepsLiveUniqueAndHistory(t *testing.T) {
	live := ProbeLiveUniqueness(SchemeFiltered, "acme", "跑鞋")
	if live != 1 {
		t.Fatalf("活行部分唯一索引应只允许 1 条活行，实为 %d", live)
	}
	st := NewStore(SchemeFiltered, 2)
	st.Create("acme", "跑鞋")
	st.SoftDelete("acme", "跑鞋")
	st.Create("acme", "跑鞋")
	st.SoftDelete("acme", "跑鞋")
	if got := st.HistoryCount("acme", "跑鞋"); got != 2 {
		t.Fatalf("部分索引方案应能保留 2 条历史，实为 %d", got)
	}
}

func TestDelFlagCapsHistoryAtOne(t *testing.T) {
	// 同一名字想留第二条历史时，del_flag=1 的键已经存在，删除本身被拒。
	hist, live, conflicts := HistoryCapProbe(SchemeFlag, "acme", "托特包")
	if hist != 1 {
		t.Fatalf("del_flag 方案最多保留 1 条历史，实为 %d", hist)
	}
	if live != 1 || conflicts != 1 {
		t.Fatalf("第二条历史写不进去时应留 1 条活行、1 次删除冲突：live=%d conflicts=%d", live, conflicts)
	}
}

func TestCombinationSetSizeIsTwoToTheFields(t *testing.T) {
	want := 1 << len(FoldableFields)
	if got := len(Combinations()); got != want {
		t.Fatalf("字段组合数应为 2^%d=%d，实为 %d", len(FoldableFields), want, got)
	}
	viable := ViableCombinations()
	if len(viable) != 2 {
		t.Fatalf("可用组合应为 2 个（带/不带 tenant），实为 %d", len(viable))
	}
	for _, c := range viable {
		if c.Validate() != nil {
			t.Fatalf("%s 应可用：%v", c.Key(), c.Validate())
		}
		if c.Fields[0] != FieldDelFlag && c.Fields[1] != FieldDelFlag {
			t.Fatalf("%s 缺少 del_flag，不应可用", c.Key())
		}
	}
}

func TestWorkloadMatchesFourGroups(t *testing.T) {
	names := []string{"礼盒", "托特包", "双肩包", "水壶"}
	for _, tc := range []struct {
		scheme SchemeID
		k      int
		want   int
	}{
		{SchemeName, 3, 2 * len(names)},  // 每个名字 K-1=2 次重建被拒
		{SchemeName, 10, 9 * len(names)}, // 每个名字 K-1=9 次
		{SchemeFlag, 3, 0},               // 解开
		{SchemeFlag, 10, 0},
		{SchemeStamp, 3, 0}, // 也“解开”，但以活行唯一性为代价
		{SchemeStamp, 10, 0},
	} {
		g := RunWorkload("t", tc.scheme, "acme", names, tc.k, 1)
		if g.CreateConflicts != tc.want {
			t.Fatalf("%s k=%d: 冲突=%d, 期望=%d", tc.scheme, tc.k, g.CreateConflicts, tc.want)
		}
	}
}
