// 用途：資料庫交易執行器。業務用例要寫資料時用 TxRunner.Run 包起來，
// 它負責開交易、逾時、遇到衝突自動重試、出錯時回滾，以及執行共用的交易掛鉤（hook）。

package db

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// 交易的上限：每次最多 5 秒、最多嘗試 3 次；回滾收尾最長等 5 秒。
const (
	TxTimeout         = 5 * time.Second
	TxMaxAttempts     = 3
	txRollbackTimeout = 5 * time.Second
)

// ErrNestedTx 表示在已經是交易中的 context 又呼叫 Run／RunReadOnly。
// 一個寫入用例只能用一個交易。
var ErrNestedTx = errors.New("db: 不允許巢狀交易")

// ErrNotInTx 表示在讀寫交易之外呼叫了只能在交易內註冊的操作（例如 AfterCommit）。
var ErrNotInTx = errors.New("db: 此操作只能在讀寫交易內呼叫")

// TxFunc 是交易裡要做的事。它可能被執行不只一次（遇到序列化衝突或死結會重試），
// 所以只能操作資料庫與純計算：不能呼叫 Redis、HTTP 或其他外部服務，
// 也不能改寫 callback 外面的變數（最後一步把結果指定出去除外）。
type TxFunc func(ctx context.Context, tx Tx) error

// TxRunner 負責執行交易。
type TxRunner interface {
	// Run 在 READ COMMITTED 讀寫交易中執行 fn，逾時 5 秒；
	// 遇到 SQLSTATE 40001／40P01（衝突、死結）最多嘗試 3 次。
	Run(ctx context.Context, fn TxFunc) error
	// RunReadOnly 在 REPEATABLE READ 唯讀交易中執行 fn（讀到的是同一個時間點的一致資料）。
	RunReadOnly(ctx context.Context, fn TxFunc) error
}

// BeginHook 在每個讀寫交易開始、執行 fn 之前執行。
// 用來放必須共用同一個交易的橫切工作。
type BeginHook func(ctx context.Context, tx Tx) error

// Hooks 是每個讀寫交易都會執行的共用擴充點。
type Hooks struct {
	Begin []BeginHook
	// OnRetry 在重試前被呼叫，參數是造成重試的 SQLSTATE（用於監控指標）。
	OnRetry func(sqlstate string)
}

// Runner 是以連線池實作的 TxRunner。
type Runner struct {
	pool    *pgxpool.Pool
	hooks   Hooks
	sleep   func(time.Duration)
	timeout time.Duration
}

// NewRunner 建立 Runner，單次交易逾時為 TxTimeout。
func NewRunner(pool *pgxpool.Pool, hooks Hooks) *Runner {
	return NewRunnerWithTimeout(pool, hooks, TxTimeout)
}

// NewRunnerWithTimeout 建立自訂單次交易逾時的 Runner，只給一次性維運指令使用。
// 例如 `oneshort seed` 從 CI 連遠端資料庫，單一交易的往返次數多，5 秒不夠。
// 連線層的 statement_timeout 不受影響，單一語句仍受限。timeout 不是正數時退回 TxTimeout。
func NewRunnerWithTimeout(pool *pgxpool.Pool, hooks Hooks, timeout time.Duration) *Runner {
	if timeout <= 0 {
		timeout = TxTimeout
	}
	return &Runner{pool: pool, hooks: hooks, sleep: time.Sleep, timeout: timeout}
}

// txMarker 是放在 context 裡的標記，表示目前在交易中。
type txMarker struct{}

// afterCommitKey 是放在讀寫交易 context 裡的 commit 後回呼清單 key。
type afterCommitKey struct{}

// afterCommitQueue 收集同一次交易嘗試中註冊的 commit 後工作；若該次嘗試回滾或重試，清單會直接丟棄。
type afterCommitQueue struct {
	mu  sync.Mutex
	fns []func(context.Context)
}

func (q *afterCommitQueue) add(fn func(context.Context)) {
	q.mu.Lock()
	q.fns = append(q.fns, fn)
	q.mu.Unlock()
}

func (q *afterCommitQueue) drain() []func(context.Context) {
	q.mu.Lock()
	fns := q.fns
	q.fns = nil
	q.mu.Unlock()
	return fns
}

// InTx 回報 ctx 是否屬於一個進行中的交易。
func InTx(ctx context.Context) bool {
	inTx, _ := ctx.Value(txMarker{}).(bool)
	return inTx
}

// AfterCommit 在目前讀寫交易註冊一個 commit 成功後才會執行的工作。
// 若交易回滾或重試，前一次嘗試註冊的工作不會被執行；工作執行時的 context 已脫離交易與請求取消。
func AfterCommit(ctx context.Context, fn func(context.Context)) error {
	if fn == nil {
		return nil
	}
	q, _ := ctx.Value(afterCommitKey{}).(*afterCommitQueue)
	if q == nil || !InTx(ctx) {
		return ErrNotInTx
	}
	q.add(fn)
	return nil
}

// Run 實作 TxRunner。
func (r *Runner) Run(ctx context.Context, fn TxFunc) error {
	return r.run(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite}, true, fn)
}

// RunReadOnly 實作 TxRunner。
func (r *Runner) RunReadOnly(ctx context.Context, fn TxFunc) error {
	return r.run(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, false, fn)
}

// run 執行交易，遇到可重試的錯誤時等待一小段時間（10ms、40ms…）後重試。
func (r *Runner) run(ctx context.Context, opts pgx.TxOptions, withHooks bool, fn TxFunc) error {
	if InTx(ctx) {
		return ErrNestedTx
	}
	for attempt := 1; ; attempt++ {
		err := r.once(ctx, opts, withHooks, fn)
		if err == nil || !IsRetryable(err) || attempt == TxMaxAttempts || ctx.Err() != nil {
			return err
		}
		if r.hooks.OnRetry != nil {
			r.hooks.OnRetry(SQLState(err))
		}
		r.sleep(time.Duration(attempt*attempt) * 10 * time.Millisecond)
	}
}

// once 執行一次交易：開始 → Begin hook → fn → commit；任一步出錯就回滾。
func (r *Runner) once(ctx context.Context, opts pgx.TxOptions, withHooks bool, fn TxFunc) (err error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	ptx, err := r.pool.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("db: 開始交易失敗: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			rbCtx, rbCancel := context.WithTimeout(context.WithoutCancel(ctx), txRollbackTimeout)
			defer rbCancel()
			_ = ptx.Rollback(rbCtx)
		}
	}()

	t := txImpl{ptx}
	var afterCommit *afterCommitQueue
	txCtx := context.WithValue(ctx, txMarker{}, true)
	if withHooks {
		afterCommit = &afterCommitQueue{}
		txCtx = context.WithValue(txCtx, afterCommitKey{}, afterCommit)
		for _, h := range r.hooks.Begin {
			if err = h(txCtx, t); err != nil {
				return err
			}
		}
	}
	if err = fn(txCtx, t); err != nil {
		return err
	}
	if err = ptx.Commit(ctx); err != nil {
		return fmt.Errorf("db: 提交交易失敗: %w", err)
	}
	committed = true
	if afterCommit != nil {
		postCtx := context.WithValue(context.WithoutCancel(ctx), txMarker{}, false)
		postCtx = context.WithValue(postCtx, afterCommitKey{}, nil)
		for _, cb := range afterCommit.drain() {
			cb(postCtx)
		}
	}
	return nil
}

// txImpl 把 pgx.Tx 包成 Tx 介面。
type txImpl struct{ pgx.Tx }

func (txImpl) inTransaction() {}
