// Package db provides the PostgreSQL pool, the transaction runner and error helpers.
// Rules: docs/framework/04-data-and-transactions.md.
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

// Connection-level safety nets (docs/framework/04 §7).
const (
	StatementTimeout         = 5 * time.Second
	IdleInTransactionTimeout = 10 * time.Second
)

// Querier is satisfied by both the pool and a transaction; sqlc-generated code accepts it.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Tx is a Querier that is guaranteed to be inside a transaction. Only TxRunner creates it,
// so a function that takes a Tx can rely on running in the caller's transaction.
type Tx interface {
	Querier
	inTransaction()
}

// Pool is the application connection pool.
type Pool = pgxpool.Pool

// Open creates and pings a pool. appName shows up in pg_stat_activity.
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
