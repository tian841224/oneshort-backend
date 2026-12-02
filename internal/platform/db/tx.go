package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Transaction limits (docs/framework/04 §4.2).
const (
	TxTimeout     = 5 * time.Second
	TxMaxAttempts = 3
)

// ErrNestedTx is returned when Run/RunReadOnly is called with a context that is already
// inside a transaction. One write use case must use exactly one transaction.
var ErrNestedTx = errors.New("db: nested transaction is not allowed")

// TxFunc is the body of a transaction. It may run more than once (retry on serialization
// failure or deadlock), so it must only touch the database and pure values:
// no Redis, HTTP or other external I/O, and no writes to variables outside the callback
// except assigning the final result as the last step.
type TxFunc func(ctx context.Context, tx Tx) error

// TxRunner runs transactions.
type TxRunner interface {
	// Run executes fn in a READ COMMITTED read-write transaction with a 5 s timeout,
	// retrying up to 3 times on SQLSTATE 40001 / 40P01.
	Run(ctx context.Context, fn TxFunc) error
	// RunReadOnly executes fn in a REPEATABLE READ read-only transaction (consistent snapshot).
	RunReadOnly(ctx context.Context, fn TxFunc) error
}

// BeginHook runs at the start of every read-write transaction, before fn.
// It is the extension point for cross-cutting work that must share the transaction
// (for example idempotency key registration, Phase 1).
type BeginHook func(ctx context.Context, tx Tx) error

// BeforeCommitHook runs after fn succeeded and before commit, in the same transaction
// (for example storing the idempotent result, docs/framework/05 §8).
type BeforeCommitHook func(ctx context.Context, tx Tx) error

// Hooks are the cross-cutting extensions of every read-write transaction.
type Hooks struct {
	Begin        []BeginHook
	BeforeCommit []BeforeCommitHook
	// OnRetry is called before a retry with the SQLSTATE that caused it (metrics).
	OnRetry func(sqlstate string)
}

// Runner is the TxRunner implementation backed by a pool.
type Runner struct {
	pool  *pgxpool.Pool
	hooks Hooks
	sleep func(time.Duration)
}

// NewRunner creates a Runner.
func NewRunner(pool *pgxpool.Pool, hooks Hooks) *Runner {
	return &Runner{pool: pool, hooks: hooks, sleep: time.Sleep}
}

type txMarker struct{}

// InTx reports whether ctx belongs to a running transaction.
func InTx(ctx context.Context) bool {
	_, ok := ctx.Value(txMarker{}).(bool)
	return ok
}

// Run implements TxRunner.
func (r *Runner) Run(ctx context.Context, fn TxFunc) error {
	return r.run(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite}, true, fn)
}

// RunReadOnly implements TxRunner.
func (r *Runner) RunReadOnly(ctx context.Context, fn TxFunc) error {
	return r.run(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, false, fn)
}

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

func (r *Runner) once(ctx context.Context, opts pgx.TxOptions, withHooks bool, fn TxFunc) (err error) {
	ctx, cancel := context.WithTimeout(ctx, TxTimeout)
	defer cancel()

	ptx, err := r.pool.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("db: begin: %w", err)
	}
	defer func() {
		if err != nil {
			_ = ptx.Rollback(context.WithoutCancel(ctx))
		}
	}()

	t := txImpl{ptx}
	ctx = context.WithValue(ctx, txMarker{}, true)
	if withHooks {
		for _, h := range r.hooks.Begin {
			if err = h(ctx, t); err != nil {
				return err
			}
		}
	}
	if err = fn(ctx, t); err != nil {
		return err
	}
	if withHooks {
		for _, h := range r.hooks.BeforeCommit {
			if err = h(ctx, t); err != nil {
				return err
			}
		}
	}
	if err = ptx.Commit(ctx); err != nil {
		return fmt.Errorf("db: commit: %w", err)
	}
	return nil
}

type txImpl struct{ pgx.Tx }

func (txImpl) inTransaction() {}
