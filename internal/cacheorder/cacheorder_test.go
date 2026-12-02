package cacheorder

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fixedDurations 把所有原语耗时换成按类型的固定毫秒值，用于手工构造确定性交织。
func fixedDurations(d map[OpKind]int64) func(OpKind) int64 {
	return func(k OpKind) int64 { return d[k] }
}

// TestScriptedG1PoisonInterleaving 手工排出“先删缓存→再写库”的经典毒化交织：
// 读者在删除后、库提交前 miss 并取到旧快照，其回填 SET 落在库提交之后，
// 于是缓存被旧值毒化（直至 TTL/对账/下一次删除）。引擎必须真实复现该片段。
func TestScriptedG1PoisonInterleaving(t *testing.T) {
	e := NewEngine(42, 0, DefaultLatency())
	e.lat = fixedDurations(map[OpKind]int64{
		OpCacheGet: 1, OpCacheSet: 1, OpCacheDel: 1, OpDBRead: 10, OpDBWrite: 10,
	})
	g := GroupByID(G1DeleteThenDB)
	cfg := Config{Concurrency: 1, TTLMS: TTLMS, StaleSampleCap: 10, IncludeLedger: true}
	l := newLedger("scripted-G1", g, cfg)
	e.observe = func(now int64) { l.Observe(now, e) }
	l.Observe(0, e)

	// 写者 t=100 启动 G1：DEL(1ms) 生效于 101；DBWrite(10ms) 提交于 111。
	e.At(100, func() {
		e.CacheDel(Key, func(ok bool) {
			if !ok {
				t.Fatal("cache del should succeed")
			}
			e.DBWrite(Key, 1, "v1", func() {})
		})
	})
	// 读者 t=102 启动：GET 在 102 派发（此时缓存已删）→ miss；
	// DBRead 在 GET 完成的 103 派发并快照 v0；10ms 后（113）返回旧值；
	// 回填 SET(1ms) 于 114 写入 v0。
	e.At(102, func() {
		e.CacheGet(Key, func(ent *Entry, hit bool) {
			if hit {
				t.Fatalf("expected cache miss after delete, got hit version=%d", ent.Version)
			}
			e.DBRead(Key, func(ver int64, val string) {
				l.RecordRead(e.Now(), 0, "db_snapshot", ver, e.db.Version)
				e.CacheSet(Key, ver, val, TTLMS, func(ok bool) {
					if !ok {
						t.Fatal("backfill set should succeed")
					}
				})
			})
		})
	})

	e.RunUntil(130)
	l.CloseAt(130)
	res := l.Result(e)

	if res.Summary.TrueEpisodes != 1 {
		t.Fatalf("want exactly 1 divergence episode, got %d: %+v",
			res.Summary.TrueEpisodes, res.Episodes)
	}
	ep := res.Episodes[0]
	if ep.Cause != CauseStaleFill {
		t.Fatalf("want cause=%s, got %q", CauseStaleFill, ep.Cause)
	}
	if ep.StartMS != 114 {
		t.Fatalf("poison episode should open at t=114 (stale set effect), got start=%d", ep.StartMS)
	}
	if res.Summary.StaleReads != 1 {
		t.Fatalf("want 1 stale read response, got %d", res.Summary.StaleReads)
	}
	if e.db.Version != 1 {
		t.Fatalf("db should be at v1, got v%d", e.db.Version)
	}
	ent := e.cache[Key]
	if ent == nil || ent.Version != 0 {
		t.Fatalf("cache should be poisoned at v0, got %+v", ent)
	}
}

// TestScriptedG2DeleteFailureWindow 验证“先写库再删缓存”在删除持续失败时
// 会形成与重试链等长的不一致窗口；重试耗尽后计数正确。
func TestScriptedG2DeleteFailureWindow(t *testing.T) {
	e := NewEngine(7, 1.0, DefaultLatency()) // failP=1：所有缓存变更尝试必失败
	e.lat = fixedDurations(map[OpKind]int64{
		OpCacheGet: 1, OpCacheSet: 1, OpCacheDel: 1, OpDBRead: 1, OpDBWrite: 1,
	})
	g := GroupByID(G2DBThenDeleteRetry)
	cfg := Config{
		Concurrency: 1, TTLMS: TTLMS, CacheFailProb: 1.0,
		MaxDelAttempts: 3, BackoffMS: []int64{2, 2, 2}, IncludeLedger: true,
	}
	l := newLedger("scripted-G2-fail", g, cfg)
	e.observe = func(now int64) { l.Observe(now, e) }
	l.Observe(0, e)

	e.At(100, func() { runUpdate(e, l, g, cfg, 0) })
	e.RunUntil(200)
	l.CloseAt(200)
	res := l.Result(e)

	if l.retryExhausted != 1 {
		t.Fatalf("want 1 retry-exhausted update, got %d", l.retryExhausted)
	}
	if got := e.StatsSnapshot().CacheOpFail; got != 3 {
		t.Fatalf("want 3 failed del attempts, got %d", got)
	}
	if res.Summary.TrueEpisodes != 1 {
		t.Fatalf("want 1 persistent episode, got %d", res.Summary.TrueEpisodes)
	}
	if res.Episodes[0].DurationMS < 5 {
		t.Fatalf("failure+retry window should last >=5ms, got %d", res.Episodes[0].DurationMS)
	}
}

// TestSerializedGateEliminatesRaceStaleReads 是证明 1 补救方案的可执行对照：
// 在“无操作失败”（隔离并发交织这一轴）下打开全局串行闸门，
// 四组顺序在 C=20 下都不应产生任何客户端脏读。
// 注意：串行化不能消除缓存变更失败造成的残留（见 TestSerializationDoesNotFixFailedMutation）。
func TestSerializedGateEliminatesRaceStaleReads(t *testing.T) {
	for _, g := range Groups {
		cfg := SweepConfig(99, 20)
		cfg.SerializeAll = true
		cfg.CacheFailProb = 0
		cfg.IncludeLedger = false
		res := RunCell(g, cfg)
		if res.Summary.StaleReads != 0 {
			t.Errorf("%s serialized no-fail: want 0 stale reads, got %d (episodes=%d)",
				g.Code, res.Summary.StaleReads, res.Summary.TrueEpisodes)
		}
	}
}

// TestSerializationDoesNotFixFailedMutation 锁定一个重要语义边界：
// 全局串行化只保证操作不交织；若缓存删除失败且协议不重试（G4），
// 陈旧状态仍会被串行读者读到，直到周期对账修复。失败轴必须由重试/对账覆盖。
func TestSerializationDoesNotFixFailedMutation(t *testing.T) {
	cfg := SweepConfig(7, 8)
	cfg.SerializeAll = true
	cfg.CacheFailProb = 1.0 // 每次缓存变更必失败
	cfg.IncludeLedger = true
	res := RunCell(GroupByID(G4DBThenDeleteRecon), cfg)
	if res.Summary.StaleReads == 0 {
		t.Fatalf("failed delete under serialization should still yield stale reads")
	}
	if res.Summary.ReconRecords == 0 || !res.Episodes[len(res.Episodes)-1].CaughtByRecon && res.Summary.CaughtEpisodes == 0 {
		t.Fatalf("reconciler should catch and repair failure residue")
	}
	if res.Summary.CaughtEpisodes == 0 {
		t.Fatalf("want recon-caught episodes, got 0")
	}
}

// TestUns序列化HasRaceTeeth 确认非串行的小负载下至少 G1 能产生不一致，
// 避免串行测试因配置太弱而空过。
func TestUnserializedG1ProducesEpisodes(t *testing.T) {
	cfg := SweepConfig(2026, 64)
	cfg.IncludeLedger = true
	res := RunCell(GroupByID(G1DeleteThenDB), cfg)
	if res.Summary.TrueEpisodes == 0 {
		t.Fatalf("G1 under C=64 should produce race episodes; got 0 (reads=%d stale=%d)",
			res.Summary.Reads, res.Summary.StaleReads)
	}
}

// TestLedgerReconLinking 验证台账关联不变量：每条对账记录都关联到一个片段，
// 被抓片段数 == 对账记录数（本模型对账器一次扫描修复一个开放片段），
// 且 caught+missed == total。
func TestLedgerReconLinking(t *testing.T) {
	cfg := CanonicalConfig(CanonicalSeed+123, 1000)
	res := RunCell(GroupByID(G2DBThenDeleteRetry), cfg)
	if res.Summary.CaughtEpisodes != res.Summary.ReconRecords {
		t.Fatalf("caught=%d recon records=%d must match",
			res.Summary.CaughtEpisodes, res.Summary.ReconRecords)
	}
	if res.Summary.CaughtEpisodes+res.Summary.MissedEpisodes != res.Summary.TrueEpisodes {
		t.Fatalf("caught+missed != total: %d+%d != %d",
			res.Summary.CaughtEpisodes, res.Summary.MissedEpisodes, res.Summary.TrueEpisodes)
	}
	byEp := map[int]bool{}
	for _, rc := range res.Recon {
		if rc.EpisodeID <= 0 {
			t.Fatalf("recon record %d not linked to episode", rc.ID)
		}
		byEp[rc.EpisodeID] = true
	}
	for _, ep := range res.Episodes {
		if ep.CaughtByRecon && ep.ReconRecordID == 0 {
			t.Fatalf("episode %d marked caught but has no recon id", ep.ID)
		}
		if ep.CaughtByRecon && !byEp[ep.ID] {
			t.Fatalf("episode %d marked caught but no recon record references it", ep.ID)
		}
	}
}

// TestMultiWriterSetInversionVsDelete 构造两个重叠写者 W1(v1)/W2(v2)：
// 两者都先提交库（W1 先于 W2），但 W1 的缓存 SET 因慢操作落在 W2 之后。
// G3（写库→SET 新值）会让缓存停在旧 v1（写缓存序相对库提交序倒置）；
// G2（写库→DEL）的删除幂等且与顺序无关，最终缓存为空，下次读必然回填 v2。
func TestMultiWriterSetInversionVsDelete(t *testing.T) {
	run := func(g GroupDef) (*Engine, *Ledger) {
		e := NewEngine(5, 0, DefaultLatency())
		// 延迟调用序列：W1 库写10、W2 库写10、W1 缓存变更20（慢）、W2 缓存变更2。
		durs := []int64{10, 10, 20, 2}
		call := 0
		e.lat = func(OpKind) int64 {
			d := durs[call]
			call++
			return d
		}
		cfg := Config{Concurrency: 2, TTLMS: TTLMS, MaxDelAttempts: 3,
			BackoffMS: []int64{2, 4, 8}, IncludeLedger: true}
		l := newLedger("multiwriter-"+g.Code, g, cfg)
		e.observe = func(now int64) { l.Observe(now, e) }
		l.Observe(0, e)
		e.At(100, func() { runUpdate(e, l, g, cfg, 0) }) // W1 -> v1
		e.At(101, func() { runUpdate(e, l, g, cfg, 1) }) // W2 -> v2
		e.RunUntil(150)
		l.CloseAt(150)
		return e, l
	}

	// G3：W1 的慢 SET(v1) 最后落地，覆盖 W2 的 v2 → 缓存丢失更新。
	e3, l3 := run(GroupByID(G3DBThenSet))
	if e3.db.Version != 2 {
		t.Fatalf("db should be v2, got v%d", e3.db.Version)
	}
	ent := e3.cache[Key]
	if ent == nil || ent.Version != 1 {
		t.Fatalf("G3 expected cache stuck at stale v1 (set inversion), got %+v", ent)
	}
	var sawStaleFill bool
	for _, ep := range l3.episodes {
		if ep.Cause == CauseStaleFill {
			sawStaleFill = true
		}
	}
	if !sawStaleFill || len(l3.episodes) < 2 {
		t.Fatalf("G3 want a stale_backfill inversion episode, got %d episodes", len(l3.episodes))
	}

	// G2：两个 DEL 无论落地顺序如何，缓存最终为空（缺失即正确），无旧值残留。
	e2, l2 := run(GroupByID(G2DBThenDeleteRetry))
	if e2.db.Version != 2 {
		t.Fatalf("db should be v2, got v%d", e2.db.Version)
	}
	if _, ok := e2.cache[Key]; ok {
		t.Fatalf("G2 expected cache key deleted, got %+v", e2.cache[Key])
	}
	for _, ep := range l2.episodes {
		if ep.Cause == CauseStaleFill {
			t.Fatalf("G2 must not produce stale-fill inversion with deletes, got episode %+v", ep)
		}
	}
}

// TestRunAllWritesArtifacts 跑一次最小完整管线（2 种子、跳过真实基准），
// 校验所有产物文件落盘且 results.json 可解析、四组×两并发齐全。
func TestRunAllWritesArtifacts(t *testing.T) {
	dir := t.TempDir()
	rep, err := RunAll(dir, []int64{11, 22}, 10*time.Millisecond, false)
	if err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	wantFiles := []string{
		"results.json", "summary.csv", "episodes.csv", "reconcile_records.csv",
		"stale_read_samples.csv", "replication.csv", "sweep_stats.csv",
		"recon_sensitivity.csv", "tables.md", "chart.svg",
	}
	for _, f := range wantFiles {
		p := filepath.Join(dir, f)
		if fi, err := os.Stat(p); err != nil || fi.Size() == 0 {
			t.Errorf("artifact %s missing or empty (err=%v)", f, err)
		}
	}
	if len(rep.Canonical) != 8 {
		t.Fatalf("want 8 canonical cells, got %d", len(rep.Canonical))
	}
	if len(rep.SweepRows) != 2*2*4 {
		t.Fatalf("want 16 sweep rows, got %d", len(rep.SweepRows))
	}
	var parsed Report
	b, err := os.ReadFile(filepath.Join(dir, "results.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &parsed); err != nil {
		t.Fatalf("results.json invalid: %v", err)
	}
	if len(parsed.SerializedCheck) != 4 {
		t.Fatalf("want 4 serialized checks, got %d", len(parsed.SerializedCheck))
	}
	for _, sc := range parsed.SerializedCheck {
		if sc.Summary.StaleReads != 0 {
			t.Errorf("serialized check %s had %d stale reads", sc.Group.Code, sc.Summary.StaleReads)
		}
	}
	// SVG 基本结构检查。
	svg, err := os.ReadFile(filepath.Join(dir, "chart.svg"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(svg), "<svg") || !strings.Contains(string(svg), "C = 1000") {
		t.Errorf("chart.svg content unexpected")
	}
}
