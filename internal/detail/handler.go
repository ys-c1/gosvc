package detail

import (
	"encoding/json"
	"strconv"

	"gosvc/internal/model"
)

func errorBody(msg string) []byte {
	b, _ := json.Marshal(map[string]string{"error": msg})
	return b
}

// Handler 返回订单详情处理器：GET /orders/:id/detail[?fields=...|?view=...]。
//
// 不带裁剪参数时保持旧行为——全量 40 字段；带参数时按 SelectKeys 投影，
// 公共三字段强制保留。参数非法统一 400，由中间件链的 Recover 兜底其余 panic。
func Handler() model.Handler {
	return func(c *model.Ctx) {
		idStr := c.Req.Vars["id"]
		id, err := strconv.Atoi(idStr)
		if err != nil || id <= 0 {
			c.Abort(400)
			c.Resp.Body = errorBody("invalid order id")
			return
		}
		var fieldsParam, viewParam string
		if c.Req.Query != nil {
			fieldsParam = c.Req.Query.Get("fields")
			viewParam = c.Req.Query.Get("view")
		}
		keys, err := SelectKeys(fieldsParam, viewParam)
		if err != nil {
			c.Abort(400)
			c.Resp.Body = errorBody("bad field selection: " + err.Error())
			return
		}
		body, err := Render(id, keys)
		if err != nil {
			c.Abort(500)
			c.Resp.Body = errorBody("render failed")
			return
		}
		c.Resp.Code = 200
		c.Resp.Body = body
		c.Set("field_count", strconv.Itoa(len(keys)))
	}
}
