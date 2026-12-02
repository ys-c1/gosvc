// Package catalog 登记实验使用的五张表及其并发编辑入口。
//
// 必须带版本校验的表集合，按定义等于“存在并发编辑入口的表”：
// 凡是有多个运营/请求可能同时 UPDATE 同一行的表，更新语句必须带 version 谓词；
// 只追加（INSERT）、没有编辑入口的表不产生覆盖，不纳入该集合。
package catalog

// Spec 描述一张表。
type Spec struct {
	Table       string
	Editable    bool   // 是否存在 UPDATE 编辑入口
	Entry       string // 并发编辑入口（HTTP 方法+路径）；只追加表标注“无”
	MustVersion bool   // 是否属于必须带版本校验的集合
	Reason      string
}

// All 是实验的五张表：四张可并发编辑，一张只追加对照。
func All() []Spec {
	return []Spec{
		{Table: "product", Editable: true, Entry: "POST /products/:id/edit", MustVersion: true,
			Reason: "两个运营可同时编辑同一商品，UPDATE 按主键盲写会互相覆盖"},
		{Table: "inventory", Editable: true, Entry: "POST /inventory/:id/adjust", MustVersion: true,
			Reason: "库存调整并发入口，盲写会覆盖他人调整量"},
		{Table: "price", Editable: true, Entry: "POST /prices/:id/change", MustVersion: true,
			Reason: "改价并发入口，后保存覆盖先保存且无留痕"},
		{Table: "customer", Editable: true, Entry: "POST /customers/:id/edit", MustVersion: true,
			Reason: "客户资料并发编辑入口，存在同行多写"},
		{Table: "op_log", Editable: false, Entry: "无（仅 INSERT 追加）", MustVersion: false,
			Reason: "操作日志只追加不更新，没有同行覆盖，不需要版本谓词"},
	}
}

// MustVersionSet 返回必须带版本校验的表名集合。
// 集合 = 有并发编辑入口的表（Editable == true）；只追加表不进入集合。
func MustVersionSet() map[string]bool {
	set := map[string]bool{}
	for _, s := range All() {
		if s.Editable { // 定义即等式：MustVersion 当且仅当 Editable
			set[s.Table] = true
		}
	}
	return set
}

// EditableTables 返回可并发编辑的表。
func EditableTables() []Spec {
	var out []Spec
	for _, s := range All() {
		if s.Editable {
			out = append(out, s)
		}
	}
	return out
}
