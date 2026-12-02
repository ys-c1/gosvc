// Package softdel 用可执行的唯一键模型复现软删与唯一索引的冲突。
//
// 模型里的唯一性与 SQLite / PostgreSQL 的默认语义一致：复合唯一键中任一
// 分量为 NULL 时该键与任何键都不相等（NULLS DISTINCT），因此活行的
// deleted_at 为 NULL 时，两条活行可以同时存在。
//
// 四个受测方案对应四类真实 DDL：
//
//	UNIQUE(name)                  —— 删除行仍占用名字
//	UNIQUE(name, deleted_at)      —— 时间戳并入键，活行为 NULL，活行唯一性丢失
//	UNIQUE(name, del_flag)        —— 常量删除标记并入键，最多 0/1 两类各一行
//	FILTERED(name) + 历史部分索引 —— 谓词实现，活行唯一且可重建
package softdel

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Field 是可并入唯一键的字段。名字本身是锚点，始终在键里。
type Field string

const (
	FieldTenant    Field = "tenant"
	FieldDelFlag   Field = "del_flag"
	FieldDeletedAt Field = "deleted_at"
	FieldRowID     Field = "row_id"
)

// FoldableFields 是数据模型里除名字之外可用于拼唯一键的四个字段。
var FoldableFields = []Field{FieldTenant, FieldDelFlag, FieldDeletedAt, FieldRowID}

var (
	ErrVacuousKey = errors.New("行号并入键后任意两行都不同，唯一约束失效")
	ErrNullLive   = errors.New("删除时间戳为 NULL 时活行互不冲突，活行唯一性丢失")
	ErrNoRecreate = errors.New("键中没有删除标记，软删行仍占用名字")
)

// Combination 是一个可并入键的字段组合（不含必选的名字锚点）。
type Combination struct {
	Fields []Field
}

// Key 返回组合对应的唯一键声明。
func (c Combination) Key() string {
	parts := []string{"name"}
	for _, f := range c.Fields {
		parts = append(parts, string(f))
	}
	return "UNIQUE(" + strings.Join(parts, ", ") + ")"
}

// Validate 判断组合能否同时满足：活行唯一、软删后可重建、历史至少可存一条。
func (c Combination) Validate() error {
	has := func(f Field) bool {
		for _, x := range c.Fields {
			if x == f {
				return true
			}
		}
		return false
	}
	switch {
	case has(FieldRowID):
		return ErrVacuousKey
	case has(FieldDeletedAt):
		// 活行的 deleted_at 是 NULL；按 NULLS DISTINCT，两条活行的键不相等，
		// 同名的重复创建会被放行，活行唯一性丢失。
		return ErrNullLive
	case !has(FieldDelFlag):
		// 没有删除标记，活行与删除行共用同一个键值，删除行继续占名。
		return ErrNoRecreate
	}
	return nil
}

// Combinations 枚举全部 2^4 = 16 个字段组合，含空组合。
func Combinations() []Combination {
	n := len(FoldableFields)
	out := make([]Combination, 0, 1<<n)
	for mask := 0; mask < 1<<n; mask++ {
		fs := make([]Field, 0, n)
		for i, f := range FoldableFields {
			if mask&(1<<i) != 0 {
				fs = append(fs, f)
			}
		}
		out = append(out, Combination{Fields: fs})
	}
	return out
}

// ViableCombinations 返回通过 Validate 的组合。
func ViableCombinations() []Combination {
	var out []Combination
	for _, c := range Combinations() {
		if c.Validate() == nil {
			out = append(out, c)
		}
	}
	return out
}

// SchemeID 是受测的唯一约束实现名。
type SchemeID string

const (
	// SchemeName 是 UNIQUE(name)。
	SchemeName SchemeID = "UNIQUE(name)"
	// SchemeStamp 是 UNIQUE(name, deleted_at)，活行为 NULL。
	SchemeStamp SchemeID = "UNIQUE(name, deleted_at)"
	// SchemeFlag 是 UNIQUE(name, del_flag)，常量删除标记。
	SchemeFlag SchemeID = "UNIQUE(name, del_flag)"
	// SchemeFiltered 是活行部分唯一索引（历史另建 UNIQUE(name, deleted_at)）。
	SchemeFiltered SchemeID = "UNIQUE(name) WHERE deleted_at IS NULL"
)

// OpKind 是操作种类。
type OpKind string

const (
	OpCreate     OpKind = "create"
	OpSoftDelete OpKind = "soft_delete"
)

// Conflict 是一次被唯一约束拒绝的操作。
type Conflict struct {
	Op      OpKind   `json:"op"`
	Scheme  SchemeID `json:"scheme"`
	Tenant  string   `json:"tenant"`
	Name    string   `json:"name"`
	Attempt int      `json:"attempt"`
	Reason  string   `json:"reason"`
}

// Row 是一行商品。DeletedAt 为 0 表示 NULL（活行）。
type Row struct {
	ID        int64
	Tenant    string
	Name      string
	DeletedAt int64
	DelFlag   int
}

// Live 报告是否活行。
func (r Row) Live() bool { return r.DeletedAt == 0 }

// Store 是按某个唯一约束实现执行创建与软删的存储。
type Store struct {
	Scheme    SchemeID
	Retention int // 同名字历史行保留条数上限；0 表示不保留

	rows []Row

	nextID int64
	clock  int64

	CreateAttempts  int
	CreateConflicts int
	DeleteAttempts  int
	DeleteConflicts int
	attemptsByName  map[string]int

	conflicts []Conflict
	purged    int
}

// NewStore 建一个使用指定约束实现的存储。Retention 是业务清理策略：
// 约束本身允许多少历史，由 Scheme 决定。
func NewStore(scheme SchemeID, retention int) *Store {
	return &Store{Scheme: scheme, Retention: retention, attemptsByName: map[string]int{}}
}

// Rows 返回当前行集（只读快照）。
func (s *Store) Rows() []Row { return append([]Row(nil), s.rows...) }

// Conflicts 返回全部冲突记录。
func (s *Store) Conflicts() []Conflict { return append([]Conflict(nil), s.conflicts...) }

// Purged 返回被业务清理掉的历史行数。
func (s *Store) Purged() int { return s.purged }

// LiveCount 返回某名字的活行数。
func (s *Store) LiveCount(tenant, name string) int {
	n := 0
	for _, r := range s.rows {
		if r.Tenant == tenant && r.Name == name && r.Live() {
			n++
		}
	}
	return n
}

// HistoryCount 返回某名字的历史行数。
func (s *Store) HistoryCount(tenant, name string) int {
	n := 0
	for _, r := range s.rows {
		if r.Tenant == tenant && r.Name == name && !r.Live() {
			n++
		}
	}
	return n
}

// Create 尝试插入一条活行。返回是否成功；冲突时给出冲突记录。
func (s *Store) Create(tenant, name string) (bool, *Conflict) {
	s.CreateAttempts++
	s.attemptsByName[name]++
	attempt := s.attemptsByName[name]
	cand := Row{ID: s.nextID + 1, Tenant: tenant, Name: name}
	if s.createCollides(cand) {
		s.CreateConflicts++
		c := Conflict{Op: OpCreate, Scheme: s.Scheme, Tenant: tenant, Name: name,
			Attempt: attempt, Reason: "同名键已被占用"}
		s.conflicts = append(s.conflicts, c)
		return false, &c
	}
	s.nextID++
	s.rows = append(s.rows, cand)
	return true, nil
}

// createCollides 按方案比较候选活行与现有行。
func (s *Store) createCollides(cand Row) bool {
	for _, r := range s.rows {
		if r.Tenant != cand.Tenant || r.Name != cand.Name {
			continue
		}
		switch s.Scheme {
		case SchemeName:
			return true // 活行、删除行共用 name 键
		case SchemeStamp:
			// 任一侧 deleted_at 为 NULL 时键不相等；活行候选恒为 NULL，
			// 因此永不冲突 —— 这正是活行唯一性丢失的地方。
			if r.DeletedAt == 0 || cand.DeletedAt == 0 {
				continue
			}
			if r.DeletedAt == cand.DeletedAt {
				return true
			}
		case SchemeFlag:
			if r.DelFlag == cand.DelFlag {
				return true
			}
		case SchemeFiltered:
			// 只在活行集合内做唯一（WHERE deleted_at IS NULL）。
			if r.Live() && cand.Live() {
				return true
			}
		}
	}
	return false
}

// SoftDelete 软删该名字的全部活行，并按 Retention 清理历史。
// 返回实际置为删除状态的行数与本次产生的删除冲突。
func (s *Store) SoftDelete(tenant, name string) (int, []Conflict) {
	s.DeleteAttempts++

	// 业务清理：为本次删除腾出历史位置。Retention 小于 1 时先清空，
	// 因此“保留一条历史”的方案不会在删除时撞上旧墓碑。
	s.purgeHistory(tenant, name, s.Retention-1)

	live := s.liveRows(tenant, name)
	deleted := 0
	var got []Conflict
	for _, idx := range live {
		cand := s.rows[idx]
		s.clock++
		cand.DeletedAt = s.clock
		cand.DelFlag = 1
		if s.deleteCollides(idx, cand) {
			s.clock-- // 该行保持活行
			s.DeleteConflicts++
			c := Conflict{Op: OpSoftDelete, Scheme: s.Scheme, Tenant: tenant, Name: name,
				Attempt: s.DeleteAttempts, Reason: "写入删除标记时撞历史键"}
			s.conflicts = append(s.conflicts, c)
			got = append(got, c)
			continue
		}
		s.rows[idx] = cand
		deleted++
	}
	s.purgeHistory(tenant, name, s.Retention)
	return deleted, got
}

// deleteCollides 判断把某活行写为删除态后是否撞上其他行的历史键。
func (s *Store) deleteCollides(self int, cand Row) bool {
	for i, r := range s.rows {
		if i == self {
			continue
		}
		if r.Tenant != cand.Tenant || r.Name != cand.Name {
			continue
		}
		switch s.Scheme {
		case SchemeName:
			return true
		case SchemeStamp, SchemeFiltered:
			// 历史部分索引 UNIQUE(name, deleted_at) WHERE deleted_at IS NOT NULL。
			if r.DeletedAt != 0 && r.DeletedAt == cand.DeletedAt {
				return true
			}
		case SchemeFlag:
			if r.DelFlag == 1 && cand.DelFlag == 1 {
				return true
			}
		}
	}
	return false
}

func (s *Store) liveRows(tenant, name string) []int {
	var out []int
	for i, r := range s.rows {
		if r.Tenant == tenant && r.Name == name && r.Live() {
			out = append(out, i)
		}
	}
	return out
}

// purgeHistory 物理删除最旧的历史行，直到不超过 keep 条。
func (s *Store) purgeHistory(tenant, name string, keep int) {
	if keep < 0 {
		keep = 0
	}
	type item struct {
		idx int
		at  int64
	}
	var hist []item
	for i, r := range s.rows {
		if r.Tenant == tenant && r.Name == name && !r.Live() {
			hist = append(hist, item{idx: i, at: r.DeletedAt})
		}
	}
	if len(hist) <= keep {
		return
	}
	sort.Slice(hist, func(i, j int) bool { return hist[i].at < hist[j].at })
	drop := len(hist) - keep
	dropIdx := map[int]bool{}
	for _, it := range hist[:drop] {
		dropIdx[it.idx] = true
	}
	var kept []Row
	for i, r := range s.rows {
		if dropIdx[i] {
			s.purged++
			continue
		}
		kept = append(kept, r)
	}
	s.rows = kept
}

// ProbeLiveUniqueness 连续创建同名两次，返回放行的活行数（应当为 1）。
func ProbeLiveUniqueness(scheme SchemeID, tenant, name string) int {
	st := NewStore(scheme, 0)
	st.Create(tenant, name)
	st.Create(tenant, name)
	return st.LiveCount(tenant, name)
}

// ProbeLiveAfterSoftDelete 先建一条、软删、再建同名，返回活行数（应当为 1）。
// SchemeStamp 在此放行 1 条活行，但它的活行唯一性缺失出现在
// “软删前再建一条”的路径上，由 ProbeLiveUniqueness 揭示。
func ProbeLiveAfterSoftDelete(scheme SchemeID, tenant, name string) int {
	st := NewStore(scheme, 1)
	st.Create(tenant, name)
	st.SoftDelete(tenant, name)
	st.Create(tenant, name)
	return st.LiveCount(tenant, name)
}

// HistoryCapProbe 检查同一名字在业务想留两条历史（Retention=2）时，
// 约束本身实际允许保留多少条历史。返回历史条数、活行数与删除冲突数。
// 删除冲突表示“第二条历史写不进去”，此时行保持活态。
func HistoryCapProbe(scheme SchemeID, tenant, name string) (history, live, deleteConflicts int) {
	st := NewStore(scheme, 2)
	st.Create(tenant, name)
	st.SoftDelete(tenant, name) // 第 1 条历史
	st.Create(tenant, name)
	st.SoftDelete(tenant, name) // 想留第 2 条历史
	return st.HistoryCount(tenant, name), st.LiveCount(tenant, name), st.DeleteConflicts
}

// LogOp 是操作日志里的一条意图。
type LogOp struct {
	Kind           OpKind `json:"kind"`
	Name           string `json:"name"`
	ExpectConflict bool   `json:"expect_conflict"`
}

// WorkloadLog 生成与 RunWorkload 完全对应的操作日志：
// 每个名字重建设 K 次，第 i+1 次创建前已软删第 i 次创建的行。
// 按业务意图，这些创建全部合法，预期冲突数为 0。
func WorkloadLog(names []string, k int) []LogOp {
	var ops []LogOp
	for _, name := range names {
		for i := 0; i < k; i++ {
			ops = append(ops, LogOp{Kind: OpCreate, Name: name})
			ops = append(ops, LogOp{Kind: OpSoftDelete, Name: name})
		}
	}
	return ops
}

// RunWorkload 以固定操作序列跑一组：每个名字做 K 次“创建→软删”。
// 期望冲突由 WorkloadLog 给出：0。
func RunWorkload(group string, scheme SchemeID, tenant string, names []string, k, retention int) GroupResult {
	st := NewStore(scheme, retention)
	perName := make([]NameStats, 0, len(names))
	for _, name := range names {
		beforeC := st.CreateConflicts
		beforeD := st.DeleteConflicts
		for i := 0; i < k; i++ {
			if ok, _ := st.Create(tenant, name); ok {
				st.SoftDelete(tenant, name)
			}
		}
		perName = append(perName, NameStats{
			Name:            name,
			CreateAttempts:  k,
			CreateConflicts: st.CreateConflicts - beforeC,
			DeleteConflicts: st.DeleteConflicts - beforeD,
			LiveRows:        st.LiveCount(tenant, name),
			HistoryRows:     st.HistoryCount(tenant, name),
		})
	}

	r := GroupResult{
		Group:           group,
		Scheme:          scheme,
		CreatesPerName:  k,
		Retention:       retention,
		Names:           append([]string(nil), names...),
		CreateAttempts:  st.CreateAttempts,
		CreateConflicts: st.CreateConflicts,
		DeleteAttempts:  st.DeleteAttempts,
		DeleteConflicts: st.DeleteConflicts,
		PerName:         perName,
	}
	r.ConflictRatePct = pct(r.CreateConflicts, r.CreateAttempts)
	// 操作日志按业务意图判定：删除后重建合法，预期 0 次冲突。
	r.LogExpectedPct = pct(0, r.CreateAttempts)
	r.DeviationPP = r.ConflictRatePct - r.LogExpectedPct

	for i := range perName {
		ns := &perName[i]
		ns.ConflictRatePct = pct(ns.CreateConflicts, ns.CreateAttempts)
		ns.LogExpectedPct = 0
		ns.DeviationPP = ns.ConflictRatePct
		if ns.CreateConflicts > 0 {
			reason := fmt.Sprintf("软删行仍在键上：%d 次重建全部被拒", ns.CreateConflicts)
			if scheme == SchemeStamp {
				reason = fmt.Sprintf("活行键为 NULL 互不相等：%d 条活行并存", ns.LiveRows)
			}
			r.Deviating = append(r.Deviating, Deviation{
				Name:        ns.Name,
				Scheme:      scheme,
				MeasuredPct: ns.ConflictRatePct,
				LogPct:      ns.LogExpectedPct,
				DeviationPP: ns.DeviationPP,
				Note:        reason,
			})
		}
	}
	return r
}

func pct(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return 100 * float64(a) / float64(b)
}

// NameStats 是单名字的工作负载结果。
type NameStats struct {
	Name            string     `json:"name"`
	CreateAttempts  int        `json:"create_attempts"`
	CreateConflicts int        `json:"create_conflicts"`
	DeleteConflicts int        `json:"delete_conflicts"`
	ConflictRatePct float64    `json:"conflict_rate_pct"`
	LogExpectedPct  float64    `json:"log_expected_pct"`
	DeviationPP     float64    `json:"deviation_pp"`
	LiveRows        int        `json:"live_rows"`
	HistoryRows     int        `json:"history_rows"`
	Conflicts       []Conflict `json:"conflicts,omitempty"`
}

// Deviation 是冲突率与操作日志不一致的一次记录。
type Deviation struct {
	Name        string   `json:"name"`
	Scheme      SchemeID `json:"scheme"`
	MeasuredPct float64  `json:"measured_pct"`
	LogPct      float64  `json:"log_pct"`
	DeviationPP float64  `json:"deviation_pp"`
	Note        string   `json:"note"`
}

// GroupResult 是一组（方案 × 同名创建次数）的结果。
type GroupResult struct {
	Group           string      `json:"group"`
	Scheme          SchemeID    `json:"scheme"`
	CreatesPerName  int         `json:"creates_per_name"`
	Retention       int         `json:"history_retention"`
	Names           []string    `json:"names"`
	CreateAttempts  int         `json:"create_attempts"`
	CreateConflicts int         `json:"create_conflicts"`
	DeleteAttempts  int         `json:"delete_attempts"`
	DeleteConflicts int         `json:"delete_conflicts"`
	ConflictRatePct float64     `json:"conflict_rate_pct"`
	LogExpectedPct  float64     `json:"log_expected_pct"`
	DeviationPP     float64     `json:"deviation_pp"`
	PerName         []NameStats `json:"per_name"`
	Deviating       []Deviation `json:"deviating,omitempty"`
}

// ConflictCountProbe 直接验证“冲突次数等于软删后的重复创建次数”：
// 对 K=2..12 的重建序列，返回实测冲突数与理论值 K-1。
func ConflictCountProbe(scheme SchemeID, tenant, name string, maxK int) []struct{ K, Conflicts, RepeatCreates int } {
	var out []struct{ K, Conflicts, RepeatCreates int }
	for k := 2; k <= maxK; k++ {
		st := NewStore(scheme, 1)
		for i := 0; i < k; i++ {
			if ok, _ := st.Create(tenant, name); ok {
				st.SoftDelete(tenant, name)
			}
		}
		out = append(out, struct{ K, Conflicts, RepeatCreates int }{k, st.CreateConflicts, k - 1})
	}
	return out
}
