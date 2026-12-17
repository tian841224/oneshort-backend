// 用途：identity 的 HTTP 路由與 handler：建立訪客、快速登入、登出、查詢自己（/me），
// 以及角色、切換目前角色與設定 PIN 的路由註冊。handler 只綁定請求、
// 取得呼叫者、呼叫用例、寫 cookie 與回應，不做資格判斷（在用例的交易內做）。
// session token 只放在 cookie，不出現在回應 body。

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

// sessionChangedHeader 告訴前端 session token 換了，要重建 WebSocket。
const sessionChangedHeader = "X-Oneshort-Session"

// Routes 是 identity 的全部路由，組裝根掛在 /api/v3 下。
func (m *Module) Routes() []httpx.Route {
	return []httpx.Route{
		{
			Method: http.MethodPost, Path: "/guest-sessions", Access: httpx.AccessPublic, RateLimit: ratelimit.GuestCreate, Handler: m.handleCreateGuest,
			Request: createGuestRequest{}, Response: guestSessionResponse{}, Status: http.StatusCreated,
		},
		{
			Method: http.MethodGet, Path: "/auth/discord/authorize", Access: httpx.AccessPublic, RateLimit: ratelimit.Query, Handler: m.handleDiscordAuthorize,
			Query: discordAuthorizeQuery{}, Response: discordAuthorizeResponse{},
		},
		{
			Method: http.MethodGet, Path: "/auth/discord/callback", Access: httpx.AccessPublic, RateLimit: ratelimit.Login, Handler: m.handleDiscordCallback,
			Query: discordCallbackQuery{}, Response: discordLoginResponse{},
		},
		{
			Method: http.MethodGet, Path: "/auth/quick-login/status", Access: httpx.AccessPublic, RateLimit: ratelimit.Query, Handler: m.handleQuickLoginStatus,
			Query: quickLoginStatusQuery{}, Response: quickLoginStatusResponse{},
		},
		{
			Method: http.MethodPost, Path: "/auth/quick-login", Access: httpx.AccessPublic, RateLimit: ratelimit.Login, Handler: m.handleQuickLogin,
			Request: quickLoginRequest{}, Response: quickLoginResponse{},
		},
		{
			Method: http.MethodPost, Path: "/auth/logout", Access: httpx.AccessPublic, Handler: m.handleLogout,
			Request: httpx.NoBody{}, Response: httpx.NoContent{},
		},
		{
			Method: http.MethodGet, Path: "/me", Access: httpx.AccessSession, Handler: m.handleGetMe,
			Response: meResponse{},
		},
		{
			Method: http.MethodPatch, Path: "/me/session", Access: httpx.AccessSession, Handler: m.handleSwitchSessionCharacter,
			Request: updateSessionRequest{}, Response: updateSessionResponse{},
		},
		{
			Method: http.MethodPut, Path: "/me/pin", Access: httpx.AccessMember, Handler: m.handleUpdatePIN,
			Request: updatePINRequest{}, Response: httpx.NoContent{},
		},
		{
			Method: http.MethodGet, Path: "/me/characters", Access: httpx.AccessSession, Handler: m.handleListCharacters,
			Response: characterList{},
		},
		{
			Method: http.MethodPost, Path: "/me/characters", Access: httpx.AccessMember, Handler: m.handleCreateCharacter,
			Request: createCharacterRequest{}, Response: characterResponse{}, Status: http.StatusCreated,
		},
		{
			Method: http.MethodPatch, Path: "/me/characters/:characterId", Access: httpx.AccessSession, Handler: m.handleUpdateCharacter,
			URI: characterURI{}, Request: updateCharacterRequest{}, Response: characterResponse{},
		},
		{
			Method: http.MethodDelete, Path: "/me/characters/:characterId", Access: httpx.AccessMember, Handler: m.handleDeleteCharacter,
			URI: characterURI{}, Response: httpx.NoContent{},
		},
		{
			Method: http.MethodPost, Path: "/me/identities/discord", Access: httpx.AccessMember, Handler: m.handleLinkDiscord,
			Request: linkDiscordRequest{}, Response: linkDiscordResponse{},
			Errors: map[int]any{http.StatusConflict: mergeConflictProblem{}},
		},
		{
			Method: http.MethodDelete, Path: "/me/identities/discord", Access: httpx.AccessMember, Handler: m.handleUnlinkDiscord,
			Response: httpx.NoContent{},
		},
		{
			Method: http.MethodPost, Path: "/me/account-merges", Access: httpx.AccessMember, Handler: m.handleConfirmAccountMerge,
			Request: confirmAccountMergeRequest{}, Response: confirmAccountMergeResponse{},
		},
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
	httpx.SetSessionCookie(c, out.Token, guestCookieMaxAge)
	c.Header(sessionChangedHeader, "changed")
	c.JSON(http.StatusCreated, guestSessionResponse{
		Account:   accountItem{ID: out.AccountID, Kind: string(principal.KindGuest)},
		Character: characterItem{ID: out.CharacterID, Name: out.Name, JobClassID: out.JobClassID, Level: out.Level},
	})
	return nil
}

// handleLogout 處理 POST /auth/logout：不論有沒有 session 都回 204、清除 cookie，並加上 X-Oneshort-Session。
// 用 cookie 的 token 而不是解析後的登入者，已過期的 session 也能撤銷。
func (m *Module) handleLogout(c *gin.Context) error {
	token, _ := c.Cookie(httpx.SessionCookieName)
	if err := m.Logout(c.Request.Context(), token); err != nil {
		return err
	}
	httpx.ClearSessionCookie(c)
	c.Header(sessionChangedHeader, "changed")
	c.Status(http.StatusNoContent)
	return nil
}

type meAccount struct {
	ID      uuid.UUID `json:"id"`
	Kind    string    `json:"kind"`
	IsAdmin bool      `json:"is_admin"`
}

type meCharacter struct {
	characterItem
	Code *string `json:"code"`
}

type loginMethods struct {
	PIN     bool `json:"pin"`
	Discord bool `json:"discord"`
}

type sessionItem struct {
	ExpiresAt         time.Time  `json:"expires_at"`
	AbsoluteExpiresAt *time.Time `json:"absolute_expires_at"`
}

type meResponse struct {
	Account      meAccount    `json:"account"`
	Character    *meCharacter `json:"character"`
	LoginMethods loginMethods `json:"login_methods"`
	Session      sessionItem  `json:"session"`
}

// handleGetMe 處理 GET /me：回傳帳號、目前角色（沒有時為 null）、登入方式與 session 期限。
func (m *Module) handleGetMe(c *gin.Context) error {
	ctx := c.Request.Context()
	me, err := m.GetMe(ctx, principal.From(ctx))
	if err != nil {
		return err
	}
	resp := meResponse{
		Account:      meAccount{ID: me.AccountID, Kind: string(me.Kind), IsAdmin: me.IsAdmin},
		LoginMethods: loginMethods{PIN: me.HasPIN, Discord: me.HasDiscord},
		Session:      sessionItem{ExpiresAt: me.ExpiresAt.UTC()},
	}
	if me.AbsoluteExpiresAt != nil {
		abs := me.AbsoluteExpiresAt.UTC()
		resp.Session.AbsoluteExpiresAt = &abs
	}
	if ch := me.Character; ch != nil {
		resp.Character = &meCharacter{
			characterItem: characterItem{ID: ch.ID, Name: ch.Name, JobClassID: ch.JobClassID, Level: ch.Level},
			Code:          ch.Code,
		}
	}
	c.JSON(http.StatusOK, resp)
	return nil
}

type quickLoginStatusQuery struct {
	Code *string `form:"code" binding:"required"`
}

type quickLoginStatusResponse struct {
	Code   string `json:"code"`
	Status string `json:"status"`
}

// handleQuickLoginStatus 處理 GET /auth/quick-login/status：回傳正規化後的代碼與狀態。
func (m *Module) handleQuickLoginStatus(c *gin.Context) error {
	var q quickLoginStatusQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		return err
	}
	res, err := m.GetQuickLoginStatus(c.Request.Context(), *q.Code)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, quickLoginStatusResponse{
		Code:   res.Code,
		Status: string(res.Status),
	})
	return nil
}

type quickLoginRequest struct {
	Code       *string `json:"code" binding:"required"`
	PIN        *string `json:"pin" binding:"required"`
	Name       *string `json:"name"`
	JobClassID *int16  `json:"job_class_id"`
	Level      *int    `json:"level"`
}

type quickLoginCharacterItem struct {
	characterItem
	Code string `json:"code"`
}

type guestEndedResponse struct {
	LeftParty             bool `json:"left_party"`
	CancelledApplications int  `json:"cancelled_applications"`
}

func toGuestEndedResponse(in *GuestEndResult) *guestEndedResponse {
	if in == nil {
		return nil
	}
	return &guestEndedResponse{LeftParty: in.LeftParty, CancelledApplications: in.CancelledApplications}
}

type quickLoginResponse struct {
	Account    meAccount               `json:"account"`
	Character  quickLoginCharacterItem `json:"character"`
	GuestEnded *guestEndedResponse     `json:"guest_ended"`
}

// handleQuickLogin 處理 POST /auth/quick-login：成功回 200、設定會員 session cookie 並加上 X-Oneshort-Session。
func (m *Module) handleQuickLogin(c *gin.Context) error {
	var req quickLoginRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.QuickLogin(ctx, principal.From(ctx), QuickLoginInput{
		Code:       *req.Code,
		PIN:        *req.PIN,
		Name:       req.Name,
		JobClassID: req.JobClassID,
		Level:      req.Level,
		UserAgent:  c.Request.UserAgent(),
		IP:         httpx.ClientIP(c.Request, m.trustedProxyHops),
	})
	if err != nil {
		return err
	}
	httpx.SetSessionCookie(c, out.Token, out.CookieMaxAge)
	c.Header(sessionChangedHeader, "changed")
	resp := quickLoginResponse{
		GuestEnded: toGuestEndedResponse(out.GuestEnded),
		Account:    meAccount{ID: out.AccountID, Kind: string(out.Kind), IsAdmin: out.IsAdmin},
		Character: quickLoginCharacterItem{
			characterItem: characterItem{
				ID: out.Character.ID, Name: out.Character.Name,
				JobClassID: out.Character.JobClassID, Level: out.Character.Level,
			},
			Code: out.Character.Code,
		},
	}
	c.JSON(http.StatusOK, resp)
	return nil
}
