// 命令 softdelcompare 用进程内唯一键模型跑四组同名创建，并枚举唯一约束的字段组合。
//
// 四组 = {UNIQUE(name), UNIQUE(name, del_flag)} × {同名创建 3 次, 10 次}，
// 历史保留固定 1 条。每组结果与操作日志（K 次“创建→软删”均为合法意图，
// 预期冲突 0）比对，冲突率偏差逐名字记录。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"gosvc/internal/softdel"
)

const tenant = "acme"

var names = []string{
	"春季限定礼盒",
	"经典帆布托特包",
	"城市通勤双肩包",
	"户外折叠水壶",
	"家居香薰套装",
	"轻量跑步鞋",
}

type comboView struct {
	Fields  []string `json:"fields"`
	Key     string   `json:"key"`
	Verdict string   `json:"verdict"`
}

type probeView struct {
	Scheme          string `json:"scheme"`
	LiveRows        int    `json:"live_rows_after_two_creates"`
	HistoryRowsCap2 int    `json:"history_rows_at_retention_2"`
	DeleteConflicts int    `json:"delete_conflicts_at_retention_2"`
}

type conflictPoint struct {
	K             int `json:"k"`
	Conflicts     int `json:"conflicts"`
	RepeatCreates int `json:"repeat_creates"`
}

type results struct {
	Tenant         string                `json:"tenant"`
	Names          []string              `json:"names"`
	Retention      int                   `json:"history_retention"`
	FoldableFields []string              `json:"foldable_fields"`
	Combinations   []comboView           `json:"combinations"`
	ViableCount    int                   `json:"viable_combination_count"`
	Groups         []softdel.GroupResult `json:"groups"`
	Probes         []probeView           `json:"probes"`
	ConflictCurve  []conflictPoint       `json:"conflict_curve_unique_name"`
}

func main() {
	out := flag.String("out", "exp/softdel/model-results.json", "输出路径")
	flag.Parse()

	r := results{
		Tenant:         tenant,
		Names:          names,
		Retention:      1,
		FoldableFields: fieldNames(softdel.FoldableFields),
	}

	for _, c := range softdel.Combinations() {
		verdict := "可用"
		if err := c.Validate(); err != nil {
			verdict = err.Error()
		}
		r.Combinations = append(r.Combinations, comboView{
			Fields:  fieldNames(c.Fields),
			Key:     c.Key(),
			Verdict: verdict,
		})
	}
	r.ViableCount = len(softdel.ViableCombinations())

	type grp struct {
		name   string
		scheme softdel.SchemeID
		k      int
	}
	for _, g := range []grp{
		{"G1/UNIQUE(name)/k=3", softdel.SchemeName, 3},
		{"G2/UNIQUE(name)/k=10", softdel.SchemeName, 10},
		{"G3/UNIQUE(name,del_flag)/k=3", softdel.SchemeFlag, 3},
		{"G4/UNIQUE(name,del_flag)/k=10", softdel.SchemeFlag, 10},
		{"G5/UNIQUE(name,deleted_at)/k=3", softdel.SchemeStamp, 3},
		{"G6/UNIQUE(name,deleted_at)/k=10", softdel.SchemeStamp, 10},
		{"G7/UNIQUE(name) WHERE deleted_at IS NULL/k=3", softdel.SchemeFiltered, 3},
		{"G8/UNIQUE(name) WHERE deleted_at IS NULL/k=10", softdel.SchemeFiltered, 10},
	} {
		r.Groups = append(r.Groups, softdel.RunWorkload(g.name, g.scheme, tenant, names, g.k, 1))
	}

	for _, scheme := range []softdel.SchemeID{
		softdel.SchemeName, softdel.SchemeStamp, softdel.SchemeFlag, softdel.SchemeFiltered,
	} {
		live := softdel.ProbeLiveUniqueness(scheme, tenant, names[0])
		hist, _, dc := softdel.HistoryCapProbe(scheme, tenant, names[0])
		r.Probes = append(r.Probes, probeView{
			Scheme:          string(scheme),
			LiveRows:        live,
			HistoryRowsCap2: hist,
			DeleteConflicts: dc,
		})
	}

	for _, p := range softdel.ConflictCountProbe(softdel.SchemeName, tenant, names[0], 12) {
		r.ConflictCurve = append(r.ConflictCurve, conflictPoint{p.K, p.Conflicts, p.RepeatCreates})
	}

	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile(*out, append(b, '\n'), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("wrote %s: %d combos (%d viable), %d groups\n", *out, len(r.Combinations), r.ViableCount, len(r.Groups))
}

func fieldNames(fs []softdel.Field) []string {
	out := make([]string, 0, len(fs))
	for _, f := range fs {
		out = append(out, string(f))
	}
	if out == nil {
		out = []string{}
	}
	return out
}
