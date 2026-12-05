package report

// TotalProducts 是每个数据集的物理表总行数，对应生产里的两万。
const TotalProducts = 20000

// 两条伪随机流使用不同种子：一条决定业务属性，一条决定删除标记，
// 互不串流，便于按比例精确控制删除行数并保持结果可复现。
const (
	attrSeed   uint64 = 6364136223846793005
	deleteSeed uint64 = 1442695040888963407
	// Knuth MMIX 常量，在 uint64 自然回绕下周期为 2^64，
	// 低位也均匀，取模小基数（%2、%6 等）不会退化成常数。
	lcgMul uint64 = 6364136223846793005
	lcgAdd uint64 = 1442695040888963407
)

var (
	categories = []string{CatElectronics, CatApparel, CatHome, CatBeauty, CatFood, CatBooks}
	brands     = []string{Brand1, Brand2, Brand3, Brand4, Brand5}
	channels   = []string{ChannelSelf, ChannelPlatform, ChannelThird}
	statuses   = []string{StatusOn, StatusOff}
)

// lcg 返回初始状态和下一阶段的线性同余生成器（uint64 自然回绕）。
func lcg(seed uint64) (uint64, func() uint64) {
	state := seed
	next := func() uint64 {
		state = lcgMul*state + lcgAdd
		return state
	}
	return state, next
}

// modN 取状态高 32 位再取模。2 的幂模 LCG 低位周期短（最低位固定奇偶交替），
// 直接对状态取模会让小基数分类退化成常数；高位通过了完整周期，分布均匀。
func modN(state uint64, n uint64) uint64 {
	return (state >> 32) % n
}

// BuildDataset 生成 TotalProducts 行商品，并把其中 deleteRatio 比例的行
// 精确标记为已删。deleteRatio 取值 [0,1]，删除行数为整数精确值。
func BuildDataset(deleteRatio float64) []Product {
	if deleteRatio < 0 || deleteRatio > 1 {
		panic("deleteRatio 必须落在 [0,1]")
	}
	deletedCount := int(deleteRatio * TotalProducts)

	rows := make([]Product, TotalProducts)
	_, randAttr := lcg(attrSeed)
	for i := range rows {
		p := Product{ID: int64(i + 1)}
		p.Category = categories[modN(randAttr(), uint64(len(categories)))]
		p.Brand = brands[modN(randAttr(), uint64(len(brands)))]
		p.Channel = channels[modN(randAttr(), uint64(len(channels)))]
		p.Status = statuses[modN(randAttr(), uint64(len(statuses)))]
		// 高、低两个价格档各约一半，价位在档内均匀。
		if n := randAttr(); modN(n, 2) == 0 {
			p.Price = int64(modN(n, HighValueFloor))
		} else {
			p.Price = HighValueFloor + int64(modN(n, HighValueFloor))
		}
		p.Listed = modN(randAttr(), 2) == 0
		rows[i] = p
	}

	// Fisher–Yates 洗牌后给前 deletedCount 行打删除标记，
	// 保证删除行数精确，且删除行在各维度上均匀散布。
	perm := make([]int, TotalProducts)
	for i := range perm {
		perm[i] = i
	}
	var state uint64 = deleteSeed
	for i := TotalProducts - 1; i > 0; i-- {
		state = lcgMul*state + lcgAdd
		j := int(modN(state, uint64(i+1)))
		perm[i], perm[j] = perm[j], perm[i]
	}
	for k := 0; k < deletedCount; k++ {
		rows[perm[k]].Deleted = true
	}
	return rows
}

// CountDeleted 数删除标记为真的行数。
func CountDeleted(rows []Product) int {
	n := 0
	for _, p := range rows {
		if p.Deleted {
			n++
		}
	}
	return n
}

// match 应用报表自带业务谓词；nil 谓词视为全表。
func match(q Query, p Product) bool {
	return q.Pred == nil || q.Pred(p)
}

// CountOld 是旧统计口径：只套业务谓词，不过滤删除标记，
// 对应运营报表“统计没过滤删除标记”的实现。
func CountOld(rows []Product, q Query) int {
	n := 0
	for _, p := range rows {
		if match(q, p) {
			n++
		}
	}
	return n
}

// CountUnified 是统一口径：业务谓词之外强制 deleted=false，
// 与前台列表“列表过滤了删除标记”的实现一致。
func CountUnified(rows []Product, q Query) int {
	n := 0
	for _, p := range rows {
		if !p.Deleted && match(q, p) {
			n++
		}
	}
	return n
}

// CountDeletedMatching 数满足业务谓词、且删除标记为真的行数。
// 它恒等于旧口径与统一口径之差。
func CountDeletedMatching(rows []Product, q Query) int {
	n := 0
	for _, p := range rows {
		if p.Deleted && match(q, p) {
			n++
		}
	}
	return n
}
