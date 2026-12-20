// Package db 提供 PostgreSQL 連線池、交易執行器（TxRunner）、migration 與錯誤判斷工具。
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
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// 每條連線的安全上限，避免慢查詢或卡住的交易拖垮資料庫。
const (
	StatementTimeout         = 5 * time.Second
	IdleInTransactionTimeout = 10 * time.Second
	// MigrationLockTimeout 是 migration 等鎖的上限：DDL 排在長交易之後時會失敗並可重跑，
	// 不會無限期卡住、連帶讓同一張表後面的線上查詢一起排隊。
	MigrationLockTimeout = time.Minute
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
	return open(ctx, url, maxConns, appName, StatementTimeout, 0)
}

// OpenMigration 建立只給 migrate 子指令使用的連線池，不設 statement_timeout：
// CREATE INDEX CONCURRENTLY 等 migration 在大表上會超過一般請求的語句上限。等鎖則以 MigrationLockTimeout 為上限。
func OpenMigration(ctx context.Context, url string, maxConns int32, appName string) (*Pool, error) {
	return open(ctx, url, maxConns, appName, 0, MigrationLockTimeout)
}

func open(ctx context.Context, url string, maxConns int32, appName string, statementTimeout, lockTimeout time.Duration) (*Pool, error) {
	cfg, err := poolConfig(url, maxConns, appName, statementTimeout, lockTimeout)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("db: 建立連線池失敗: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("db: 測試資料庫連線失敗: %w", err)
	}
	return pool, nil
}

// poolConfig 組出連線池設定；statementTimeout 為 0 代表不限制語句時間，lockTimeout 為 0 代表沿用資料庫預設的等鎖設定。
func poolConfig(url string, maxConns int32, appName string, statementTimeout, lockTimeout time.Duration) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("db: 解析連線網址失敗: %w", err)
	}
	cfg.MaxConns = maxConns
	cfg.ConnConfig.Tracer = queryTracer{}
	rp := cfg.ConnConfig.RuntimeParams
	rp["application_name"] = appName
	rp["TimeZone"] = "UTC"
	rp["statement_timeout"] = strconv.FormatInt(statementTimeout.Milliseconds(), 10)
	if lockTimeout > 0 {
		rp["lock_timeout"] = strconv.FormatInt(lockTimeout.Milliseconds(), 10)
	}
	rp["idle_in_transaction_session_timeout"] = strconv.FormatInt(IdleInTransactionTimeout.Milliseconds(), 10)
	return cfg, nil
}

// queryTracer 只量測正在追蹤的請求。SQL、參數與資料庫錯誤都可能含有個資。
type queryTracer struct{}

func (queryTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	parent := trace.SpanFromContext(ctx)
	if !parent.IsRecording() {
		return ctx
	}
	tracer := parent.TracerProvider().Tracer("oneshort/postgres")
	ctx, _ = tracer.Start(ctx, "PostgreSQL", trace.WithSpanKind(trace.SpanKindClient))
	return ctx
}

func (queryTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	span := trace.SpanFromContext(ctx)
	if !span.IsRecording() {
		return
	}
	if data.Err != nil {
		span.SetStatus(codes.Error, "")
	}
	span.End()
}
