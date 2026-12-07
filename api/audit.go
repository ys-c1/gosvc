package api

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gosvc/internal/audit"
	"gosvc/internal/model"
)

// RegisterAuditRoutes 挂载审计时间范围检索接口。
// 查询只依赖只读 QueryService（生产背后是只读副本连接），
// 与写入/主库事务完全分离。
//
//	GET /audit/events?from=2026-01-01&to=2026-03-01&kind=security,financial&actor=alice&limit=50&cursor=...
func (a *App) RegisterAuditRoutes(q *audit.QueryService) {
	a.Router.Add("GET", "/audit/events", auditEventsHandler(q))
}

func auditEventsHandler(q *audit.QueryService) model.Handler {
	return func(c *model.Ctx) {
		rawQuery := ""
		if i := strings.IndexByte(c.Req.Path, '?'); i >= 0 {
			rawQuery = c.Req.Path[i+1:]
		}
		vals, err := url.ParseQuery(rawQuery)
		if err != nil {
			writeAuditJSON(c, 400, map[string]string{"error": "query string 解析失败: " + err.Error()})
			return
		}

		qry := audit.Query{Limit: 50, Cursor: vals.Get("cursor")}
		if s := strings.TrimSpace(vals.Get("from")); s != "" {
			t, err := parseAuditTime(s, false)
			if err != nil {
				writeAuditJSON(c, 400, map[string]string{"error": "from 时间非法: " + err.Error()})
				return
			}
			qry.From = t
		}
		if s := strings.TrimSpace(vals.Get("to")); s != "" {
			t, err := parseAuditTime(s, true)
			if err != nil {
				writeAuditJSON(c, 400, map[string]string{"error": "to 时间非法: " + err.Error()})
				return
			}
			qry.To = t
		}
		if ks := strings.TrimSpace(vals.Get("kind")); ks != "" {
			for _, k := range strings.Split(ks, ",") {
				k = strings.TrimSpace(k)
				if k != "" {
					qry.Kinds = append(qry.Kinds, audit.Kind(k))
				}
			}
		}
		qry.Actor = strings.TrimSpace(vals.Get("actor"))
		qry.Action = strings.TrimSpace(vals.Get("action"))
		if s := vals.Get("limit"); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil || n <= 0 {
				writeAuditJSON(c, 400, map[string]string{"error": "limit 必须为正整数"})
				return
			}
			qry.Limit = n
		}

		page, err := q.Query(context.Background(), qry)
		if err != nil {
			writeAuditJSON(c, 500, map[string]string{"error": "审计查询失败: " + err.Error()})
			return
		}
		writeAuditJSON(c, 200, page)
	}
}

// parseAuditTime 支持 RFC3339、"2006-01-02T15:04:05" 与日期 "2006-01-02"。
// 日期粒度的 to 取当天 23:59:59，保证“查到当天结束”。
func parseAuditTime(s string, endOfDay bool) (time.Time, error) {
	layouts := []string{time.RFC3339, "2006-01-02T15:04:05Z07:00", "2006-01-02T15:04:05", "2006-01-02"}
	var lastErr error
	for _, layout := range layouts {
		t, err := time.Parse(layout, s)
		if err == nil {
			if layout == "2006-01-02" && endOfDay {
				return t.Add(24*time.Hour - time.Second), nil
			}
			return t, nil
		}
		lastErr = err
	}
	return time.Time{}, lastErr
}

func writeAuditJSON(c *model.Ctx, code int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		c.Resp.Code = 500
		c.Resp.Body = []byte(`{"error":"响应序列化失败"}`)
		return
	}
	c.Resp.Code = code
	c.Resp.Body = body
}
