package crossreport

import (
	"fmt"
	"hash/fnv"
	"strings"
)

// BranchRecord 是慢查询日志中的一条分支查询记录，也是对账的最小单位。
//
// 四组库数 K∈{2,3,4,5} × 8 张报表 × 每组 K 条分支 = 112 条记录。
// 每条记录对应现状应用循环里的一次「对某个库的查询」。
type BranchRecord struct {
	GroupK       int    `json:"group_k"`
	Group        string `json:"group"`
	ReportID     string `json:"report_id"`
	ReportName   string `json:"report_name"`
	Branch       int    `json:"branch"` // 1..K，对应 Roster(K)[branch-1]
	DBID         DBID   `json:"db_id"`
	DBName       string `json:"db_name"`
	QueryID      string `json:"query_id"` // 全局唯一，如 Q-G3-R06-B3
	SQLDigest    string `json:"sql_digest"`
	SQL          string `json:"sql"`
	ElapsedMS    int    `json:"elapsed_ms"` // 慢日志 Query_time（毫秒，整数口径）
	LockTimeMS   int    `json:"lock_time_ms"`
	RowsExamined int    `json:"rows_examined"`
	RowsSent     int    `json:"rows_sent"`
	HeavyAnchor  bool   `json:"heavy_anchor"` // 是否为显式锚点慢查询
}

// Dataset 是全部慢日志记录及其索引。
type Dataset struct {
	Records []BranchRecord `json:"records"`
	// Index 键为 BranchKey(K, reportID, branch)。
	Index map[string]*BranchRecord `json:"-"`
}

// BranchKey 生成记录索引键。
func BranchKey(k int, reportID string, branch int) string {
	return fmt.Sprintf("G%d|%s|B%d", k, reportID, branch)
}

// heavyOverrides 是手工布置的锚点慢查询（键同 BranchKey）。
// 布置原则：
//   - G2 的 R04/R05 各有一条 ~800ms 慢分支，但两分支求和仍低于 1500ms 阈值
//     （K=2 组零超时，作为「库数少」的对照锚点）；
//   - G3 的 R06（题面交易+库存+会员三库报表）会员分支 1180ms，串行求和越过 1500；
//   - G4 的 R07 会员/营销双慢分支；
//   - G5 的 R08 会员/营销/结算三慢分支，串行总耗时最长，并行后受最慢一路 1240ms 约束。
var heavyOverrides = map[string]int{
	BranchKey(2, "R04", 2): 860,
	BranchKey(2, "R05", 2): 790,
	BranchKey(3, "R06", 3): 1180,
	BranchKey(4, "R07", 3): 1090,
	BranchKey(4, "R07", 4): 1020,
	BranchKey(5, "R07", 3): 1120,
	BranchKey(5, "R08", 3): 1120,
	BranchKey(5, "R08", 4): 1010,
	BranchKey(5, "R08", 5): 1240,
}

// lcg 是确定性线性同余发生器，避免依赖随机种子的跨语言一致性。
type lcg struct{ state uint64 }

func newLCG(seed uint64) *lcg { return &lcg{state: seed} }

// next 返回 [0,2^64) 的伪随机数（Numerical Recipes 常数）。
func (l *lcg) next() uint64 {
	l.state = l.state*6364136223846793005 + 1442695040888963407
	return l.state
}

// hashKey 用 FNV-1a 把字符串混成 64 位。
func hashKey(parts ...string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(strings.Join(parts, "|")))
	return h.Sum64()
}

// BuildDataset 确定性生成 112 条慢查询记录。
func BuildDataset() *Dataset {
	reports := ReportCatalog()
	ds := &Dataset{Index: map[string]*BranchRecord{}}
	for _, k := range GroupKs {
		roster := Roster(k)
		for _, rep := range reports {
			for j := 1; j <= k; j++ {
				dbID := roster[j-1]
				key := BranchKey(k, rep.ID, j)
				h := hashKey("branch", fmt.Sprintf("%d", Seed), key)
				// 基础耗时 [150,409] ms：所有分支都高于慢阈值 100ms。
				elapsed := 150 + int(h%260)
				heavy := false
				if v, ok := heavyOverrides[key]; ok {
					elapsed = v
					heavy = true
				}
				rnd := newLCG(h)
				lockMS := int(rnd.next() % 12)
				rowsExamined := int(800 + rnd.next()%42000)
				rowsSent := int(20 + rnd.next()%2600)
				rec := BranchRecord{
					GroupK:       k,
					Group:        GroupLabel(k),
					ReportID:     rep.ID,
					ReportName:   rep.Name,
					Branch:       j,
					DBID:         dbID,
					DBName:       DBName(dbID),
					QueryID:      fmt.Sprintf("Q-%s-%s-B%d", GroupLabel(k), rep.ID, j),
					SQLDigest:    sqlDigest(rep, dbID),
					SQL:          renderSQL(rep, dbID, k, j),
					ElapsedMS:    elapsed,
					LockTimeMS:   lockMS,
					RowsExamined: rowsExamined,
					RowsSent:     rowsSent,
					HeavyAnchor:  heavy,
				}
				ds.Records = append(ds.Records, rec)
				r := rec
				ds.Index[key] = &r
			}
		}
	}
	return ds
}

// RecordsForCell 返回某个 (K, report) 格子的 K 条分支记录（按分支顺序）。
func (ds *Dataset) RecordsForCell(k int, reportID string) []BranchRecord {
	var out []BranchRecord
	for j := 1; j <= k; j++ {
		if r, ok := ds.Index[BranchKey(k, reportID, j)]; ok {
			out = append(out, *r)
		}
	}
	return out
}

// sqlDigest 生成稳定的 SQL 指纹（不含字面量）。
func sqlDigest(rep Report, db DBID) string {
	return fmt.Sprintf("digest/%s/%s", rep.ID, db)
}

// renderSQL 渲染一条贴近真实报表下发的 SQL 文本（仅用于慢日志展示与证据）。
func renderSQL(rep Report, db DBID, k, j int) string {
	mark := fmt.Sprintf("/* report=%s group=G%d branch=%d db=%s */", rep.ID, k, j, db)
	switch db {
	case DBTrade:
		return mark + `
SELECT o.order_id, o.member_id, o.sku_id, o.pay_amount, o.pay_time
FROM orders o
JOIN order_items oi ON oi.order_id = o.order_id
WHERE o.tenant_id = ? AND o.pay_time BETWEEN ? AND ?
GROUP BY o.order_id, o.member_id, o.sku_id, o.pay_amount, o.pay_time
ORDER BY o.pay_time DESC`
	case DBInventory:
		return mark + `
SELECT i.sku_id, i.warehouse_id, i.stock_qty, i.safety_stock, i.turnover_days
FROM inventory_stock i
WHERE i.tenant_id = ? AND i.sku_id IN (SELECT sku_id FROM hot_sku WHERE report = ?)
ORDER BY i.turnover_days DESC`
	case DBMember:
		return mark + `
SELECT m.member_id, m.level, m.rfm_recency, m.rfm_freq, m.rfm_monetary, m.tag_ids
FROM member m
WHERE m.tenant_id = ? AND m.status = 'active'
ORDER BY m.rfm_monetary DESC`
	case DBMarketing:
		return mark + `
SELECT c.campaign_id, c.channel, c.cost, c.coupon_id, c.roi
FROM campaign_perf c
WHERE c.tenant_id = ? AND c.start_at BETWEEN ? AND ?
ORDER BY c.roi DESC`
	case DBSettlement:
		return mark + `
SELECT s.settlement_id, s.order_id, s.amount, s.fee, s.status, s.settled_at
FROM settlement s
WHERE s.tenant_id = ? AND s.settled_at BETWEEN ? AND ?
ORDER BY s.settled_at DESC`
	}
	return mark + "SELECT 1"
}

// RenderSlowLog 把记录渲染成 MySQL 慢查询日志风格的文本。
func RenderSlowLog(recs []BranchRecord) string {
	var b strings.Builder
	b.WriteString("# 跨库报表证据实验室 · 慢查询日志（确定性合成数据集）\n")
	b.WriteString(fmt.Sprintf("# slow_query_threshold_ms=%d seed=%d records=%d\n", SlowThresholdMS, Seed, len(recs)))
	b.WriteString("# 每条记录对应应用现状循环中的一次库查询；Query_time 即对账用的分支耗时(ms 整数口径)\n\n")
	ts := 1796551200 // 固定基准时间 2026-12-06T00:00:00Z 附近，保证产物确定性
	for i, r := range recs {
		ts += 7
		b.WriteString(fmt.Sprintf("# Query_time: %d.%03d  Lock_time: %d.%03d  Rows_sent: %d  Rows_examined: %d\n",
			r.ElapsedMS/1000, r.ElapsedMS%1000, r.LockTimeMS/1000, r.LockTimeMS%1000, r.RowsSent, r.RowsExamined))
		b.WriteString(fmt.Sprintf("# QueryID: %s  Group: %s  Report: %s(%s)  DB: %s(%s)  HeavyAnchor: %v\n",
			r.QueryID, r.Group, r.ReportID, r.ReportName, r.DBID, r.DBName, r.HeavyAnchor))
		b.WriteString(fmt.Sprintf("SET timestamp=%d;\n", ts))
		b.WriteString(strings.TrimSpace(r.SQL))
		b.WriteString("\n;\n\n")
		_ = i
	}
	return b.String()
}
