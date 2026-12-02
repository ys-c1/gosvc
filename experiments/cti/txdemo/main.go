// Command txdemo 说明“业务处理冲突异常”在事务边界上的两种正确做法与一种错误做法。
//
// 场景：同一事务里先写订单再写业务键记录。业务键记录需要唯一。
//
//	A 裸 INSERT + 捕获 error：23505 会把事务标记为 aborted，
//	  之后任何语句（包括读回已存在行）都返回 25P02，业务无法继续。
//	B INSERT ... ON CONFLICT DO NOTHING + SELECT：冲突不中断事务，读回胜者。
//	C 裸 INSERT + SAVEPOINT：回滚到保存点后事务仍可用。
//
// 结论：唯一索引兜底要求业务在事务内做冲突处理，而不是只把 INSERT 包在 tx 里。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const dsnDefault = "host=127.0.0.1 port=54398 user=ys dbname=cti"

const setupSQL = `
DROP TABLE IF EXISTS txdemo;
CREATE TABLE txdemo (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    biz_key text NOT NULL,
    CONSTRAINT uq_txdemo_key UNIQUE (biz_key)
);
`

func main() {
	dsn := flag.String("dsn", dsnDefault, "PostgreSQL DSN")
	flag.Parse()
	ctx := context.Background()

	conn, err := pgx.Connect(ctx, *dsn)
	if err != nil {
		fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, setupSQL); err != nil {
		fatal(err)
	}
	if _, err := conn.Exec(ctx, "INSERT INTO txdemo(biz_key) VALUES('K1')"); err != nil {
		fatal(err)
	}

	fmt.Println("A 裸 INSERT 捕获 23505：")
	report(runPlain(ctx, conn))

	fmt.Println("\nB INSERT ... ON CONFLICT DO NOTHING + SELECT：")
	report(runOnConflict(ctx, conn))

	fmt.Println("\nC 裸 INSERT + SAVEPOINT：")
	report(runSavepoint(ctx, conn))
}

type result struct {
	insertErr error
	postErr   error
	postNote  string
	bizOK     bool
}

func report(r result) {
	fmt.Printf("  INSERT 错误: %v\n", r.insertErr)
	fmt.Printf("  INSERT 之后的语句: %v\n", r.postErr)
	fmt.Printf("  业务是否拿到已存在记录: %v (%s)\n", r.bizOK, r.postNote)
}

// A：不加保存点，冲突后事务不可用。
func runPlain(ctx context.Context, conn *pgx.Conn) result {
	var res result
	tx, err := conn.Begin(ctx)
	if err != nil {
		res.insertErr = err
		return res
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, "INSERT INTO txdemo(biz_key) VALUES('K1')")
	if err == nil {
		res.postNote = "意外成功"
		return res
	}
	var pgErr *pgconn.PgError
	errors.As(err, &pgErr)
	if pgErr != nil && pgErr.Code != "23505" {
		res.insertErr = err
		return res
	}
	res.insertErr = fmt.Errorf("%s %s", pgErr.Code, pgErr.Message)

	var id int64
	err = tx.QueryRow(ctx, "SELECT id FROM txdemo WHERE biz_key='K1'").Scan(&id)
	res.postErr = err
	if err == nil {
		res.bizOK = id > 0
		res.postNote = fmt.Sprintf("id=%d", id)
	}
	_ = tx.Commit(ctx)
	return res
}

// B：ON CONFLICT DO NOTHING，冲突不中断事务。
func runOnConflict(ctx context.Context, conn *pgx.Conn) result {
	var res result
	tx, err := conn.Begin(ctx)
	if err != nil {
		res.insertErr = err
		return res
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, "INSERT INTO txdemo(biz_key) VALUES('K1') ON CONFLICT (biz_key) DO NOTHING")
	res.insertErr = err
	if err != nil {
		return res
	}
	res.postNote = fmt.Sprintf("rows_affected=%d", tag.RowsAffected())

	var id int64
	res.postErr = tx.QueryRow(ctx, "SELECT id FROM txdemo WHERE biz_key='K1'").Scan(&id)
	res.bizOK = res.postErr == nil && id > 0
	if !res.bizOK {
		return res
	}
	res.postNote += fmt.Sprintf(" 读回 id=%d", id)
	// 事务内继续写后续步骤，验证没有被标记 aborted。
	_, err = tx.Exec(ctx, "INSERT INTO txdemo(biz_key) VALUES('K2')")
	res.postErr = err
	return res
}

// C：SAVEPOINT 包住 INSERT，冲突后回滚到保存点。
func runSavepoint(ctx context.Context, conn *pgx.Conn) result {
	var res result
	tx, err := conn.Begin(ctx)
	if err != nil {
		res.insertErr = err
		return res
	}
	defer tx.Rollback(ctx)

	if _, err = tx.Exec(ctx, "SAVEPOINT sp_insert"); err != nil {
		res.insertErr = err
		return res
	}
	_, err = tx.Exec(ctx, "INSERT INTO txdemo(biz_key) VALUES('K1')")
	var pgErr *pgconn.PgError
	if err != nil && errors.As(err, &pgErr) && pgErr.Code == "23505" {
		res.insertErr = fmt.Errorf("%s %s", pgErr.Code, pgErr.Message)
		if _, rbErr := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT sp_insert"); rbErr != nil {
			res.postErr = rbErr
			return res
		}
	} else {
		res.insertErr = err
	}

	var id int64
	res.postErr = tx.QueryRow(ctx, "SELECT id FROM txdemo WHERE biz_key='K1'").Scan(&id)
	res.bizOK = res.postErr == nil && id > 0
	if res.bizOK {
		res.postNote = fmt.Sprintf("读回 id=%d", id)
	}
	return res
}

var _ = time.Second

func fatal(err error) { fmt.Fprintln(os.Stderr, "error:", err); os.Exit(1) }
