// Package cachekey 构造带租户隔离维度的缓存键。
//
// 事故背景：订单缓存键只由业务主键 order_no 拼成（如 "order:ORD-000001"），
// 租户维度仅作为隐含上下文存在于请求上下文（mw.TenantAuth 已把 token 解析为
// c.Req.Tenant / ctx["tenant"]），没有进入键。两个租户各自的订单号都从 1
// 开始编号时必然出现同键，缓存槽只有一个属主，后读的租户拿到先写租户的数据。
//
// 设计原则：键必须包含的维度集合 == 该数据域的隔离维度集合。
// 本服务中订单是租户内资源，tenant_id 是唯一隔离边界（IsolationDimensions），
// 因此订单键必须显式包含 tenant_id，再拼接业务主键 order_no。
package cachekey

import (
	"errors"
	"fmt"
	"strings"
)

// IsolationDimensions 声明订单等租户内数据的缓存键必须包含的隔离维度，
// 按规范顺序序列化。集合基数等于隔离维度数：当前为 1（tenant_id）。
//
// 未来若出现新的隔离边界（如 environment、region、workspace），必须把对应
// 维度加入此切片，并同步所有键构造点与缓存值属主校验。
var IsolationDimensions = []string{"tenant_id"}

// 键分量非法原因。
var (
	ErrEmptyTenantID = errors.New("cachekey: tenant_id 不能为空")
	ErrEmptyOrderNo  = errors.New("cachekey: order_no 不能为空")
	ErrBadComponent  = errors.New("cachekey: 键分量含非法分隔符或控制字符")
)

// OrderKey 构造订单详情缓存键，形式为：
//
//	order|tenant_id=<tenantID>|order_no=<orderNo>
//
// 维度按 IsolationDimensions 的规范顺序输出；分量禁止包含字段分隔符
// '|'、'=' 与任何控制字符，避免跨字段拼接歧义（例如
// tenant="a|order_no=X" 之类的注入/碰撞）。
//
// tenantID 必须取自认证后的请求上下文（c.Req.Tenant），
// 绝不允许取自请求体或查询参数。
func OrderKey(tenantID, orderNo string) (string, error) {
	if strings.TrimSpace(tenantID) == "" {
		return "", ErrEmptyTenantID
	}
	if strings.TrimSpace(orderNo) == "" {
		return "", ErrEmptyOrderNo
	}
	if !safeComponent(tenantID) || !safeComponent(orderNo) {
		return "", fmt.Errorf("%w: tenant_id=%q order_no=%q", ErrBadComponent, tenantID, orderNo)
	}
	return "order|tenant_id=" + tenantID + "|order_no=" + orderNo, nil
}

// MustOrderKey 同 OrderKey，非法输入时 panic；仅用于已知合法的常量与启动期装配。
func MustOrderKey(tenantID, orderNo string) string {
	key, err := OrderKey(tenantID, orderNo)
	if err != nil {
		panic(err)
	}
	return key
}

// BrokenOrderKey 复现事故中的故障键：只含业务主键，不含租户维度。
// 仅用于回归测试与事故对照，生产代码禁止调用。
func BrokenOrderKey(orderNo string) string {
	return "order:" + orderNo
}

// safeComponent 报告分量是否可安全进入规范化键：
// 禁止字段分隔符与所有控制字符，保证编码无歧义。
func safeComponent(s string) bool {
	if strings.ContainsAny(s, "|=\x00\n\r\t") {
		return false
	}
	for _, r := range s {
		if r < 0x20 {
			return false
		}
	}
	return true
}
