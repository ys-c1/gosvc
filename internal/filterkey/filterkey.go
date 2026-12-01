// Package filterkey 把商品筛选查询串规范化为稳定的缓存键。
//
// 筛选语义只取决于“字段 → 值”的映射，与字段在查询串中的先后无关：
// RFC 3986 定义的查询串只是键值对序列的一种线性编码，解析之后顺序
// 信息不参与过滤条件。因此缓存键不能直接取原始查询串，必须先解析、
// 按固定规则规范化，再序列化为规范形。
package filterkey

import (
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// Field 描述一个影响缓存键的参数字段及其规范化规则。
type Field struct {
	Name    string        // 字段名，同时决定其在规范键中的固定位次
	Default string        // 缺省（或值为空）时补齐的默认值
	Norm    func(string) string // 单值规范化；nil 表示仅做首尾去空白
}

// Fields 是商品筛选的全部键控字段，共 4 个。
// 规则条数等于键控字段数：每个字段一条规则，固定其默认值与值规范化
// 方式（R1..R4）；输出位次由通用机制统一按字段名字典序排列，
// 不额外占用规则条数。
var Fields = [4]Field{
	// R1 类目：缺省 all，值去首尾空白。
	{Name: "cat", Default: "all", Norm: Trim},
	// R2 品牌：缺省 all，值去首尾空白。
	{Name: "brand", Default: "all", Norm: Trim},
	// R3 排序：缺省 default，值去首尾空白。
	{Name: "sort", Default: "default", Norm: Trim},
	// R4 页码：缺省 1，整数规范形（去前导零/正号）。
	{Name: "page", Default: "1", Norm: Page},
}

// Trim 去首尾空白。
func Trim(v string) string { return strings.TrimSpace(v) }

// Page 把页码规范为十进制整数形；无法解析为整数时保留去空白后的原值，
// 不擅自改变语义（非法值交由处理器校验）。
func Page(v string) string {
	v = strings.TrimSpace(v)
	if n, err := strconv.Atoi(v); err == nil {
		return strconv.Itoa(n)
	}
	return v
}

// RawKey 复现修复前的做法：直接拿原始查询串当缓存键。
// 参数顺序一变键就变，仅用于对照实验，生产路径不应再使用。
func RawKey(query string) string { return query }

// Normalize 把查询串解析后按 R1..R4 规范化，再序列化为稳定缓存键。
//
// 与字段规则正交的通用机制（不计入规则条数）：
//   - 按 application/x-www-form-urlencoded 解析，自动完成百分号解码、'+' 转空格；
//   - 仅白名单内的 4 个键控字段影响键，其余参数（如 utm_source）丢弃；
//   - 输出按字段名字典序固定位次，从根上消除参数顺序；
//   - 同字段多值先各自规范化、再按字典序排序后以逗号连接，保证确定性；
//   - 输出统一经 url.QueryEscape 转义。
func Normalize(query string) (string, error) {
	vals, err := url.ParseQuery(query)
	if err != nil {
		return "", err
	}
	fields := make([]Field, len(Fields))
	copy(fields, Fields[:])
	sort.Slice(fields, func(i, j int) bool { return fields[i].Name < fields[j].Name })
	var b strings.Builder
	for i, f := range fields {
		if i > 0 {
			b.WriteByte('&')
		}
		v := f.Default
		if raw := vals[f.Name]; len(raw) > 0 {
			parts := make([]string, 0, len(raw))
			for _, r := range raw {
				n := strings.TrimSpace(r)
				if f.Norm != nil {
					n = f.Norm(r)
				}
				if n == "" {
					continue
				}
				parts = append(parts, n)
			}
			if len(parts) > 0 {
				sort.Strings(parts)
				v = strings.Join(parts, ",")
			}
		}
		b.WriteString(url.QueryEscape(f.Name))
		b.WriteByte('=')
		b.WriteString(url.QueryEscape(v))
	}
	return b.String(), nil
}
