// 用途：identity 的 HTTP 路由與 handler。handler 只綁定請求、取得呼叫者、呼叫用例、寫 cookie 與回應，
// 不做資格判斷（在用例的交易內做）。session token 只放在 cookie，不出現在回應 body。

package identity

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

// sessionChangedHeader 告訴前端 session token 換了，要重建 WebSocket（docs/framework/05 §6）。
const sessionChangedHeader = "X-Oneshort-Session"

// Routes 是 identity 的全部路由，組裝根掛在 /api/v3 下。
func (m *Module) Routes() []httpx.Route {
	return []httpx.Route{
		{Method: http.MethodPost, Path: "/guest-sessions", Access: httpx.AccessPublic, RateLimit: ratelimit.GuestCreate, Handler: m.handleCreateGuest},
	}
}

// createGuestRequest 只驗證必填；暱稱長度、等級範圍、職業由用例（domain.go 與外鍵）驗證。
// 職業代碼 0（初心者）是合法值，所以數字欄位用指標表示「有沒有給」。
type createGuestRequest struct {
	Name       *string `json:"name" binding:"required"`
	JobClassID *int16  `json:"job_class_id" binding:"required"`
	Level      *int    `json:"level" binding:"required"`
}

type accountItem struct {
	ID   uuid.UUID `json:"id"`
	Kind string    `json:"kind"`
}

type characterItem struct {
	ID         uuid.UUID `json:"id"`
	Name       string    `json:"name"`
	JobClassID int16     `json:"job_class_id"`
	Level      int16     `json:"level"`
}

type guestSessionResponse struct {
	Account   accountItem   `json:"account"`
	Character characterItem `json:"character"`
}

// handleCreateGuest 處理 POST /guest-sessions：成功回 201、設定 session cookie 並加上 X-Oneshort-Session。
func (m *Module) handleCreateGuest(c *gin.Context) error {
	var req createGuestRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.CreateGuest(ctx, principal.From(ctx), CreateGuestInput{
		Name:       *req.Name,
		JobClassID: *req.JobClassID,
		Level:      *req.Level,
		UserAgent:  c.Request.UserAgent(),
		IP:         httpx.ClientIP(c.Request, m.trustedProxyHops),
	})
	if err != nil {
		return err
	}
	setSessionCookie(c, out.Token, guestCookieMaxAge)
	c.Header(sessionChangedHeader, "changed")
	c.JSON(http.StatusCreated, guestSessionResponse{
		Account:   accountItem{ID: out.AccountID, Kind: string(principal.KindGuest)},
		Character: characterItem{ID: out.CharacterID, Name: out.Name, JobClassID: out.JobClassID, Level: out.Level},
	})
	return nil
}

// setSessionCookie 寫入 session cookie（docs/design/02 §3、docs/framework/07 §4）：HttpOnly、Secure、Path=/、
// SameSite=Lax（各環境前後端同站，docs/framework/09 §1.3）。
func setSessionCookie(c *gin.Context, token string, maxAge time.Duration) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     httpx.SessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(maxAge / time.Second),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}
