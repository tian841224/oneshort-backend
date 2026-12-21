// 用途：Idempotency-Key 中介層。有 session 的寫入請求帶 Idempotency-Key 時，確保同一個鍵最多執行一次：
// 已完成的請求依路由授權重放儲存的回應，同鍵不同請求回 409，處理中回 409；其餘放行並把鍵放進 context，
// 讓業務交易開始時登記（見 platform/idempotency）。交易 commit 之後才補寫回應。

package httpx

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/idempotency"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

const (
	// IdempotencyKeyHeader 是客戶端提供冪等鍵的請求標頭。
	IdempotencyKeyHeader = "Idempotency-Key"
	// IdempotentReplayedHeader 標示這個回應是重放先前儲存的結果。
	IdempotentReplayedHeader = "Idempotent-Replayed"

	// uuidTextLength 是標準 UUID 文字（8-4-4-4-12）的長度。
	uuidTextLength = 36
	// completeTimeout 是補寫回應的時間上限；回應已送出，不再受請求取消影響。
	completeTimeout = 3 * time.Second
)

// IdempotencyStore 是中介層需要的冪等紀錄讀寫，由 *idempotency.Store 實作。
type IdempotencyStore interface {
	Find(ctx context.Context, accountID, key uuid.UUID) (idempotency.Record, bool, error)
	Complete(ctx context.Context, accountID, key uuid.UUID, r idempotency.Response) error
}

// isWriteMethod 回報 HTTP 方法是否會寫入資料（冪等鍵只對這些方法有意義）。
func isWriteMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// idempotent 回傳冪等鍵中介層。沒有帶鍵或沒有 session 的請求直接放行。
func idempotent(store IdempotencyStore, ew ErrorWriter, rt Route) gin.HandlerFunc {
	// HTTP 方法不含空格。版本只影響請求比對，保留原本的帳號與冪等鍵，避免跨版重複寫入。
	method := rt.Method
	if rt.ReplayVersion != "" {
		method += " " + rt.ReplayVersion
	}
	return func(c *gin.Context) {
		raw := c.GetHeader(IdempotencyKeyHeader)
		p := principal.From(c.Request.Context())
		if raw == "" || !p.HasSession() {
			c.Next()
			return
		}
		if len(raw) != uuidTextLength {
			ew.Abort(c, apperr.ErrIdempotencyKeyInvalid)
			return
		}
		key, err := uuid.Parse(raw)
		if err != nil {
			ew.Abort(c, apperr.ErrIdempotencyKeyInvalid)
			return
		}

		body, err := io.ReadAll(c.Request.Body)
		if err != nil {
			if IsBodyTooLarge(err) {
				ew.Abort(c, apperr.ErrBodyTooLarge)
				return
			}
			ew.Abort(c, apperr.ErrValidation)
			return
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(body))
		hash := idempotency.HashRequest(method, c.Request.URL.RequestURI(), body)

		ctx := c.Request.Context()
		rec, found, err := store.Find(ctx, p.AccountID, key)
		if err != nil {
			ew.Abort(c, err)
			return
		}
		if found {
			switch {
			case !bytes.Equal(rec.RequestHash, hash):
				ew.Abort(c, apperr.ErrIdempotencyKeyMismatch)
			case rec.Completed:
				if rt.AuthorizeReplay != nil {
					if err := withoutBindingRecord(c, rt.AuthorizeReplay); err != nil {
						ew.Abort(c, err)
						return
					}
				}
				replay(c, rec.Response)
			default:
				ew.Abort(c, apperr.ErrRequestInProgress)
			}
			return
		}

		req := &idempotency.Request{AccountID: p.AccountID, Key: key, Hash: hash}
		c.Request = c.Request.WithContext(idempotency.WithRequest(ctx, req))
		cw := &captureWriter{ResponseWriter: c.Writer}
		c.Writer = cw
		c.Next()

		// 只有業務交易確實 commit，資料庫才有這個鍵的紀錄；回滾的請求沒有東西可補。
		if !req.Committed() {
			return
		}
		if cw.overflow {
			ew.logger().WarnContext(ctx, "冪等回應超過可儲存的上限，之後以同一個鍵重送會回 REQUEST_IN_PROGRESS",
				slog.String("request_id", RequestIDFrom(ctx)),
				slog.String("route", RouteFrom(ctx)),
				slog.String("account_id", p.AccountID.String()),
			)
			return
		}
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), completeTimeout)
		defer cancel()
		if err := store.Complete(saveCtx, p.AccountID, key, idempotency.Response{
			Status:      c.Writer.Status(),
			ContentType: c.Writer.Header().Get("Content-Type"),
			Body:        cw.body.Bytes(),
		}); err != nil && !errors.Is(err, context.Canceled) {
			ew.logger().WarnContext(ctx, "補寫冪等回應失敗，之後以同一個鍵重送會回 REQUEST_IN_PROGRESS",
				slog.String("request_id", RequestIDFrom(ctx)),
				slog.String("route", RouteFrom(ctx)),
				slog.String("account_id", p.AccountID.String()),
				slog.Any("error", err),
			)
		}
	}
}

// replay 以儲存的狀態碼、Content-Type 與內容重新輸出回應；不還原 Set-Cookie。
func replay(c *gin.Context, r idempotency.Response) {
	h := c.Writer.Header()
	h.Set(IdempotentReplayedHeader, "true")
	h.Set("Cache-Control", "no-store")
	if r.ContentType == "" {
		c.Status(r.Status)
		c.Writer.WriteHeaderNow()
	} else {
		c.Data(r.Status, r.ContentType, r.Body)
	}
	c.Abort()
}

// captureWriter 在回應照常送出的同時，保留內容供之後補寫；超過上限就停止保留。
type captureWriter struct {
	gin.ResponseWriter
	body     bytes.Buffer
	overflow bool
}

func (w *captureWriter) Write(b []byte) (int, error) {
	w.capture(b)
	return w.ResponseWriter.Write(b)
}

func (w *captureWriter) WriteString(s string) (int, error) {
	w.capture([]byte(s))
	return w.ResponseWriter.WriteString(s)
}

func (w *captureWriter) capture(b []byte) {
	if w.overflow {
		return
	}
	if w.body.Len()+len(b) > idempotency.MaxResponseBytes {
		w.overflow = true
		w.body.Reset()
		return
	}
	w.body.Write(b)
}
