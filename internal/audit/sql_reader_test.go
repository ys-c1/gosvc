package audit

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// fakeAuditDriver 是仅支持 QueryContext 的最小驱动，用于验证 SQLReader
// 只发只读查询、正确下推条件并映射行。
type fakeAuditDriver struct {
	lastQuery string
	lastArgs  []driver.NamedValue
}

func (d *fakeAuditDriver) Open(_ string) (driver.Conn, error) { return &fakeAuditConn{d: d}, nil }

type fakeAuditConn struct{ d *fakeAuditDriver }

func (c *fakeAuditConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("只读查询路径不应 Prepare")
}
func (c *fakeAuditConn) Close() error { return nil }
func (c *fakeAuditConn) Begin() (driver.Tx, error) {
	return nil, errors.New("审计查询不得开启事务")
}
func (c *fakeAuditConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.d.lastQuery = query
	c.d.lastArgs = args
	ts := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	return &fakeAuditRows{rows: [][]driver.Value{
		{"aud-1", ts, KindSecurity, "alice", "login", "svc", `{"ip":"10.0.0.1"}`},
		{"aud-2", ts.Add(time.Hour), KindFinancial, "bob", "pay", "o-9", `{}`},
	}}, nil
}

type fakeAuditRows struct {
	rows [][]driver.Value
	i    int
}

func (r *fakeAuditRows) Columns() []string {
	return []string{"id", "ts", "kind", "actor", "action", "target", "extra_json"}
}
func (r *fakeAuditRows) Close() error { return nil }
func (r *fakeAuditRows) Next(dest []driver.Value) error {
	if r.i >= len(r.rows) {
		return io.EOF
	}
	row := r.rows[r.i]
	r.i++
	copy(dest, row)
	return nil
}

func TestSQLReaderUsesReadOnlyQuery(t *testing.T) {
	drv := &fakeAuditDriver{}
	sql.Register("audit-fake-readonly", drv)
	db, err := sql.Open("audit-fake-readonly", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	from := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 5, 2, 0, 0, 0, 0, time.UTC)
	r := NewSQLReader(db)
	rs, err := r.QueryAudit(context.Background(), Query{
		From: from, To: to, Kinds: []Kind{KindSecurity, KindFinancial}, Actor: "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 2 {
		t.Fatalf("应映射 2 行，got %d", len(rs))
	}
	if rs[0].ID != "aud-1" || rs[0].Kind != KindSecurity || rs[0].Extra["ip"] != "10.0.0.1" {
		t.Fatalf("首行映射错误: %+v", rs[0])
	}
	if !rs[0].Time.Equal(time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("时间映射错误: %v", rs[0].Time)
	}
	q := drv.lastQuery
	for _, want := range []string{"FROM audit_events", "ts >=", "ts <=", "kind IN", "actor =", "ORDER BY ts DESC"} {
		if !strings.Contains(q, want) {
			t.Fatalf("SQL 应包含 %q，实际: %s", want, q)
		}
	}
	// 参数顺序：from, to, kind1, kind2, actor。
	if len(drv.lastArgs) != 5 {
		t.Fatalf("应有 5 个绑定参数，got %d", len(drv.lastArgs))
	}
}
