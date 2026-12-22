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

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

// 角色回應新增必要的 player_code，三條寫入路由不能重放缺少該欄位的舊回應。
const characterReplayVersion = "player-code-v1"

// Routes 是 identity 的全部路由，組裝根掛在 /api/v3 下。
func (m *Module) Routes() []httpx.Route {
	return []httpx.Route{
		{
			Method: http.MethodPost, Path: "/guest-sessions", Access: httpx.AccessPublic, RateLimit: ratelimit.GuestCreate, Handler: m.handleCreateGuest,
			Request: createGuestRequest{}, Response: guestSessionResponse{}, Status: http.StatusCreated, SessionChanged: true,
		},
		{
			Method: http.MethodGet, Path: "/auth/discord/authorize", Access: httpx.AccessPublic, RateLimit: ratelimit.PublicQuery, Handler: m.handleDiscordAuthorize,
			Query: discordAuthorizeQuery{}, Response: discordAuthorizeResponse{},
		},
		{
			Method: http.MethodGet, Path: "/auth/discord/callback", Access: httpx.AccessPublic, RateLimit: ratelimit.Login, Handler: m.handleDiscordCallback,
			Query: discordCallbackQuery{}, Response: discordLoginResponse{}, SessionChanged: true, SessionClearedOnForbidden: true, ExplicitSessionCookie: true,
			Statuses: []int{http.StatusOK, http.StatusAccepted}, SessionChangedStatus: http.StatusOK,
		},
		{
			Method: http.MethodPost, Path: "/auth/discord/upgrade", Access: httpx.AccessSession, RateLimit: ratelimit.Login, Handler: m.handleDiscordUpgrade,
			Request: discordUpgradeRequest{}, Response: discordLoginResponse{}, SessionChanged: true, SessionClearedOnForbidden: true, ExplicitSessionCookie: true,
		},
		{
			Method: http.MethodGet, Path: "/auth/quick-login/status", Access: httpx.AccessPublic, RateLimit: ratelimit.PublicQuery, Handler: m.handleQuickLoginStatus,
			Query: quickLoginStatusQuery{}, Response: quickLoginStatusResponse{},
		},
		{
			Method: http.MethodPost, Path: "/auth/quick-login", Access: httpx.AccessPublic, RateLimit: ratelimit.Login, Handler: m.handleQuickLogin,
			Request: quickLoginRequest{}, Response: quickLoginResponse{}, SessionChanged: true, ExplicitSessionCookie: true,
		},
		{
			Method: http.MethodPost, Path: "/auth/logout", Access: httpx.AccessPublic, Handler: m.handleLogout,
			Request: httpx.NoBody{}, Response: httpx.NoContent{}, SessionChanged: true,
		},
		{
			Method: http.MethodGet, Path: "/me", Access: httpx.AccessSession, Handler: m.handleGetMe,
			Response: meResponse{},
		},
		{
			Method: http.MethodPatch, Path: "/me/session", Access: httpx.AccessSession, Handler: m.handleSwitchSessionCharacter, AuthorizeReplay: m.handleCharacterReplay,
			Request: updateSessionRequest{}, Response: updateSessionResponse{},
			ReplayVersion: characterReplayVersion,
		},
		{
			Method: http.MethodPut, Path: "/me/pin", Access: httpx.AccessMember, Handler: m.handleUpdatePIN,
			Request: updatePINRequest{}, Response: httpx.NoContent{}, SessionChanged: true,
		},
		{
			Method: http.MethodGet, Path: "/me/characters", Access: httpx.AccessSession, Handler: m.handleListCharacters,
			Response: characterList{},
		},
		{
			Method: http.MethodPost, Path: "/me/characters", Access: httpx.AccessMember, Handler: m.handleCreateCharacter, AuthorizeReplay: m.handleCharacterReplay,
			Request: createCharacterRequest{}, Response: characterResponse{}, Status: http.StatusCreated,
			ReplayVersion: characterReplayVersion,
		},
		{
			Method: http.MethodPatch, Path: "/me/characters/:characterId", Access: httpx.AccessSession, Handler: m.handleUpdateCharacter, AuthorizeReplay: m.handleCharacterReplay,
			URI: characterURI{}, Request: updateCharacterRequest{}, Response: characterResponse{},
			ReplayVersion: characterReplayVersion,
		},
		{
			Method: http.MethodDelete, Path: "/me/characters/:characterId", Access: httpx.AccessMember, Handler: m.handleDeleteCharacter,
			URI: characterURI{}, Response: httpx.NoContent{},
		},
		{
			Method: http.MethodGet, Path: "/characters/:characterId/avatar", Access: httpx.AccessPublic, RateLimit: ratelimit.MediaImage, Handler: m.handleCharacterAvatar,
			URI: characterURI{}, Response: httpx.Image{},
		},
		{
			Method: http.MethodPost, Path: "/me/identities/discord", Access: httpx.AccessMember, Handler: m.handleLinkDiscord,
			Request: linkDiscordRequest{}, Response: linkDiscordResponse{},
		},
		{
			Method: http.MethodDelete, Path: "/me/identities/discord", Access: httpx.AccessMember, Handler: m.handleUnlinkDiscord,
			Response: httpx.NoContent{},
		},
	}
}

// createGuestRequest 只驗證必填；暱稱長度、等級範圍、職業由用例（domain.go 與外鍵）驗證。
// 職業代碼 0（初心者）是合法值，所以數字欄位用指標表示「有沒有給」。
type createGuestRequest struct {
	Name       *string `json:"name" binding:"required" contract:"minLength=1,maxLength=20" doc:"名稱長度以原始輸入的字元數計算，上限 20 字；去掉前後空白後不能是空的，儲存的是去掉前後空白後的值。"`
	JobClassID *int16  `json:"job_class_id" binding:"required" contract:"minimum=0" doc:"必須是存在的職業。"`
	Level      *int    `json:"level" binding:"required" contract:"minimum=1,maximum=200"`
}

type accountItem struct {
	ID   uuid.UUID   `json:"id"`
	Kind AccountKind `json:"kind"`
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
	c.Header(httpx.SessionChangedHeader, "changed")
	c.JSON(http.StatusCreated, guestSessionResponse{
		Account:   accountItem{ID: out.AccountID, Kind: AccountGuest},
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
	c.Header(httpx.SessionChangedHeader, "changed")
	c.Status(http.StatusNoContent)
	return nil
}

type meAccount struct {
	ID      uuid.UUID   `json:"id"`
	Kind    AccountKind `json:"kind"`
	IsAdmin bool        `json:"is_admin"`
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

// meCurrentCharacter 是 GET /me 的目前角色與上傳圖示版本。
type meCurrentCharacter struct {
	meCharacter
	PlayerCode  *string   `json:"player_code" doc:"僅本人可查看的遊戲玩家代碼，未填時為 null，不作登入或身分驗證。"`
	UpdatedAt   time.Time `json:"updated_at"`
	IconVersion *string   `json:"icon_version" doc:"上傳圖示的版本。null 時顯示內建 ICON，毋須發送圖片請求。有版本時在公開讀取網址附加 ?v={icon_version}。"`
}

type meResponse struct {
	Account      meAccount           `json:"account"`
	Character    *meCurrentCharacter `json:"character"`
	LoginMethods loginMethods        `json:"login_methods"`
	Session      sessionItem         `json:"session"`
}

// handleGetMe 處理 GET /me：回傳帳號、目前角色（沒有時為 null）、登入方式與 session 期限。
func (m *Module) handleGetMe(c *gin.Context) error {
	ctx := c.Request.Context()
	me, err := m.GetMe(ctx, principal.From(ctx))
	if err != nil {
		return err
	}
	resp := meResponse{
		Account:      meAccount{ID: me.AccountID, Kind: AccountKind(me.Kind), IsAdmin: me.IsAdmin},
		LoginMethods: loginMethods{PIN: me.HasPIN, Discord: me.HasDiscord},
		Session:      sessionItem{ExpiresAt: me.ExpiresAt.UTC()},
	}
	if me.AbsoluteExpiresAt != nil {
		abs := me.AbsoluteExpiresAt.UTC()
		resp.Session.AbsoluteExpiresAt = &abs
	}
	if ch := me.Character; ch != nil {
		resp.Character = &meCurrentCharacter{
			meCharacter: meCharacter{
				characterItem: characterItem{ID: ch.ID, Name: ch.Name, JobClassID: ch.JobClassID, Level: ch.Level},
				Code:          ch.Code,
			},
			PlayerCode:  ch.PlayerCode,
			UpdatedAt:   ch.UpdatedAt.UTC(),
			IconVersion: ch.IconVersion,
		}
	}
	c.JSON(http.StatusOK, resp)
	return nil
}

type quickLoginStatusQuery struct {
	Code *string `form:"code" binding:"required" contract:"minLength=1,maxLength=8" doc:"伺服器去掉前後空白後必須是 1 到 8 個半形英數字，小寫字母會轉成大寫。"`
}

type quickLoginStatusResponse struct {
	Code   string           `json:"code"`
	Status QuickLoginStatus `json:"status"`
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
	c.JSON(http.StatusOK, quickLoginStatusResponse(res))
	return nil
}

type quickLoginRequest struct {
	Intent     opt.Optional[QuickLoginIntent] `json:"intent" contract:"nonnull" doc:"register 只註冊或原地升級。角色代碼已占用時回 409 IDENTITY_CODE_TAKEN，保留訪客，請換碼重試。login 只登入既有帳號，查無代碼回 401 IDENTITY_INVALID_CREDENTIALS。省略時，若同時提供 name、job_class_id（含 0）、level 則視為註冊，否則沿用舊版依代碼狀態判斷的流程。"`
	PlayerCode string                         `json:"player_code" contract:"minLength=6,maxLength=8,pattern=^[A-Za-z0-9]{6,8}$" doc:"只在新註冊或訪客原地升級時必填。去除頭尾空白後須為 6 到 8 碼半形英數字，統一大寫，全站唯一。登入既有帳號時忽略。"`
	Code       *string                        `json:"code" binding:"required" contract:"minLength=1,maxLength=8" doc:"伺服器去掉前後空白後必須是 1 到 8 個半形英數字，小寫字母會轉成大寫。"`
	PIN        *string                        `json:"pin" binding:"required" contract:"pattern=^[0-9]{4,6}$" doc:"4 到 6 位半形數字，不去除空白。"`
	Name       *string                        `json:"name" contract:"minLength=1,maxLength=20" doc:"僅註冊或訪客原地升級時必填並檢查。名稱長度以原始輸入的字元數計算，上限 20 字；去掉前後空白後不能是空的，儲存的是去掉前後空白後的值。"`
	JobClassID *int16                         `json:"job_class_id" contract:"minimum=0" doc:"僅註冊或訪客原地升級時必填並檢查。必須是存在的職業。"`
	Level      *int                           `json:"level" contract:"minimum=1,maximum=200" doc:"僅註冊或訪客原地升級時必填並檢查。"`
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
	Account meAccount `json:"account"`
	// Character 是這次登入的目前角色；以已停用角色的代碼登入時為 null。
	Character  *quickLoginCharacterItem `json:"character"`
	GuestEnded *guestEndedResponse      `json:"guest_ended"`
}

// handleQuickLogin 處理 POST /auth/quick-login：成功回 200、設定會員 session cookie 並加上 X-Oneshort-Session。
// 以已停用角色的代碼登入時沒有目前角色，character 為 null。
func (m *Module) handleQuickLogin(c *gin.Context) error {
	var req quickLoginRequest
	if err := httpx.BindStrictJSON(c, &req); err != nil {
		return err
	}
	var intent opt.Optional[QuickLoginIntent]
	if req.Intent.IsSet() {
		raw, _ := req.Intent.Value()
		parsed, err := ParseQuickLoginIntent(string(raw))
		if err != nil {
			return err
		}
		intent = opt.Of(parsed)
	}
	ctx := c.Request.Context()
	out, err := m.QuickLogin(ctx, principal.From(ctx), QuickLoginInput{
		Intent:     intent,
		Code:       *req.Code,
		PIN:        *req.PIN,
		PlayerCode: req.PlayerCode,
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
	c.Header(httpx.SessionChangedHeader, "changed")
	resp := quickLoginResponse{
		GuestEnded: toGuestEndedResponse(out.GuestEnded),
		Account:    meAccount{ID: out.AccountID, Kind: AccountKind(out.Kind), IsAdmin: out.IsAdmin},
	}
	if ch := out.Character; ch != nil {
		resp.Character = &quickLoginCharacterItem{
			characterItem: characterItem{ID: ch.ID, Name: ch.Name, JobClassID: ch.JobClassID, Level: ch.Level},
			Code:          ch.Code,
		}
	}
	c.JSON(http.StatusOK, resp)
	return nil
}
