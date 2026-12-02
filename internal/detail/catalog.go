// Package detail 实现订单详情接口的 40 字段目录、确定性数据构造与按需裁剪。
//
// 现状（题面）：GET /orders/:id/detail 写死返回 40 个字段的全量 DTO，
// 主前端只用其中 3 个；本包在不改变默认行为（不带 fields/view 仍返回全量 40）
// 的前提下，提供字段白名单投影：
//
//   - 必保公共集 CommonKeys()：各端用量集合的交集（本例 3 个），
//     任何投影都会与它取并集，调用方无法裁掉；
//   - ?fields=a,b,c：显式字段清单（按目录序输出），未知字段返回 ErrUnknownField；
//   - ?view=core|mobile|pc|full|mini|bi：命名视图，集合来自 catalog.json；
//   - 渲染只把选中的键放进 map 再 json.Marshal，未选字段不参与序列化、不进响应体。
package detail

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
)

// ErrUnknownField 表示请求了目录中不存在的字段。
var ErrUnknownField = errors.New("未知字段")

//go:embed catalog.json
var catalogJSON []byte

// Field 是一个响应字段的元数据。
type Field struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Category string `json:"category"`
	Common bool   `json:"common"`
	Kind   string `json:"kind"`
}

// ClientProfile 描述一个端的实际用量集合（用于公共集判定与缓存碎片化仿真）。
type ClientProfile struct {
	ID   string   `json:"id"`
	Name string   `json:"name"`
	Uses []string `json:"uses"`
}

// Group 是四组实验/对账字段组。
type Group struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	View       string   `json:"view"`
	FieldCount int      `json:"field_count"`
	Fields     []string `json:"fields"`
}

// CatalogFile 是 catalog.json 的顶层结构（Go 与 analysis 脚本共用同一事实源）。
type CatalogFile struct {
	SchemaVersion int              `json:"schema_version"`
	Domain        string           `json:"domain"`
	Endpoint      string           `json:"endpoint"`
	Seed          int64            `json:"seed"`
	BudgetBytes   int              `json:"budget_bytes"`
	BudgetNote    string           `json:"budget_note"`
	CommonFields  []string         `json:"common_fields"`
	CommonNote    string           `json:"common_note"`
	Clients       []ClientProfile  `json:"clients"`
	Groups        []Group          `json:"groups"`
	Fields        []Field          `json:"fields"`
}

// Cat 是加载后的全局目录（embed 内容固定，加载失败只能是打包错误）。
var Cat = mustLoad()

func mustLoad() *CatalogFile {
	var c CatalogFile
	if err := json.Unmarshal(catalogJSON, &c); err != nil {
		panic(fmt.Sprintf("detail: 解析 catalog.json 失败: %v", err))
	}
	if len(c.Fields) != 40 {
		panic(fmt.Sprintf("detail: catalog 字段数应为 40，实为 %d", len(c.Fields)))
	}
	return &c
}

// FieldIndex 返回 key -> 字段元数据。
func (c *CatalogFile) FieldIndex() map[string]Field {
	m := make(map[string]Field, len(c.Fields))
	for _, f := range c.Fields {
		m[f.Key] = f
	}
	return m
}

// AllKeys 按目录声明顺序返回全部 40 个字段键。
func (c *CatalogFile) AllKeys() []string {
	out := make([]string, len(c.Fields))
	for i, f := range c.Fields {
		out[i] = f.Key
	}
	return out
}

// CommonKeys 返回必保公共字段（目录序）。
func (c *CatalogFile) CommonKeys() []string {
	idx := c.FieldIndex()
	out := make([]string, 0, len(c.CommonFields))
	for _, f := range c.Fields {
		if meta, ok := idx[f.Key]; ok && meta.Common {
			out = append(out, f.Key)
		}
	}
	return out
}

// ViewSet 按视图名返回字段集（四组 + 各端 profile 都可作为命名视图）。
func (c *CatalogFile) ViewSet(view string) ([]string, bool) {
	for _, g := range c.Groups {
		if g.View == view || g.ID == view {
			return append([]string(nil), g.Fields...), true
		}
	}
	for _, cl := range c.Clients {
		if cl.ID == view {
			return append([]string(nil), cl.Uses...), true
		}
	}
	return nil, false
}

// IntersectionOfClients 返回所有端用量集合的交集（排序后）。
func (c *CatalogFile) IntersectionOfClients() []string {
	if len(c.Clients) == 0 {
		return nil
	}
	set := map[string]int{}
	for _, cl := range c.Clients {
		seen := map[string]bool{}
		for _, k := range cl.Uses {
			if !seen[k] {
				set[k]++
				seen[k] = true
			}
		}
	}
	var out []string
	for k, n := range set {
		if n == len(c.Clients) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// SelectKeys 解析 fields/view 选择并与公共集取并集，结果按目录序去重。
//
//	fieldsParam 非空：逗号分隔的显式字段清单；
//	viewParam 非空：命名视图；
//	两者皆空：默认全量 40（保持写死全量的旧行为）。
func SelectKeys(fieldsParam, viewParam string) ([]string, error) {
	c := Cat
	var requested []string
	switch {
	case fieldsParam != "":
		for _, k := range splitCSV(fieldsParam) {
			if k == "" {
				continue
			}
			if _, ok := c.FieldIndex()[k]; !ok {
				return nil, fmt.Errorf("%w: %q", ErrUnknownField, k)
			}
			requested = append(requested, k)
		}
	case viewParam != "":
		keys, ok := c.ViewSet(viewParam)
		if !ok {
			return nil, fmt.Errorf("%w: view=%q", ErrUnknownField, viewParam)
		}
		requested = keys
	default:
		requested = c.AllKeys()
	}

	keep := map[string]bool{}
	for _, k := range c.CommonFields {
		keep[k] = true // 公共字段强制保留
	}
	for _, k := range requested {
		keep[k] = true
	}
	out := make([]string, 0, len(keep))
	for _, f := range c.Fields {
		if keep[f.Key] {
			out = append(out, f.Key)
		}
	}
	return out, nil
}

func splitCSV(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == ',' {
			out = append(out, cur)
			cur = ""
			continue
		}
		cur += string(r)
	}
	out = append(out, cur)
	return out
}
