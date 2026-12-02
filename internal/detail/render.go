package detail

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"time"
)

// 确定性语料池：所有值由 (字段, 订单 id) 派生，固定种子，跨运行可复现。
var (
	cnNames = []string{
		"张伟", "王芳", "李娜", "刘洋", "陈静", "杨磊", "赵敏", "黄强",
		"周杰", "吴秀英", "徐浩然", "孙晓梅", "马丽", "朱军", "胡婷婷", "郭建军",
		"何雪", "高翔", "林小雨", "罗成",
	}
	cnCompanies = []string{
		"杭州云栖科技有限公司", "上海明远贸易有限公司", "北京中科恒信技术有限公司",
		"深圳市南山区优品商行", "广州穗丰供应链有限公司", "成都天府软件工作室",
		"南京金陵电子商务有限公司", "武汉光谷智造股份有限公司",
	}
	remarks = []string{
		"请尽快发货，谢谢", "工作日白天有人收件", "放驿站即可", "发票抬头需要核对",
		"", "", "请电话联系再派送", "易碎品请轻放", "", "老客户，麻烦多放赠品",
	}
	provinces = []string{"浙江省", "江苏省", "广东省", "四川省", "湖北省", "北京市", "上海市"}
	cities    = []string{"杭州市", "南京市", "深圳市", "成都市", "武汉市", "北京市", "上海市"}
	districts = []string{"西湖区", "滨江区", "南山区", "武侯区", "洪山区", "浦东新区", "天河区"}
	roads     = []string{"文三路", "科技园路", "中山路", "人民南路", "光谷大道", "张江路", "珠江路"}
	products  = []string{
		"无线蓝牙耳机", "机械键盘", "纯棉四件套", "智能手表", "便携保温杯",
		"保湿护肤品套装", "儿童积木玩具", "人体工学椅", "精品咖啡豆500g", "声波电动牙刷",
	}
	specs = []string{"黑色/标准版", "白色/Pro", "M码", "L码", "128G", "256G", "礼盒装", "常规款"}
	tagPool = []string{"新品", "包邮", "秒杀", "会员价", "优惠券", "预售", "顺丰"}
	statuses = []string{"PAID", "SHIPPED", "COMPLETED", "PENDING", "CANCELLED"}
	orderTypes = []string{"NORMAL", "PRESALE", "GROUPON", "REPLENISH"}
	channels   = []string{"APP", "MINI", "PC", "OPENAPI"}
	sources    = []string{"home_banner", "search", "share_link", "push", "offline_qr", "live_room"}
	shipTypes  = []string{"EXPRESS", "SELF_PICKUP", "CITY_DELIVERY"}
	carriers   = []string{"SF", "YT", "ZT", "JD", "EMS"}
	cancelReasons = []string{
		"", "", "", "买家主动取消", "超时未支付自动取消", "库存不足取消", "", "", "协商一致取消", "",
	}
)

// BaseTime 是时间类字段的固定基准（UTC），保证 RFC3339 长度恒定、结果可复现。
var BaseTime = time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)

// xrng 是极小的确定性 xorshift64，避免每字段构造 math/rand 源（其 rngSource
// 内含 607 个 int64，会让基准的分配/耗时混入与字段裁剪无关的夹具成本）。
type xrng struct{ s uint64 }

func newXR(seed int64) *xrng {
	s := uint64(seed)
	if s == 0 {
		s = 1
	}
	return &xrng{s: s}
}

func (x *xrng) next() uint64 {
	s := x.s
	s ^= s << 13
	s ^= s >> 7
	s ^= s << 17
	x.s = s
	return s
}

func (x *xrng) Intn(n int) int { return int(x.next() % uint64(n)) }

func rngFor(key string, id int) *xrng {
	var h uint64
	for _, r := range key {
		h = h*1000003 + uint64(r)
	}
	return newXR(int64(h ^ uint64(id)*0x9e3779b97f4a7c15))
}

// yuan 把分转成元（float64；encoding/json 用最短表示，长度随值变化，符合真实金额）。
func yuan(cents int64) float64 { return float64(cents) / 100.0 }

func ts(offsetMin int64) string {
	return BaseTime.Add(time.Duration(offsetMin) * time.Minute).Format("2006-01-02T15:04:05Z")
}

// itemLine 是 items 数组里的一行明细。
type itemLine struct {
	SKUID   string  `json:"sku_id"`
	Name    string  `json:"name"`
	Spec    string  `json:"spec"`
	Qty     int     `json:"qty"`
	Price   float64 `json:"price"`
	Image   string  `json:"image"`
}

// valueFor 按字段 kind 生成确定性值。
func valueFor(f Field, id int) any {
	r := rngFor(f.Key, id)
	pick := func(n int) int { return r.Intn(n) }
	switch f.Kind {
	case "order_no":
		return fmt.Sprintf("SO20261203%06d", id)
	case "status":
		return statuses[id%len(statuses)]
	case "amount_total":
		return yuan(12000 + int64(id*2654435761%2000000))
	case "user_id":
		return int64(10000000 + id*137 + pick(900000))
	case "cn_name":
		return cnNames[(id+pick(len(cnNames)))%len(cnNames)]
	case "phone_masked":
		return fmt.Sprintf("138****%04d", 1000+(id*37)%9000)
	case "avatar_url":
		return fmt.Sprintf("https://img.example.com/avatar/u%d-%d.jpg", id, pick(1000))
	case "remark":
		return remarks[id%len(remarks)]
	case "phone":
		return fmt.Sprintf("1%02d%08d", 30+pick(9), (id*7919+pick(10000000))%100000000)
	case "invoice":
		return cnCompanies[id%len(cnCompanies)]
	case "order_type":
		return orderTypes[id%len(orderTypes)]
	case "channel":
		return channels[id%len(channels)]
	case "source":
		return sources[id%len(sources)]
	case "currency":
		return "CNY"
	case "ts_created":
		return ts(int64(id*137 % 60000))
	case "ts_paid":
		if statuses[id%len(statuses)] == "PENDING" {
			return ""
		}
		return ts(int64(id*137%60000) + 12 + int64(pick(180)))
	case "ts_updated":
		return ts(int64(id*137%60000) + 30 + int64(pick(300)))
	case "ts_expire":
		return ts(int64(id*137%60000) + 30)
	case "cancel_reason":
		if statuses[id%len(statuses)] == "CANCELLED" {
			return cancelReasons[3+id%6]
		}
		return cancelReasons[id%len(cancelReasons)]
	case "tags":
		n := 2 + pick(3)
		out := make([]string, 0, n)
		seen := map[string]bool{}
		for len(out) < n {
			t := tagPool[pick(len(tagPool))]
			if !seen[t] {
				seen[t] = true
				out = append(out, t)
			}
		}
		return out
	case "amount_goods":
		return yuan(9900 + int64(id*2654435761%800000))
	case "amount_discount":
		return yuan(int64((id*97)%40000))
	case "coupon_id":
		if id%3 == 0 {
			return ""
		}
		return fmt.Sprintf("CPN2026%04d", id)
	case "amount_coupon":
		return yuan(int64((id*53)%30000))
	case "amount_freight":
		if id%4 == 0 {
			return yuan(0)
		}
		return yuan(800 + int64((id*17)%2400))
	case "amount_tax":
		return yuan(int64((id*31)%12000))
	case "amount_pay":
		return yuan(5000 + int64(id*2654435761%700000))
	case "amount_refund":
		if id%7 == 0 {
			return yuan(int64((id*61)%20000))
		}
		return yuan(0)
	case "points_used":
		return (id * 13) % 500
	case "points_earned":
		return (id * 97) % 2000
	case "ship_type":
		return shipTypes[id%len(shipTypes)]
	case "carrier":
		return carriers[id%len(carriers)]
	case "tracking":
		return fmt.Sprintf("%s%012d", carriers[id%len(carriers)], (id*1234567+pick(100000))%1000000000000)
	case "address":
		return fmt.Sprintf("%s%s%s%s%d号%d栋%d室",
			provinces[id%len(provinces)], cities[id%len(cities)],
			districts[id%len(districts)], roads[id%len(roads)],
			10+id%200, 1+id%20, 101+id%900)
	case "warehouse":
		return fmt.Sprintf("WH-%03d", 1+id%12)
	case "ts_eta":
		return ts(int64(id*137%60000) + 60*24 + int64(pick(72)))
	case "items":
		n := 2 + id%2
		lines := make([]itemLine, 0, n)
		for j := 0; j < n; j++ {
			sku := 100000 + (id*31+j*7919)%900000
			lines = append(lines, itemLine{
				SKUID: fmt.Sprintf("SKU%06d", sku),
				Name:  products[(id+j)%len(products)],
				Spec:  specs[(id*2+j)%len(specs)],
				Qty:   1 + (id+j)%3,
				Price: yuan(9900 + int64((id*131+j*977)%400000)),
				Image: fmt.Sprintf("https://img.example.com/sku/%d.jpg", sku),
			})
		}
		return lines
	default:
		return nil
	}
}

// BuildSelected 只为选中的键构造值 map（未选字段不构造、不序列化）。
func BuildSelected(id int, keys []string) map[string]any {
	idx := Cat.FieldIndex()
	m := make(map[string]any, len(keys))
	for _, k := range keys {
		f, ok := idx[k]
		if !ok {
			continue
		}
		m[k] = valueFor(f, id)
	}
	return m
}

// Render 渲染指定字段集为 JSON 字节（map 键由 encoding/json 按字典序输出，
// 与字段选择顺序无关；字节数只取决于字段集合与值）。
func Render(id int, keys []string) ([]byte, error) {
	return json.Marshal(BuildSelected(id, keys))
}

// RenderFull 是写死全量返回的旧行为：40 个字段全部渲染。
func RenderFull(id int) ([]byte, error) {
	return Render(id, Cat.AllKeys())
}

// GzipBytes 返回 gzip 默认压缩后的字节（网关开启压缩时的传输口径参考）。
func GzipBytes(b []byte) ([]byte, error) {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(b); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
