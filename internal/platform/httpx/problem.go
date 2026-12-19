// Package httpx 是建立在 Gin 之上的 HTTP 基礎設施：middleware、依權限等級掛載路由、
// 請求解析與驗證、problem+json 錯誤格式與健康檢查端點。這裡不放任何業務邏輯。
//
// 用途：本檔案負責把錯誤轉成統一的 JSON 錯誤回應（RFC 9457 problem+json），
// 並把系統內部錯誤寫進 log（不讓細節外洩給前端）。
package httpx

import (
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

// RetryAfterHeader 是建議客戶端等待幾秒再重試的回應標頭，值至少為 1。
const RetryAfterHeader = "Retry-After"

// Problem 是 RFC 9457 錯誤回應的內容。
type Problem struct {
	Type      string         `json:"type"`
	Title     string         `json:"title"`
	Status    int            `json:"status"`
	Code      string         `json:"code"`
	Detail    string         `json:"detail"`
	Errors    []ProblemField `json:"errors,omitempty"`
	RequestID string         `json:"request_id,omitempty"`
}

// ProblemField 是 Problem.Errors 的一筆欄位錯誤。
type ProblemField struct {
	Field   string `json:"field"`
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

// ErrorWriter 把錯誤輸出成 problem+json，並把系統內部錯誤寫進 log。
type ErrorWriter struct {
	Logger *slog.Logger
}

// Write 輸出 err。不是 *apperr.Error 的錯誤一律變成 SYSTEM_INTERNAL_ERROR；
// 細節連同 request ID 寫進 log，絕不回傳給前端。
func (ew ErrorWriter) Write(w http.ResponseWriter, r *http.Request, err error) {
	ae, ok := apperr.As(err)
	if !ok || ae.Kind == apperr.KindInternal {
		ew.logger().ErrorContext(r.Context(), "請求處理失敗",
			slog.String("request_id", RequestIDFrom(r.Context())),
			slog.String("method", r.Method),
			slog.String("route", RouteFrom(r.Context())),
			slog.Any("error", err),
		)
		ae = apperr.ErrInternal
	}
	status := ae.Kind.HTTPStatus()
	p := Problem{
		Type:      "about:blank",
		Title:     http.StatusText(status),
		Status:    status,
		Code:      ae.Code,
		Detail:    ae.Message,
		RequestID: RequestIDFrom(r.Context()),
	}
	for _, f := range ae.Fields {
		p.Errors = append(p.Errors, ProblemField(f))
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Cache-Control", "no-store")
	if ae.RetryAfter > 0 {
		w.Header().Set(RetryAfterHeader, strconv.Itoa(retryAfterSeconds(ae.RetryAfter)))
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(p)
}

// retryAfterSeconds 把等待時間無條件進位成整數秒，至少 1 秒。
func retryAfterSeconds(d time.Duration) int {
	return max(1, int(math.Ceil(d.Seconds())))
}

// logger 回傳設定的 logger；沒設定時用預設 logger。
func (ew ErrorWriter) logger() *slog.Logger {
	if ew.Logger != nil {
		return ew.Logger
	}
	return slog.Default()
}

// Abort 輸出 err，並停止執行這個 Gin 請求後續的 handler。
func (ew ErrorWriter) Abort(c *gin.Context, err error) {
	ew.Write(c.Writer, c.Request, err)
	c.Abort()
}
