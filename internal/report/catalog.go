// Package report 演示并核对软删除标记在统计口径中的影响。
//
// 背景：运营报表按全量行计数（不带 deleted 过滤），前台列表只展示未删除行，
// 两边口径从建表起就不同。本包用确定性数据集、两套计数执行器和 12 张对外报表
// 目录，把口径差异、统一口径、历史月报冲突和必过滤查询集合全部做成可执行核对。
package report

// Product 是商品表的一行。
type Product struct {
	ID       int64
	Category string // 分类
	Brand    string // 品牌
	Channel  string // 渠道
	Status   string // 在售状态
	Listed   bool   // 是否上架
	Price    int64  // 单价（元）
	Deleted  bool   // 软删除标记：true 表示已删，前台列表不可见
}

// 维度取值，数据集生成与报表谓词共用同一组常量。
const (
	CatElectronics = "电子"
	CatApparel     = "服饰"
	CatHome        = "家居"
	CatBeauty      = "美妆"
	CatFood        = "食品"
	CatBooks       = "图书"

	Brand1 = "B1"
	Brand2 = "B2"
	Brand3 = "B3"
	Brand4 = "B4"
	Brand5 = "B5"

	ChannelSelf     = "自营"
	ChannelPlatform = "平台"
	ChannelThird    = "第三方"

	StatusOn  = "在售"
	StatusOff = "下架"

	// HighValueFloor 是高价值价格段下限（元）。
	HighValueFloor = 500
)

// Predicate 是报表自带的业务谓词；nil 表示无条件（数全表）。
// 注意：谓词里不允许出现 Deleted，删除过滤只能由计数执行器统一施加。
type Predicate func(Product) bool

// Query 描述一条统计查询。
type Query struct {
	ID       string
	Name     string
	External bool // 是否对外报表查询：对外即必须带软删除过滤
	Pred     Predicate
}

// Catalog 返回全部统计查询：R01–R12 是对外报表，I01–I02 是内部查询。
func Catalog() []Query {
	return []Query{
		// ---- 对外报表集合 S：12 张，全部必须带 deleted=false 过滤 ----
		{ID: "R01", Name: "商品总数", External: true, Pred: nil},
		{ID: "R02", Name: "服饰分类商品数", External: true, Pred: func(p Product) bool {
			return p.Category == CatApparel
		}},
		{ID: "R03", Name: "自营渠道商品数", External: true, Pred: func(p Product) bool {
			return p.Channel == ChannelSelf
		}},
		{ID: "R04", Name: "在售状态商品数", External: true, Pred: func(p Product) bool {
			return p.Status == StatusOn
		}},
		{ID: "R05", Name: "B2 品牌商品数", External: true, Pred: func(p Product) bool {
			return p.Brand == Brand2
		}},
		{ID: "R06", Name: "高价值价格段商品数", External: true, Pred: func(p Product) bool {
			return p.Price >= HighValueFloor
		}},
		{ID: "R07", Name: "电子×自营交叉商品数", External: true, Pred: func(p Product) bool {
			return p.Category == CatElectronics && p.Channel == ChannelSelf
		}},
		{ID: "R08", Name: "已上架商品数", External: true, Pred: func(p Product) bool {
			return p.Listed
		}},
		{ID: "R09", Name: "在售高价值商品数", External: true, Pred: func(p Product) bool {
			return p.Status == StatusOn && p.Price >= HighValueFloor
		}},
		{ID: "R10", Name: "电子未上架商品数", External: true, Pred: func(p Product) bool {
			return p.Category == CatElectronics && !p.Listed
		}},
		{ID: "R11", Name: "第三方在售商品数", External: true, Pred: func(p Product) bool {
			return p.Channel == ChannelThird && p.Status == StatusOn
		}},
		{ID: "R12", Name: "家居×B3 交叉商品数", External: true, Pred: func(p Product) bool {
			return p.Category == CatHome && p.Brand == Brand3
		}},

		// ---- 内部查询：不在对外报表集合内，禁止套删除过滤 ----
		{ID: "I01", Name: "软删行审计（只数已删行）", External: false, Pred: func(p Product) bool {
			return p.Deleted
		}},
		{ID: "I02", Name: "全量归档（数物理表全部行）", External: false, Pred: nil},
	}
}

// ExternalReports 返回必须带软删除过滤的查询集合 S，即全部对外报表查询。
func ExternalReports() []Query {
	var s []Query
	for _, q := range Catalog() {
		if q.External {
			s = append(s, q)
		}
	}
	return s
}
