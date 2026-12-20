// 用途：Discord OAuth（authorize、callback）與會員綁定／解除綁定 Discord 的
// HTTP handler、短效 OAuth cookie 讀寫與請求／回應結構。

package identity

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

const discordOAuthCookieName = "oneshort_discord_oauth"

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

type discordLoginResponse struct {
	Account    meAccount           `json:"account"`
	Character  *meCharacter        `json:"character"`
	GuestEnded *guestEndedResponse `json:"guest_ended"`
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

// handleDiscordCallback 處理 GET /auth/discord/callback：驗證 state、交換 Discord 身分並設定會員 session cookie。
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
		return err
	}
	httpx.SetSessionCookie(c, out.Token, out.CookieMaxAge)
	c.Header(httpx.SessionChangedHeader, "changed")
	resp := discordLoginResponse{
		GuestEnded: toGuestEndedResponse(out.GuestEnded),
		Account:    meAccount{ID: out.AccountID, Kind: AccountKind(out.Kind), IsAdmin: out.IsAdmin},
		Character:  toMECharacter(out.Character),
	}
	c.JSON(http.StatusOK, resp)
	return nil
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
