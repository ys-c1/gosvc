package audit

import (
	"context"
	"fmt"
	"time"
)

// Clock 抽象时间，便于测试推进时钟；生产用 RealClock。
type Clock interface {
	Now() time.Time
}

// RealClock 读系统时钟（UTC 归一由调用处处理）。
type RealClock struct{}

// Now 返回当前时间。
func (RealClock) Now() time.Time { return time.Now() }

// SweepStats 是一轮清扫的可观测结果。
type SweepStats struct {
	At       time.Time
	Migrated int      // 热存 -> 冷段 的记录数
	Exported int      // 本轮导出归档的记录数
	Purged   int      // 本轮到期删除的记录数
	Bundles  []string // 本轮产生的归档包 ID
	Warnings []string // 不阻断但需要告警的事项（如到期未导出）
}

// Manager 把策略、热存、冷存、归档串成生命周期清扫器。
// 生产环境由定时任务（如每 10 分钟/每日）调用 RunOnce，
// 并把 SweepStats 中的 Warnings/错误接入告警。
type Manager struct {
	policy PolicySet
	hot    *Store
	cold   *ColdStore
	arch   Exporter
	clock  Clock

	last SweepStats
}

// NewManager 建清扫器并校验策略与依赖。
func NewManager(policy PolicySet, hot *Store, cold *ColdStore, arch Exporter, clock Clock) (*Manager, error) {
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	if hot == nil || cold == nil || arch == nil {
		return nil, fmt.Errorf("audit: Manager 缺少 hot/cold/archive 依赖")
	}
	if clock == nil {
		clock = RealClock{}
	}
	return &Manager{policy: policy, hot: hot, cold: cold, arch: arch, clock: clock}, nil
}

// Policy 返回当前策略集。
func (m *Manager) Policy() PolicySet { return m.policy }

// LastStats 返回最近一轮清扫统计。
func (m *Manager) LastStats() SweepStats { return m.last }

// RunOnce 执行一轮生命周期推进：
//  1. 超过各类型 HotTTL 的热存记录迁入冷段（按 Kind 分段）；
//  2. 进入“到期前导出窗口”且尚未导出的冷记录导出归档并打标记；
//  3. 超过 Retention 的记录：要求 Export 的类型必须已有归档标记，
//     否则跳过删除并告警（导出失败绝不删数据）；不要求导出的类型直接清理。
func (m *Manager) RunOnce() (SweepStats, error) {
	now := m.clock.Now().UTC()
	st := SweepStats{At: now, Bundles: []string{}}

	// 1) 热存 -> 冷存。
	movable := m.hot.DrainMovable(now, func(k Kind) time.Duration {
		t, err := m.policy.TierFor(k)
		if err != nil {
			return 0
		}
		return t.HotTTL
	})
	if len(movable) > 0 {
		groups := groupByKind(movable)
		for k, recs := range groups {
			if _, err := m.cold.WriteSegment(recs); err != nil {
				return st, fmt.Errorf("audit: 冷存迁移失败(kind=%s): %w", k, err)
			}
			st.Migrated += len(recs)
		}
	}

	// 2) 到期前导出（含已过保留期但此前导出失败的补偿）。
	recs, err := m.cold.All()
	if err != nil {
		return st, fmt.Errorf("audit: 读冷存失败: %w", err)
	}
	var dueExport []Record
	for _, r := range recs {
		tier, err := m.policy.TierFor(r.Kind)
		if err != nil {
			st.Warnings = append(st.Warnings, err.Error())
			continue
		}
		if !tier.Export || r.ExportedBundle != "" {
			continue
		}
		age := now.Sub(r.Time)
		if age >= tier.Retention-tier.ExportLead {
			dueExport = append(dueExport, r)
		}
	}
	if len(dueExport) > 0 {
		bundle, err := m.arch.Export(dueExport, ExportOptions{
			Policy:   m.policy.Name,
			Operator: "sweeper",
		})
		if err != nil {
			// 安全闸：导出失败时本轮不做任何删除，等待下轮补偿。
			st.Warnings = append(st.Warnings, fmt.Sprintf("归档导出失败，%d 条记录保留待重试: %v", len(dueExport), err))
			m.last = st
			return st, fmt.Errorf("audit: 归档导出失败，禁止到期删除: %w", err)
		}
		marks := make(map[string]string, len(dueExport))
		for _, r := range dueExport {
			marks[r.ID] = bundle.ID
		}
		if _, err := m.cold.UpdateRecords(nil, marks); err != nil {
			return st, fmt.Errorf("audit: 回写导出标记失败: %w", err)
		}
		st.Exported += len(dueExport)
		st.Bundles = append(st.Bundles, bundle.ID)
	}

	// 3) 到期清理。
	recs, err = m.cold.All()
	if err != nil {
		return st, fmt.Errorf("audit: 重读冷存失败: %w", err)
	}
	drop := map[string]struct{}{}
	for _, r := range recs {
		tier, err := m.policy.TierFor(r.Kind)
		if err != nil {
			st.Warnings = append(st.Warnings, err.Error())
			continue
		}
		if now.Sub(r.Time) < tier.Retention {
			continue
		}
		if tier.Export && r.ExportedBundle == "" {
			st.Warnings = append(st.Warnings,
				fmt.Sprintf("记录 %s(kind=%s) 已过保留期但无归档包，跳过删除", r.ID, r.Kind))
			continue
		}
		drop[r.ID] = struct{}{}
	}
	if len(drop) > 0 {
		n, err := m.cold.UpdateRecords(drop, nil)
		if err != nil {
			return st, fmt.Errorf("audit: 到期清理失败: %w", err)
		}
		st.Purged = n
	}

	m.last = st
	return st, nil
}

// ExportRange 是合规人工/工单触发的按需导出：按时间范围与类型从
// 热存+冷存检索记录并打成归档包，返回清单（可随后 Verify）。
func (m *Manager) ExportRange(ctx context.Context, from, to time.Time, kinds []Kind, operator string) (Bundle, error) {
	q := Query{From: from, To: to, Kinds: kinds, Limit: maxQueryLimit}
	svc := NewQueryService(m.hot, m.cold)
	page, err := svc.Query(ctx, q)
	if err != nil {
		return Bundle{}, err
	}
	if len(page.Items) == 0 {
		return Bundle{}, fmt.Errorf("audit: 导出范围无记录")
	}
	return m.arch.Export(page.Items, ExportOptions{Policy: m.policy.Name, Operator: operator})
}

func groupByKind(rs []Record) map[Kind][]Record {
	g := make(map[Kind][]Record)
	for _, r := range rs {
		g[r.Kind] = append(g[r.Kind], r)
	}
	return g
}
