package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// SQLReader 把审计时间范围检索接到数据库只读连接上。
//
// 接线要求（生产）：
//   - *sql.DB 的 DSN 指向只读副本 / 只读端点，账号只授 SELECT；
//   - 审计查询使用独立连接池，与主库写事务池隔离；
//   - 本类型只调用 QueryContext，不提供 Exec，结构上不可能经此路径写库，
//     也不会加入主库事务（没有 Begin/Tx）。
//
// 表结构参考：
//
//	CREATE TABLE audit_events (
//	  id          TEXT PRIMARY KEY,
//	  ts          TIMESTAMPTZ NOT NULL,
//	  kind        TEXT NOT NULL,
//	  actor       TEXT NOT NULL,
//	  action      TEXT NOT NULL,
//	  target      TEXT,
//	  extra_json  JSONB NOT NULL DEFAULT '{}',
//	  exported_bundle TEXT
//	);
//	CREATE INDEX idx_audit_ts_kind ON audit_events (ts DESC, kind);
//
// 占位符按 MySQL 风格书写；PostgreSQL 部署时把 ? 换成 $1..$n 即可
// （或引入 sqlx 风格的占位符转换）。
type SQLReader struct {
	db *sql.DB
}

// NewSQLReader 用只读 *sql.DB 建查询源。
func NewSQLReader(db *sql.DB) *SQLReader {
	return &SQLReader{db: db}
}

// QueryAudit 实现 Reader：下推时间范围/类型/操作人/动作过滤，按时间倒序返回。
func (r *SQLReader) QueryAudit(ctx context.Context, q Query) ([]Record, error) {
	var sb strings.Builder
	sb.WriteString(`SELECT id, ts, kind, actor, action, target, COALESCE(extra_json, '{}') ` +
		`FROM audit_events WHERE 1=1`)
	args := make([]any, 0, 8)

	if !q.From.IsZero() {
		sb.WriteString(` AND ts >= ?`)
		args = append(args, q.From)
	}
	if !q.To.IsZero() {
		sb.WriteString(` AND ts <= ?`)
		args = append(args, q.To)
	}
	if len(q.Kinds) > 0 {
		sb.WriteString(` AND kind IN (`)
		for i, k := range q.Kinds {
			if i > 0 {
				sb.WriteString(",")
			}
			sb.WriteString("?")
			args = append(args, string(k))
		}
		sb.WriteString(`)`)
	}
	if q.Actor != "" {
		sb.WriteString(` AND actor = ?`)
		args = append(args, q.Actor)
	}
	if q.Action != "" {
		sb.WriteString(` AND action = ?`)
		args = append(args, q.Action)
	}
	sb.WriteString(` ORDER BY ts DESC, id DESC`)

	rows, err := r.db.QueryContext(ctx, sb.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("audit: 只读查询失败: %w", err)
	}
	defer rows.Close()

	out := make([]Record, 0)
	for rows.Next() {
		var rec Record
		var extraJSON string
		if err := rows.Scan(&rec.ID, &rec.Time, &rec.Kind, &rec.Actor,
			&rec.Action, &rec.Target, &extraJSON); err != nil {
			return nil, fmt.Errorf("audit: 扫描审计行: %w", err)
		}
		if extraJSON != "" && extraJSON != "{}" {
			if err := json.Unmarshal([]byte(extraJSON), &rec.Extra); err != nil {
				return nil, fmt.Errorf("audit: 解析 extra_json: %w", err)
			}
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
