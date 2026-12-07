package audit

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

// Query 是审计检索条件，全部可选；时间范围为闭区间 [From, To]。
// 该结构只描述读请求，查询路径不持有任何写方法。
type Query struct {
	From   time.Time
	To     time.Time
	Kinds  []Kind
	Actor  string
	Action string
	Limit  int
	Cursor string
}

// Page 是分页结果；NextCursor 为空表示没有下一页。
type Page struct {
	Items      []Record `json:"items"`
	NextCursor string   `json:"next_cursor,omitempty"`
}

const (
	defaultQueryLimit = 50
	maxQueryLimit     = 500
)

// Reader 是审计查询侧的最小只读能力。
// 生产环境由只读副本连接（只读账号 + replica DSN）实现，
// 查询服务只依赖该接口，编译期就拿不到 Append/Delete 等写能力，
// 从而保证审计检索不压到主库事务上。
type Reader interface {
	QueryAudit(ctx context.Context, q Query) ([]Record, error)
}

// QueryService 聚合一个或多个只读源（热存索引 + 冷段存储等），
// 负责过滤后的归并、稳定排序与游标分页。
type QueryService struct {
	readers []Reader
}

// NewQueryService 建查询服务；reader 通常传热存 *Store 与冷存 *ColdStore。
func NewQueryService(readers ...Reader) *QueryService {
	return &QueryService{readers: readers}
}

// Query 执行跨层时间范围检索。
func (s *QueryService) Query(ctx context.Context, q Query) (Page, error) {
	q.Limit = normalizeLimit(q.Limit)

	var merged []Record
	seen := make(map[string]struct{})
	for _, r := range s.readers {
		rs, err := r.QueryAudit(ctx, q)
		if err != nil {
			return Page{}, fmt.Errorf("audit 查询源失败: %w", err)
		}
		for _, rec := range rs {
			if _, dup := seen[rec.ID]; dup {
				continue
			}
			seen[rec.ID] = struct{}{}
			merged = append(merged, rec)
		}
	}

	// 统一按事件时间倒序、ID 倒序，保证分页稳定。
	sort.SliceStable(merged, func(i, j int) bool {
		if !merged[i].Time.Equal(merged[j].Time) {
			return merged[i].Time.After(merged[j].Time)
		}
		return merged[i].ID > merged[j].ID
	})

	if q.Cursor != "" {
		cur, err := decodeCursor(q.Cursor)
		if err != nil {
			return Page{}, err
		}
		filtered := merged[:0]
		curTime := time.Unix(0, cur.T).UTC()
		for _, r := range merged {
			if r.Time.Before(curTime) || (r.Time.Equal(curTime) && r.ID < cur.ID) {
				filtered = append(filtered, r)
			}
		}
		merged = filtered
	}

	page := Page{Items: merged}
	if len(merged) > q.Limit {
		page.Items = merged[:q.Limit]
		last := page.Items[len(page.Items)-1]
		page.NextCursor = encodeCursor(last.Time, last.ID)
	}
	return page, nil
}

func normalizeLimit(n int) int {
	if n <= 0 {
		return defaultQueryLimit
	}
	if n > maxQueryLimit {
		return maxQueryLimit
	}
	return n
}

// matchRecord 是各只读源共用的过滤规则。
func matchRecord(r Record, q Query) bool {
	if !q.From.IsZero() && r.Time.Before(q.From) {
		return false
	}
	if !q.To.IsZero() && r.Time.After(q.To) {
		return false
	}
	if len(q.Kinds) > 0 {
		ok := false
		for _, k := range q.Kinds {
			if r.Kind == k {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	if q.Actor != "" && r.Actor != q.Actor {
		return false
	}
	if q.Action != "" && r.Action != q.Action {
		return false
	}
	return true
}

type cursor struct {
	T  int64  `json:"t"` // UnixNano
	ID string `json:"id"`
}

func encodeCursor(t time.Time, id string) string {
	b, _ := json.Marshal(cursor{T: t.UnixNano(), ID: id})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(s string) (cursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return cursor{}, fmt.Errorf("audit: cursor 非法: %w", err)
	}
	var c cursor
	if err := json.Unmarshal(b, &c); err != nil {
		return cursor{}, fmt.Errorf("audit: cursor 内容非法: %w", err)
	}
	return c, nil
}
