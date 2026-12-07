// AuditRow 是一条事务审计行：结构化排查列 + 个人信息/凭据附属字段。
//
// 它既是分级脱敏的输入，也是实体序号回溯的载体：Seq 由 EntityLog 在
// 追加时按 (EntityType, OrderID) 单调发号，业务代码不要自行赋值。
package audit

import "strconv"

// AuditRow 一行审计/事务记录。
type AuditRow struct {
	EventID    string            // event_id 全局事件号
	EntityType string            // entity_type 序号单调域，如 "order"
	Seq        int64             // seq 实体内单调序号（1 起）
	OccurredAt string            // occurred_at 发生时刻（确定性文本，仿真用）
	Actor      string            // actor 操作人
	Action     string            // action 动作
	Status     string            // status 状态
	Amount     string            // amount 金额
	TicketID   string            // ticket_id 工单编号
	TraceID    string            // trace_id 链路号
	OrderID    string            // order_id 订单号（实体坐标，可逆标识）
	TxID       string            // tx_id 事务流水号（可逆标识）
	Extra      map[string]string // name/phone/email/id_card/bank_card/address/token...
}

// EntityKey 返回序号单调域键：同一 (EntityType, OrderID) 构成一个实体链。
func (r AuditRow) EntityKey() string { return r.EntityType + "\x00" + r.OrderID }

// CoreMap 返回结构化列的 字段名→原始值（seq 转十进制）。
func (r AuditRow) CoreMap() map[string]string {
	return map[string]string{
		"event_id":    r.EventID,
		"entity_type": r.EntityType,
		"seq":         strconv.FormatInt(r.Seq, 10),
		"occurred_at": r.OccurredAt,
		"actor":       r.Actor,
		"action":      r.Action,
		"status":      r.Status,
		"amount":      r.Amount,
		"ticket_id":   r.TicketID,
		"trace_id":    r.TraceID,
		"order_id":    r.OrderID,
		"tx_id":       r.TxID,
	}
}

// RawMap 返回整行（结构化列 + Extra）的原始字段表，供泄露核对做基线。
func (r AuditRow) RawMap() map[string]string {
	m := r.CoreMap()
	for k, v := range r.Extra {
		m[k] = v
	}
	return m
}

// RenderMap 返回某角色下的脱敏视图（字段名→展示值），不修改接收者。
func (r AuditRow) RenderMap(role Role) map[string]string {
	return RedactMap(r.RawMap(), role)
}

// UniformView 返回全量脱敏版视图：所有非空值一律 ***。
func (r AuditRow) UniformView() map[string]string {
	return UniformRedact(r.RawMap())
}
