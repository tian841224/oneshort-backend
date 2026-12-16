// 用途：冪等紀錄的讀寫：查詢既有紀錄、commit 後補寫回應，以及清除超過保留期限的紀錄。

package idempotency

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/idempotency/sqlcgen"
)

const (
	// RetentionPeriod 是冪等紀錄的保留時間。
	RetentionPeriod = 24 * time.Hour
	// MaxResponseBytes 是可以儲存並重放的回應內容上限；超過時不補寫，該鍵維持「處理中」。
	MaxResponseBytes = 1 << 20

	purgeBatchSize = 1000
)

// Response 是可以重放的 HTTP 回應。
type Response struct {
	Status      int
	ContentType string
	Body        []byte
}

// Record 是一筆冪等紀錄。Completed 為 false 代表請求仍在處理中，或回應無法儲存。
type Record struct {
	RequestHash []byte
	Completed   bool
	Response    Response
}

// Store 讀寫 platform.idempotency_keys。
type Store struct {
	q      db.Querier
	clock  clock.Clock
	logger *slog.Logger
}

// NewStore 建立 Store；q 是連線池（中介層在業務交易之外讀寫）。
func NewStore(q db.Querier, clk clock.Clock) *Store {
	return &Store{q: q, clock: clk, logger: slog.Default()}
}

// WithLogger 設定清除工作使用的 logger。
func (s *Store) WithLogger(l *slog.Logger) *Store {
	s.logger = l
	return s
}

// Find 查詢帳號的冪等鍵紀錄；沒有紀錄時 found 為 false。
func (s *Store) Find(ctx context.Context, accountID, key uuid.UUID) (Record, bool, error) {
	row, err := sqlcgen.New(s.q).FindIdempotencyKey(ctx, sqlcgen.FindIdempotencyKeyParams{AccountID: accountID, IdempotencyKey: key})
	if err != nil {
		if db.IsNoRows(err) {
			return Record{}, false, nil
		}
		return Record{}, false, fmt.Errorf("idempotency: 查詢冪等紀錄失敗: %w", err)
	}
	rec := Record{RequestHash: row.RequestHash}
	if row.ResponseStatus != nil {
		rec.Completed = true
		rec.Response = Response{Status: int(*row.ResponseStatus), Body: row.ResponseBody}
		if row.ResponseContentType != nil {
			rec.Response.ContentType = *row.ResponseContentType
		}
	}
	return rec, true, nil
}

// Complete 在交易 commit 後補上回應。已經有回應的紀錄不會被覆蓋；紀錄不存在時什麼都不做。
func (s *Store) Complete(ctx context.Context, accountID, key uuid.UUID, r Response) error {
	if r.Status < 200 || r.Status > 599 {
		return fmt.Errorf("idempotency: 回應狀態碼 %d 不在可儲存的範圍", r.Status)
	}
	status := int16(r.Status)
	body := r.Body
	if body == nil {
		body = []byte{}
	}
	if _, err := sqlcgen.New(s.q).CompleteIdempotencyKey(ctx, sqlcgen.CompleteIdempotencyKeyParams{
		AccountID:           accountID,
		IdempotencyKey:      key,
		ResponseStatus:      &status,
		ResponseContentType: &r.ContentType,
		ResponseBody:        body,
		CompletedAt:         ptr(s.clock.Now().UTC()),
	}); err != nil {
		return fmt.Errorf("idempotency: 補寫冪等回應失敗: %w", err)
	}
	return nil
}

// PurgeExpired 分批刪除超過保留期限的紀錄，回傳刪除的總筆數。
func (s *Store) PurgeExpired(ctx context.Context) (int64, error) {
	cutoff := s.clock.Now().UTC().Add(-RetentionPeriod)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, err := sqlcgen.New(s.q).DeleteExpiredIdempotencyKeys(ctx, sqlcgen.DeleteExpiredIdempotencyKeysParams{
			Cutoff:    cutoff,
			BatchSize: purgeBatchSize,
		})
		if err != nil {
			return total, fmt.Errorf("idempotency: 清除過期冪等紀錄失敗: %w", err)
		}
		total += n
		if n < purgeBatchSize {
			break
		}
	}
	if total > 0 {
		s.logger.InfoContext(ctx, "idempotency：完成過期冪等紀錄清除", slog.Int64("deleted", total))
	}
	return total, nil
}

func ptr[T any](v T) *T { return &v }
