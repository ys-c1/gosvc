// Package keysrc 定义下单幂等键的“来源规则集合”，并提供时间戳键失效的
// 概率模型、四组点击间隔的确定性场景，以及用仓库真实 api.App + idem.Store
// 跑出来的重复单对账引擎。
//
// 事故背景：前端把请求里的时间戳拼进幂等键。用户连点两次时两个点击时刻
// 不同，毫秒级时间戳键必然不同；internal/idem.Store 只按精确键去重，于是
// 同一笔下单执行两次、生成两个订单，客服只能手动合并。
//
// 本包的规则集合与“下单场景中可用的业务唯一标识”一一对应：目录 Catalog
// 有 4 个标识，Rules() 就有 4 条规则（R1 业务单号 / R2 提交令牌 /
// R3 客户+内容指纹 / R4 购物车号）。时间戳键是被否定的旧基线，不在集合内。
package keysrc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
)

// IdentifierKind 标识的来源类别。
type IdentifierKind string

const (
	// KindServerIssued 服务端发号器分配（业务单号）。
	KindServerIssued IdentifierKind = "server_issued"
	// KindClientGenerated 客户端本地生成（提交令牌/UUID）。
	KindClientGenerated IdentifierKind = "client_generated"
	// KindDerivedNatural 由业务内容规范化后派生（内容指纹自然键）。
	KindDerivedNatural IdentifierKind = "derived_natural"
	// KindBusinessEntity 既有业务实体上的标识（购物车/结算草稿号）。
	KindBusinessEntity IdentifierKind = "business_entity"
)

// Identifier 是下单链路中一个可用的业务唯一标识。
type Identifier struct {
	ID              string         `json:"id"`
	Name            string         `json:"name"`
	Kind            IdentifierKind `json:"kind"`
	Source          string         `json:"source"`
	AvailableBefore string         `json:"available_before"`
	// ExtraRoundTrips 是首次提交前为拿到该标识、每个结算会话额外需要的往返数。
	ExtraRoundTrips int    `json:"extra_round_trips"`
	KeyPrefix       string `json:"key_prefix"`
	Risk            string `json:"risk"`
}

// 键前缀常量，集中管理避免散落字符串。
const (
	KeyPrefixOrderNo     = "biz:order_no"
	KeyPrefixSubmitToken = "biz:submit_token"
	KeyPrefixContentFP   = "biz:content_fp"
	KeyPrefixCart        = "biz:cart"
	KeyPrefixLegacyTS    = "legacy:ts"
)

// Catalog 是“可用的业务唯一标识”目录。规则集合与它一一对应：
// 规则数 == 标识数 == len(Catalog) == 4。
var Catalog = []Identifier{
	{
		ID:              "order_no",
		Name:            "业务订单号（order_no）",
		Kind:            KindServerIssued,
		Source:          "服务端发号器在取号接口分配，形如 NO-20261206-G1-0001，全局唯一、趋势递增",
		AvailableBefore: "第一次提交之前：前端先调 POST /orders/numbers 取号，同一结算会话内复用这一个号",
		ExtraRoundTrips: 1,
		KeyPrefix:       KeyPrefixOrderNo,
		Risk:            "若前端每次点击都重新取号、或不等取号返回就提交，两次点击仍会拿到不同单号；取号接口宜按结算会话/购物车幂等。",
	},
	{
		ID:              "submit_token",
		Name:            "客户端提交令牌（Idempotency-Key / UUID）",
		Kind:            KindClientGenerated,
		Source:          "前端进入结算页时用 UUIDv4 生成一次，随提交请求头 Idempotency-Key 或字段携带",
		AvailableBefore: "结算页渲染时即生成，早于任何一次点击",
		ExtraRoundTrips: 0,
		KeyPrefix:       KeyPrefixSubmitToken,
		Risk:            "刷新页面、新开标签页、换设备或代码重新生成令牌都会让两次提交的键不同；服务端须按 租户+客户+令牌 存 TTL。",
	},
	{
		ID:              "content_fingerprint",
		Name:            "客户+订单内容指纹（自然键）",
		Kind:            KindDerivedNatural,
		Source:          "服务端对规范化订单内容（商品行、数量、规格、地址、优惠）求 sha256，再以客户域限定",
		AvailableBefore: "服务端收到提交体即可派生，不依赖前端任何额外动作",
		ExtraRoundTrips: 0,
		KeyPrefix:       KeyPrefixContentFP,
		Risk:            "同一客户在去重窗口内合法下两笔内容完全相同的订单会被误并；必须配时间窗，指纹不得含时间戳/随机字段，必要时与提交令牌联用。",
	},
	{
		ID:              "cart_id",
		Name:            "购物车/结算草稿号（cart_id）",
		Kind:            KindBusinessEntity,
		Source:          "加购或创建结算草稿时由服务端分配的购物车/结算单 ID",
		AvailableBefore: "用户进入结算、点击提交之前购物车已经存在",
		ExtraRoundTrips: 0,
		KeyPrefix:       KeyPrefixCart,
		Risk:            "购物车合并、一车多单、提交成功后清车与超时重试的时序需要显式定义；最适合购物车结算主流程。",
	},
}

// Rule 是一条键来源规则：从一个业务唯一标识构造幂等键。
type Rule struct {
	Identifier
}

// Rules 返回键的来源规则集合，每条规则对应 Catalog 中的一个业务唯一标识。
func Rules() []Rule {
	rs := make([]Rule, len(Catalog))
	for i, id := range Catalog {
		rs[i] = Rule{Identifier: id}
	}
	return rs
}

// RuleByID 按标识 ID 取规则。
func RuleByID(id string) (Rule, bool) {
	for _, r := range Rules() {
		if r.ID == id {
			return r, true
		}
	}
	return Rule{}, false
}

// LegacyTimestampKey 构造事故中的旧键：键里直接含请求时间戳所在的量化桶。
// bucketMS 是时间戳量化粒度（毫秒）：传 1 表示毫秒级时间戳原样入键
// （题面“请求里的时间戳”的现状）；传 1000 表示按秒取整（常见粗粒度变体）。
func LegacyTimestampKey(tenant string, tMS, bucketMS int64) string {
	return fmt.Sprintf("%s:%s:%d", KeyPrefixLegacyTS, tenant, TimestampBucket(tMS, bucketMS))
}

// TimestampBucket 返回时间戳落入第几个粒度桶（ epoch 对齐的整除桶号）。
func TimestampBucket(tMS, bucketMS int64) int64 {
	if bucketMS <= 0 {
		return tMS
	}
	return tMS / bucketMS
}

// OrderNoKey 规则 R1：业务单号键。两次点击复用同一单号 ⇒ 同键。
func OrderNoKey(tenant, orderNo string) string {
	return fmt.Sprintf("%s:%s:%s", KeyPrefixOrderNo, tenant, orderNo)
}

// SubmitTokenKey 规则 R2：客户端提交令牌键（按租户+客户域隔离）。
func SubmitTokenKey(tenant, customerID, token string) string {
	return fmt.Sprintf("%s:%s:%s:%s", KeyPrefixSubmitToken, tenant, customerID, token)
}

// ContentKey 规则 R3：客户+内容指纹键。
func ContentKey(tenant, customerID, fingerprint string) string {
	return fmt.Sprintf("%s:%s:%s:%s", KeyPrefixContentFP, tenant, customerID, fingerprint)
}

// CartKey 规则 R4：购物车/结算草稿号键。
func CartKey(tenant, cartID string) string {
	return fmt.Sprintf("%s:%s:%s", KeyPrefixCart, tenant, cartID)
}

// OrderLine 是订单中的一行商品；这些是参与内容指纹的不可变业务字段。
type OrderLine struct {
	SKU      string `json:"sku"`
	Qty      int    `json:"qty"`
	PriceFen int64  `json:"price_fen"`
	Spec     string `json:"spec,omitempty"`
}

// OrderSubmission 是一次下单提交体。同一结算会话的两次点击提交体完全相同
// （同一张表单、同一份购物车），这是内容指纹规则成立的前提。
type OrderSubmission struct {
	CustomerID string      `json:"customer_id"`
	Lines      []OrderLine `json:"lines"`
	AddressID  string      `json:"address_id"`
	Coupon     string      `json:"coupon,omitempty"`
}

// CanonicalJSON 把订单内容规范化为稳定字节：商品行按 SKU+规格排序，
// 结构体字段顺序固定。这样同一业务内容即使行顺序不同也得到同一指纹。
func (o OrderSubmission) CanonicalJSON() ([]byte, error) {
	lines := append([]OrderLine(nil), o.Lines...)
	sort.Slice(lines, func(i, j int) bool {
		if lines[i].SKU != lines[j].SKU {
			return lines[i].SKU < lines[j].SKU
		}
		return lines[i].Spec < lines[j].Spec
	})
	canon := struct {
		CustomerID string      `json:"customer_id"`
		Lines      []OrderLine `json:"lines"`
		AddressID  string      `json:"address_id"`
		Coupon     string      `json:"coupon"`
	}{
		CustomerID: o.CustomerID,
		Lines:      lines,
		AddressID:  o.AddressID,
		Coupon:     o.Coupon,
	}
	return json.Marshal(canon)
}

// ContentFingerprint 返回规范化订单内容的 sha256 十六进制摘要。
func ContentFingerprint(o OrderSubmission) (string, error) {
	b, err := o.CanonicalJSON()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// MustContentFingerprint 是生成器/测试用的便捷版本。
func MustContentFingerprint(o OrderSubmission) string {
	fp, err := ContentFingerprint(o)
	if err != nil {
		panic(err)
	}
	return fp
}

// FormatOrderNo 生成确定性业务单号；取号接口与场景生成器共用此函数，
// 保证“先取号”拿到的号和场景里预分配的号逐字一致。
func FormatOrderNo(groupCode string, idx0 int) string {
	return fmt.Sprintf("NO-20261206-%s-%04d", groupCode, idx0+1)
}

// CustomerID 生成确定性客户号（每组 1000 个客户，客户号在组内唯一）。
func CustomerID(groupCode string, idx0 int) string {
	return fmt.Sprintf("C-%s-%04d", groupCode, idx0+1)
}
