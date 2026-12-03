// Package db 提供 PostgreSQL 連線池、交易執行器（TxRunner）、migration 與錯誤判斷工具。
// 規則見 docs/framework/04-data-and-transactions.md。
//
// 用途：本檔案負責建立資料庫連線池（Open），並定義查詢用的共用介面。
package db

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// 每條連線的安全上限，避免慢查詢或卡住的交易拖垮資料庫（docs/framework/04 §7）。
const (
	StatementTimeout         = 5 * time.Second
	IdleInTransactionTimeout = 10 * time.Second
)

// Querier 是連線池與交易都符合的查詢介面；sqlc 產生的程式碼接受它。
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Tx 是保證在交易中的 Querier。只有 TxRunner 能建立它，
// 所以參數是 Tx 的函式可以確定自己在呼叫端的交易裡執行。
type Tx interface {
	Querier
	inTransaction()
}

// Pool 是應用程式的資料庫連線池。
type Pool = pgxpool.Pool

// Open 建立連線池並測試連線。appName 會顯示在 pg_stat_activity，方便查是誰在連資料庫。
func Open(ctx context.Context, url string, maxConns int32, appName string) (*Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("db: parse url: %w", err)
	}
	cfg.MaxConns = maxConns
	rp := cfg.ConnConfig.RuntimeParams
	rp["application_name"] = appName
	rp["TimeZone"] = "UTC"
	rp["statement_timeout"] = strconv.FormatInt(StatementTimeout.Milliseconds(), 10)
	rp["idle_in_transaction_session_timeout"] = strconv.FormatInt(IdleInTransactionTimeout.Milliseconds(), 10)

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("db: open pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("db: ping: %w", err)
	}
	return pool, nil
}
