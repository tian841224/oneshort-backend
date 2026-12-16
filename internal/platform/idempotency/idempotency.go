// Package idempotency 讓帶 Idempotency-Key 的寫入請求最多執行一次，並能重放已完成請求的回應。
//
// 用途：HTTP 中介層（platform/httpx）把鍵放進 context；每個讀寫交易開始時，BeginHook 在同一個交易內
// 登記（帳號 × 鍵 × 請求雜湊）。唯一鍵保證同一個鍵只有一個交易能 commit，其餘回 409 REQUEST_IN_PROGRESS。
// 交易 commit 後由中介層補寫回應（Store.Complete），之後相同的請求直接重放。用例本身不感知冪等。
package idempotency

import (
	"context"
	"crypto/sha256"
	"sync/atomic"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/idempotency/sqlcgen"
)

// Request 是一個帶冪等鍵的請求，由中介層建立並放進 context。
// 一個請求只對應一個寫入交易（一個用例一個交易）。
type Request struct {
	AccountID uuid.UUID
	Key       uuid.UUID
	// Hash 是 HashRequest 的結果，用來辨識「同一個鍵是否送了不同的請求」。
	Hash []byte

	committed atomic.Bool
}

// Committed 回報這個請求的交易是否已經 commit。只有 commit 過，資料庫裡才有可以補寫回應的紀錄。
func (r *Request) Committed() bool { return r.committed.Load() }

// MarkCommitted 標記交易已 commit。BeginHook 在 commit 後呼叫；回滾或重試的嘗試不會呼叫。
func (r *Request) MarkCommitted() { r.committed.Store(true) }

type requestKey struct{}

// WithRequest 回傳帶有冪等請求的 context。
func WithRequest(ctx context.Context, r *Request) context.Context {
	return context.WithValue(ctx, requestKey{}, r)
}

// RequestFromContext 取出 context 內的冪等請求。
func RequestFromContext(ctx context.Context) (*Request, bool) {
	r, ok := ctx.Value(requestKey{}).(*Request)
	return r, ok && r != nil
}

// HashRequest 回傳請求的 SHA-256：方法、路徑與 query、body。欄位間以 NUL 分隔，不同欄位的內容不會拼接成同一個雜湊。
func HashRequest(method, target string, body []byte) []byte {
	h := sha256.New()
	h.Write([]byte(method))
	h.Write([]byte{0})
	h.Write([]byte(target))
	h.Write([]byte{0})
	h.Write(body)
	return h.Sum(nil)
}

// BeginHook 回傳要註冊到 db.Hooks.Begin 的掛鉤：context 帶有冪等請求時，在交易內登記該鍵。
// 鍵已存在（另一個相同請求正在執行或剛完成）時回 409 REQUEST_IN_PROGRESS，交易不會執行 callback。
// 另一個交易尚未結束時，登記會等到對方 commit 或 rollback：對方回滾，這個交易就能繼續執行。
func BeginHook(clk clock.Clock) db.BeginHook {
	return func(ctx context.Context, tx db.Tx) error {
		req, ok := RequestFromContext(ctx)
		if !ok {
			return nil
		}
		n, err := sqlcgen.New(tx).InsertIdempotencyKey(ctx, sqlcgen.InsertIdempotencyKeyParams{
			AccountID:      req.AccountID,
			IdempotencyKey: req.Key,
			RequestHash:    req.Hash,
			CreatedAt:      clk.Now().UTC(),
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return apperr.ErrRequestInProgress
		}
		return db.AfterCommit(ctx, func(context.Context) { req.MarkCommitted() })
	}
}
