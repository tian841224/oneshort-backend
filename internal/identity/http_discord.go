// 用途：Discord OAuth（authorize、callback）與會員綁定／解除綁定 Discord 的
// HTTP handler、短效 OAuth cookie 讀寫與請求／回應結構。

package identity

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

const (
	discordOAuthCookieName   = "oneshort_discord_oauth"
	discordUpgradeCookieName = "oneshort_discord_upgrade"
)

type discordAuthorizeQuery struct {
	Intent *DiscordIntent `form:"intent" binding:"required"`
}

type discordAuthorizeResponse struct {
	AuthorizeURL string `json:"authorize_url"`
}

type discordCallbackQuery struct {
	Code  *string `form:"code" binding:"required"`
	State *string `form:"state" binding:"required"`
}

type discordUpgradeRequest struct {
	UpgradeID  *uuid.UUID `json:"upgrade_id" binding:"required" doc:"此次 callback 回傳的升級授權編號，須搭配原訪客 session 與授權 cookie。"`
	PlayerCode *string    `json:"player_code" binding:"required" contract:"minLength=6,maxLength=8,pattern=^[A-Za-z0-9]{6,8}$" doc:"遊戲中的玩家代碼。去除頭尾空白後須為 6 到 8 碼半形英數字，統一大寫，全站唯一，不能用來登入。"`
	Name       *string    `json:"name" binding:"required" contract:"minLength=1,maxLength=20" doc:"名稱長度以原始輸入的字元數計算，上限 20 字；去掉前後空白後不能是空的，儲存的是去掉前後空白後的值。"`
	JobClassID *int16     `json:"job_class_id" binding:"required" contract:"minimum=0" doc:"必須是存在的職業。"`
	Level      *int       `json:"level" binding:"required" contract:"minimum=1,maximum=200"`
}

type discordLoginResponse struct {
	UpgradeID        *uuid.UUID          `json:"upgrade_id" doc:"僅 callback 回傳 202 時提供。確認角色資料後連同原訪客 session 與授權 cookie 送往升級端點。"`
	UpgradeExpiresAt *time.Time          `json:"upgrade_expires_at" doc:"僅 callback 回傳 202 時提供，逾期須重新取得 Discord 授權。"`
	Account          meAccount           `json:"account"`
	Character        *meCharacter        `json:"character"`
	GuestEnded       *guestEndedResponse `json:"guest_ended"`
}

type linkDiscordRequest struct {
	Code  *string `json:"code" binding:"required"`
	State *string `json:"state" binding:"required"`
}

type linkDiscordResponse struct {
	LoginMethods loginMethods `json:"login_methods"`
}

// handleDiscordAuthorize 處理 GET /auth/discord/authorize：寫入短效 OAuth 狀態 cookie 並回傳授權網址。
func (m *Module) handleDiscordAuthorize(c *gin.Context) error {
	var q discordAuthorizeQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		return err
	}
	intent, err := ParseDiscordIntent(string(*q.Intent))
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	res, err := m.AuthorizeDiscord(ctx, principal.From(ctx), intent)
	if err != nil {
		return err
	}
	setDiscordOAuthCookie(c, res.StateCookie, res.StateCookieMaxAge)
	c.JSON(http.StatusOK, discordAuthorizeResponse{AuthorizeURL: res.AuthorizeURL})
	return nil
}

// handleDiscordCallback 驗證 state 並辨認 Discord 身分。只有訪客原地升級須再確認角色資料。
func (m *Module) handleDiscordCallback(c *gin.Context) error {
	stateCookie, _ := c.Cookie(discordOAuthCookieName)
	clearDiscordOAuthCookie(c)

	var q discordCallbackQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.CompleteDiscordLogin(ctx, principal.From(ctx), DiscordCallbackInput{
		Code:        *q.Code,
		State:       *q.State,
		StateCookie: stateCookie,
		UserAgent:   c.Request.UserAgent(),
		IP:          httpx.ClientIP(c.Request, m.trustedProxyHops),
	})
	if err != nil {
		return discordLoginFailure(c, out, err)
	}
	writeDiscordLogin(c, out)
	return nil
}

func (m *Module) handleDiscordUpgrade(c *gin.Context) error {
	var req discordUpgradeRequest
	if err := httpx.BindStrictJSON(c, &req); err != nil {
		return err
	}
	grant, _ := c.Cookie(discordUpgradeCookieName)
	ctx := c.Request.Context()
	out, err := m.CompleteDiscordUpgrade(ctx, principal.From(ctx), DiscordUpgradeInput{
		UpgradeID: *req.UpgradeID, Grant: grant, PlayerCode: *req.PlayerCode,
		Name: *req.Name, JobClassID: *req.JobClassID, Level: *req.Level,
		UserAgent: c.Request.UserAgent(), IP: httpx.ClientIP(c.Request, m.trustedProxyHops),
	})
	if err != nil {
		return discordLoginFailure(c, out, err)
	}
	setDiscordUpgradeCookie(c, "", -1)
	writeDiscordLogin(c, out)
	return nil
}

// 封禁可能屬於另一個帳號。只有交易已結束原訪客時才清除 cookie，並通知其他分頁更新身分。
func discordLoginFailure(c *gin.Context, out DiscordLoginResult, err error) error {
	if out.GuestEnded != nil {
		httpx.ClearSessionCookie(c)
		setDiscordUpgradeCookie(c, "", -1)
		c.Header(httpx.SessionChangedHeader, "changed")
	}
	return err
}

func writeDiscordLogin(c *gin.Context, out DiscordLoginResult) {
	status := http.StatusOK
	if out.UpgradeID != nil {
		status = http.StatusAccepted
		setDiscordUpgradeCookie(c, out.UpgradeToken, int(discordUpgradeTTL/time.Second))
	} else {
		httpx.SetSessionCookie(c, out.Token, out.CookieMaxAge)
		c.Header(httpx.SessionChangedHeader, "changed")
	}
	resp := discordLoginResponse{
		UpgradeID:        out.UpgradeID,
		UpgradeExpiresAt: out.UpgradeExpiresAt,
		GuestEnded:       toGuestEndedResponse(out.GuestEnded),
		Account:          meAccount{ID: out.AccountID, Kind: AccountKind(out.Kind), IsAdmin: out.IsAdmin},
		Character:        toMECharacter(out.Character),
	}
	c.JSON(status, resp)
}

func setDiscordUpgradeCookie(c *gin.Context, token string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name: discordUpgradeCookieName, Value: token, MaxAge: maxAge,
		Path:     "/api/v3/auth/discord/upgrade",
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	})
}

// handleLinkDiscord 處理 POST /me/identities/discord：綁定 Discord。
func (m *Module) handleLinkDiscord(c *gin.Context) error {
	stateCookie, _ := c.Cookie(discordOAuthCookieName)
	clearDiscordOAuthCookie(c)

	var req linkDiscordRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	res, err := m.LinkDiscord(ctx, principal.From(ctx), LinkDiscordInput{
		Code:        *req.Code,
		State:       *req.State,
		StateCookie: stateCookie,
	})
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, linkDiscordResponse{
		LoginMethods: loginMethods{PIN: res.HasPIN, Discord: true},
	})
	return nil
}

// handleUnlinkDiscord 處理 DELETE /me/identities/discord：解除 Discord 綁定並回傳 204。
func (m *Module) handleUnlinkDiscord(c *gin.Context) error {
	ctx := c.Request.Context()
	if err := m.UnlinkDiscord(ctx, principal.From(ctx)); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

func setDiscordOAuthCookie(c *gin.Context, val string, maxAge time.Duration) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     discordOAuthCookieName,
		Value:    val,
		Path:     "/api/v3",
		MaxAge:   int(maxAge / time.Second),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

func clearDiscordOAuthCookie(c *gin.Context) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     discordOAuthCookieName,
		Value:    "",
		Path:     "/api/v3",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

func toMECharacter(ch *DiscordLoginCharacter) *meCharacter {
	if ch == nil {
		return nil
	}
	return &meCharacter{
		characterItem: characterItem{
			ID:         ch.ID,
			Name:       ch.Name,
			JobClassID: ch.JobClassID,
			Level:      ch.Level,
		},
		Code: ch.Code,
	}
}
