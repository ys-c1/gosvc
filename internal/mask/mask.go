// Package mask 定义必须脱敏的字段集合，以及落盘前的脱敏策略。
//
// 集合的定法：字段按「是否带个人属性」×「是否有排查价值」分四组。
// 必须脱敏的集合 = 带个人属性且无排查价值的字段（A 组）；
// 带个人属性但有排查价值的（B 组）不留明文，哈希后落盘仍可检索。
package mask

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// 四组示例字段，共十二个，其中敏感（带个人属性）六个。
var (
	// GroupA 带个人属性、无排查价值：必须脱敏的集合。
	GroupA = []string{"name", "bank_card", "email", "address"}
	// GroupB 带个人属性、有排查价值（排查常按它查单）：哈希落盘，可检索、不留明文。
	GroupB = []string{"id_card", "phone"}
	// GroupC 无个人属性、有排查价值：保留明文，排查全靠它。
	GroupC = []string{"order_id", "trace_id", "idem_key", "tenant"}
	// GroupD 无个人属性、无排查价值：保留明文（也可直接不采集）。
	GroupD = []string{"client_ver", "referer"}
)

const (
	actMask = "mask"
	actHash = "hash"
)

// policy 是字段 → 动作表，只列需要处理的字段；未列出的原样保留。
var policy = func() map[string]string {
	m := make(map[string]string, len(GroupA)+len(GroupB))
	for _, f := range GroupA {
		m[f] = actMask
	}
	for _, f := range GroupB {
		m[f] = actHash
	}
	return m
}()

// Hash 把值换成可检索的摘要：同值同摘要，排查时可按摘要等值查询。
// 生产环境应改用 HMAC 并加盐，防止彩虹表反推。
func Hash(v string) string {
	sum := sha256.Sum256([]byte(v))
	return "h:" + hex.EncodeToString(sum[:])[:12]
}

// Apply 是落盘前用的脱敏：A 组打星，B 组哈希，C、D 两组不动。
// 输入不是 JSON 对象时原样返回。
func Apply(body []byte) []byte {
	return apply(body, func(field, val string) string {
		switch policy[field] {
		case actMask:
			return "***"
		case actHash:
			return Hash(val)
		}
		return val
	})
}

// ApplyDisplay 是展示层用的脱敏：A、B 两组一律打星。
// 注意它只作用于渲染输出，管不到 logx 的落盘路径。
func ApplyDisplay(body []byte) []byte {
	return apply(body, func(field, val string) string {
		if _, ok := policy[field]; ok {
			return "***"
		}
		return val
	})
}

// ApplyUniform 是入口统一脱敏（对照实验用）：十二个示例字段一律打星。
// 一个点全盖住，最省事，但 C 组排查字段也被误伤。
func ApplyUniform(body []byte) []byte {
	all := make(map[string]bool, 12)
	for _, g := range [][]string{GroupA, GroupB, GroupC, GroupD} {
		for _, f := range g {
			all[f] = true
		}
	}
	return apply(body, func(field, val string) string {
		if all[field] {
			return "***"
		}
		return val
	})
}

func apply(body []byte, f func(field, val string) string) []byte {
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return body
	}
	for k, v := range obj {
		if s, ok := v.(string); ok {
			obj[k] = f(k, s)
		}
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	return out
}
