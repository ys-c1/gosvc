package audit

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeClock 是可手动推进的时钟。
type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time { return c.now }
func (c *fakeClock) Advance(d time.Duration) {
	c.now = c.now.Add(d)
}

// fastPolicy 用分钟级时长驱动完整生命周期，便于测试。
func fastPolicy() PolicySet {
	mk := func(k Kind, retention, lead, archiveKeep time.Duration) Tier {
		return Tier{Kind: k, HotTTL: time.Hour, Retention: retention,
			Export: true, ExportLead: lead, ArchiveKeep: archiveKeep}
	}
	return PolicySet{
		Name: "test-fast",
		Tiers: map[Kind]Tier{
			KindSecurity:  mk(KindSecurity, 2*time.Hour, 30*time.Minute, time.Hour),
			KindFinancial: mk(KindFinancial, 2*time.Hour, 30*time.Minute, time.Hour),
			KindOperation: mk(KindOperation, 90*time.Minute, 20*time.Minute, time.Hour),
		},
	}
}

// failingExporter 模拟归档导出失败。
type failingExporter struct{ err error }

func (f *failingExporter) Export(_ []Record, _ ExportOptions) (Bundle, error) {
	return Bundle{}, f.err
}

func newTestManager(t *testing.T, pol PolicySet, clk *fakeClock, exp Exporter) (*Manager, *Store, *ColdStore, *Archive) {
	t.Helper()
	dir := t.TempDir()
	hot := NewStore()
	cold, err := NewColdStore(filepath.Join(dir, "cold"))
	if err != nil {
		t.Fatal(err)
	}
	arch, err := NewArchive(filepath.Join(dir, "archive"))
	if err != nil {
		t.Fatal(err)
	}
	if exp == nil {
		exp = arch
	}
	mgr, err := NewManager(pol, hot, cold, exp, clk)
	if err != nil {
		t.Fatal(err)
	}
	return mgr, hot, cold, arch
}

// TestLifecycleMigrateExportPurge 验证完整链路：
// 热存超 HotTTL -> 冷段；进入导出窗口 -> 归档包+校验和+标记；
// 过 Retention -> 仅删除已归档记录；归档包内容仍可校验取回。
func TestLifecycleMigrateExportPurge(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)}
	mgr, hot, cold, arch := newTestManager(t, fastPolicy(), clk, nil)

	// rFresh：当前记录，留在热存。
	rFresh := hot.Append(Record{Time: clk.Now(), Kind: KindOperation, Actor: "u", Action: "edit"})
	// rOld：70 分钟前的安全记录 -> 超 HotTTL(60m) 迁入冷存；
	// 尚未到导出窗口（Retention 120m - Lead 30m = 90m）。
	rOld := hot.Append(Record{Time: clk.Now().Add(-70 * time.Minute), Kind: KindSecurity,
		Actor: "admin", Action: "perm.change", Target: "role-1"})

	// 第一轮：迁移。
	st, err := mgr.RunOnce()
	if err != nil {
		t.Fatalf("第一轮清扫失败: %v", err)
	}
	if st.Migrated != 1 || st.Exported != 0 || st.Purged != 0 {
		t.Fatalf("第一轮统计不对: %+v", st)
	}
	if hot.Len() != 1 {
		t.Fatalf("迁移后热存应剩 1 条，got %d", hot.Len())
	}
	all, err := cold.All()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].ID != rOld.ID {
		t.Fatalf("冷存应含 rOld，got %+v", all)
	}

	// 推进 30 分钟：rOld 年龄 100 分钟 >= 90m 导出阈值 -> 导出并打标记，不删除（100<120）。
	clk.Advance(30 * time.Minute)
	st, err = mgr.RunOnce()
	if err != nil {
		t.Fatalf("第二轮清扫失败: %v", err)
	}
	if st.Exported != 1 || st.Purged != 0 || len(st.Bundles) != 1 {
		t.Fatalf("第二轮应导出 1 条: %+v", st)
	}
	bundleID := st.Bundles[0]
	if n, err := arch.Verify(bundleID); err != nil || n != 1 {
		t.Fatalf("归档包校验失败 n=%d err=%v", n, err)
	}
	all, _ = cold.All()
	if len(all) != 1 || all[0].ExportedBundle != bundleID {
		t.Fatalf("冷存记录应带导出标记，got %+v", all)
	}

	// 推进 30 分钟：rOld 年龄 130 分钟 >= Retention 120m 且已导出 -> 清理。
	clk.Advance(30 * time.Minute)
	st, err = mgr.RunOnce()
	if err != nil {
		t.Fatalf("第三轮清扫失败: %v", err)
	}
	if st.Purged != 1 {
		t.Fatalf("第三轮应清理 1 条，统计=%+v warnings=%v", st, st.Warnings)
	}
	if all, _ := cold.All(); len(all) != 0 {
		t.Fatalf("清理后冷存应为空，got %d", len(all))
	}
	// 归档包仍在且内容包含 rOld，合规取证不受在线删除影响。
	bundles, err := arch.ListBundles()
	if err != nil || len(bundles) != 1 {
		t.Fatalf("归档包应保留 1 个，bundles=%d err=%v", len(bundles), err)
	}
	recs, err := readBundleRecords(t, arch, bundleID)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].ID != rOld.ID {
		t.Fatalf("归档包应含 rOld，got %+v", recs)
	}

	// 跨热+冷的时间范围检索：新鲜记录仍可查到。
	qs := NewQueryService(hot, cold)
	page, err := qs.Query(context.Background(), Query{
		From: clk.Now().Add(-2 * time.Hour), To: clk.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != rFresh.ID {
		t.Fatalf("到期记录应已离开在线检索，热存新鲜记录应命中，got %+v", page.Items)
	}
}

// TestExportFailureBlocksPurge 导出失败时记录必须保留，下轮补偿成功。
func TestExportFailureBlocksPurge(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)}
	dir := t.TempDir()
	hot := NewStore()
	cold, err := NewColdStore(filepath.Join(dir, "cold"))
	if err != nil {
		t.Fatal(err)
	}
	arch, err := NewArchive(filepath.Join(dir, "archive"))
	if err != nil {
		t.Fatal(err)
	}
	bad := &failingExporter{err: errors.New("对象存储 503")}
	mgr, err := NewManager(fastPolicy(), hot, cold, bad, clk)
	if err != nil {
		t.Fatal(err)
	}
	// 一条已进入导出窗口且超过保留期的记录。
	hot.Append(Record{Time: clk.Now().Add(-3 * time.Hour), Kind: KindSecurity, Actor: "a", Action: "x"})

	if _, err := mgr.RunOnce(); err == nil {
		t.Fatal("导出失败时 RunOnce 应返回错误")
	}
	all, _ := cold.All()
	if len(all) != 1 {
		t.Fatalf("导出失败后记录必须保留在冷存，got %d", len(all))
	}
	if all[0].ExportedBundle != "" {
		t.Fatal("失败导出不应写标记")
	}

	// 换成可用归档器，下一轮补偿成功并完成清理。
	mgr2, err := NewManager(fastPolicy(), hot, cold, arch, clk)
	if err != nil {
		t.Fatal(err)
	}
	st, err := mgr2.RunOnce()
	if err != nil {
		t.Fatalf("补偿轮应成功: %v", err)
	}
	if st.Exported != 1 || st.Purged != 1 {
		t.Fatalf("补偿轮应导出并清理，got %+v", st)
	}
	if n, _ := arch.Verify(st.Bundles[0]); n != 1 {
		t.Fatalf("补偿归档包应含 1 条，n=%d", n)
	}
}

// TestCostDrivenHardDelete 复刻现状策略：90 天（测试用 1 小时）到期直接删除，
// 不产生任何归档包。
func TestCostDrivenHardDelete(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)}
	pol := PolicySet{Name: "cost-test", Tiers: map[Kind]Tier{}}
	for _, k := range []Kind{KindSecurity, KindFinancial, KindOperation} {
		pol.Tiers[k] = Tier{Kind: k, HotTTL: time.Hour, Retention: time.Hour}
	}
	mgr, hot, cold, arch := newTestManager(t, pol, clk, nil)
	hot.Append(Record{Time: clk.Now().Add(-2 * time.Hour), Kind: KindOperation, Actor: "u", Action: "op"})
	st, err := mgr.RunOnce()
	if err != nil {
		t.Fatal(err)
	}
	if st.Migrated != 1 || st.Purged != 1 || st.Exported != 0 {
		t.Fatalf("成本版应迁移后直接硬删: %+v", st)
	}
	if n, _ := cold.All(); len(n) != 0 {
		t.Fatalf("冷存应为空，got %d", len(n))
	}
	bundles, _ := arch.ListBundles()
	if len(bundles) != 0 {
		t.Fatalf("成本版不应产生归档包，got %d", len(bundles))
	}
}

// TestExportRangeOnDemand 合规工单按需导出时间范围。
func TestExportRangeOnDemand(t *testing.T) {
	clk := &fakeClock{now: time.Now().UTC()}
	mgr, hot, _, arch := newTestManager(t, ComplianceTieredPolicy(), clk, nil)
	now := clk.Now()
	hot.Append(Record{Time: now.Add(-10 * 24 * time.Hour), Kind: KindSecurity, Actor: "a", Action: "login"})
	hot.Append(Record{Time: now.Add(-20 * 24 * time.Hour), Kind: KindFinancial, Actor: "b", Action: "pay"})
	hot.Append(Record{Time: now.Add(-200 * 24 * time.Hour), Kind: KindOperation, Actor: "c", Action: "view"})

	b, err := mgr.ExportRange(context.Background(), now.Add(-30*24*time.Hour), now,
		[]Kind{KindSecurity, KindFinancial}, "compliance-officer-7")
	if err != nil {
		t.Fatal(err)
	}
	if b.Count != 2 || b.Operator != "compliance-officer-7" {
		t.Fatalf("按需导出应命中 2 条指定类型，bundle=%+v", b)
	}
	if n, err := arch.Verify(b.ID); err != nil || n != 2 {
		t.Fatalf("归档校验失败 n=%d err=%v", n, err)
	}
}

// TestColdStoreRestartRebuild 冷存目录重开后清单索引可重建并继续检索。
func TestColdStoreRestartRebuild(t *testing.T) {
	dir := t.TempDir()
	c1, err := NewColdStore(filepath.Join(dir, "cold"))
	if err != nil {
		t.Fatal(err)
	}
	seg, err := c1.WriteSegment([]Record{
		{Time: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Kind: KindSecurity, Actor: "a", Action: "x"},
		{Time: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), Kind: KindSecurity, Actor: "b", Action: "y"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if seg.Count != 2 || seg.SHA256 == "" {
		t.Fatalf("段清单不对: %+v", seg)
	}
	c2, err := NewColdStore(filepath.Join(dir, "cold"))
	if err != nil {
		t.Fatal(err)
	}
	if len(c2.Segments()) != 1 {
		t.Fatalf("重开后应重建 1 个段索引，got %d", len(c2.Segments()))
	}
	rs, err := c2.QueryAudit(context.Background(), Query{
		From: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC),
		To:   time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 1 || rs[0].Action != "y" {
		t.Fatalf("重启后时间裁剪检索应命中 y，got %+v", rs)
	}
}

// TestColdUpdateRecordsRemovesEarlyEmptySegment 回归：清空“靠前的段”时，
// 后续段仍应完好可读（旧实现 range 中收缩切片可能越界/漏段）。
func TestColdUpdateRecordsRemovesEarlyEmptySegment(t *testing.T) {
	c, err := NewColdStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a1 := Record{ID: NewID(), Time: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Kind: KindSecurity, Actor: "a", Action: "x"}
	a2 := Record{ID: NewID(), Time: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), Kind: KindSecurity, Actor: "a", Action: "y"}
	b1 := Record{ID: NewID(), Time: time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), Kind: KindFinancial, Actor: "b", Action: "pay"}
	segA, err := c.WriteSegment([]Record{a1, a2})
	if err != nil {
		t.Fatal(err)
	}
	segB, err := c.WriteSegment([]Record{b1})
	if err != nil {
		t.Fatal(err)
	}

	removed, err := c.UpdateRecords(map[string]struct{}{a1.ID: {}, a2.ID: {}}, nil)
	if err != nil {
		t.Fatalf("删除靠前整段失败: %v", err)
	}
	if removed != 2 {
		t.Fatalf("应删除 2 条，got %d", removed)
	}
	segs := c.Segments()
	if len(segs) != 1 || segs[0].ID != segB.ID {
		t.Fatalf("应只剩 segB(%s)，got %+v", segB.ID, segs)
	}
	all, err := c.All()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].ID != b1.ID {
		t.Fatalf("后段记录应完好，got %+v", all)
	}
	// 段 A 的文件应已删除。
	if _, err := os.Stat(filepath.Join(c.Dir(), segA.File)); !os.IsNotExist(err) {
		t.Fatalf("空段数据文件应删除，stat err=%v", err)
	}
	// 给保留段打导出标记后仍可读取。
	if _, err := c.UpdateRecords(nil, map[string]string{b1.ID: "bundle-x"}); err != nil {
		t.Fatal(err)
	}
	all, _ = c.All()
	if len(all) != 1 || all[0].ExportedBundle != "bundle-x" {
		t.Fatalf("标记回写失败: %+v", all)
	}
}

// readBundleRecords 直接读归档包数据行（测试辅助）。
func readBundleRecords(t *testing.T, a *Archive, bundleID string) ([]Record, error) {
	t.Helper()
	bundles, err := a.ListBundles()
	if err != nil {
		return nil, err
	}
	var dataFile string
	for _, b := range bundles {
		if b.ID == bundleID {
			dataFile = b.DataFile
		}
	}
	if dataFile == "" {
		t.Fatalf("找不到 bundle %s", bundleID)
	}
	return readJSONLFile(filepath.Join(a.Dir(), dataFile))
}

// readJSONLFile 读取 JSONL 记录文件（测试辅助）。
func readJSONLFile(path string) ([]Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Record
	dec := json.NewDecoder(f)
	for dec.More() {
		var r Record
		if err := dec.Decode(&r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}
