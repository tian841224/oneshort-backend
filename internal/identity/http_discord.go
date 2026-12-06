// 用途：Discord OAuth（authorize、callback）、會員綁定／解除綁定 Discord 與確認帳號合併的
// HTTP handler、短效 OAuth cookie 讀寫與請求／回應結構。

package identity

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

const discordOAuthCookieName = "oneshort_discord_oauth"

type discordAuthorizeQuery struct {
	Intent *string `form:"intent" binding:"required"`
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
	GuestMerge *guestMergeResponse `json:"guest_merge"`
}

type linkDiscordRequest struct {
	Code  *string `json:"code" binding:"required"`
	State *string `json:"state" binding:"required"`
}

type linkDiscordResponse struct {
	LoginMethods loginMethods `json:"login_methods"`
}

type mergeCharacterResponse struct {
	ID         uuid.UUID `json:"id"`
	Code       *string   `json:"code"`
	Name       string    `json:"name"`
	JobClassID int16     `json:"job_class_id"`
	Level      int16     `json:"level"`
	IsPrimary  bool      `json:"is_primary"`
	IsActive   bool      `json:"is_active"`
}

type mergeAccountResponse struct {
	ID         uuid.UUID                `json:"id"`
	HasPIN     bool                     `json:"has_pin"`
	HasDiscord bool                     `json:"has_discord"`
	Characters []mergeCharacterResponse `json:"characters"`
}

type mergeBlockerResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type mergePreviewResponse struct {
	MergeToken    *string                `json:"merge_token"`
	ExpiresAt     *time.Time             `json:"expires_at"`
	SourceAccount mergeAccountResponse   `json:"source_account"`
	TargetAccount mergeAccountResponse   `json:"target_account"`
	Blockers      []mergeBlockerResponse `json:"blockers"`
	Warnings      []string               `json:"warnings"`
}

type mergeConflictProblem struct {
	Type         string               `json:"type"`
	Title        string               `json:"title"`
	Status       int                  `json:"status"`
	Code         string               `json:"code"`
	Detail       string               `json:"detail"`
	RequestID    string               `json:"request_id,omitempty"`
	MergePreview mergePreviewResponse `json:"merge_preview"`
}

type confirmAccountMergeRequest struct {
	MergeToken *string `json:"merge_token" binding:"required"`
}

type confirmAccountMergeResponse struct {
	Account      meAccount    `json:"account"`
	Character    *meCharacter `json:"character"`
	LoginMethods loginMethods `json:"login_methods"`
}

// handleDiscordAuthorize 處理 GET /auth/discord/authorize：寫入短效 OAuth 狀態 cookie 並回傳授權網址。
func (m *Module) handleDiscordAuthorize(c *gin.Context) error {
	var q discordAuthorizeQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		return err
	}
	intent, err := ParseDiscordIntent(*q.Intent)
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
	c.Header(sessionChangedHeader, "changed")
	resp := discordLoginResponse{
		Account:   meAccount{ID: out.AccountID, Kind: string(out.Kind), IsAdmin: out.IsAdmin},
		Character: toMECharacter(out.Character),
	}
	if out.GuestMerge != nil {
		resp.GuestMerge = &guestMergeResponse{
			Claimed:  toGuestMergeItems(out.GuestMerge.Claimed),
			Skipped:  toGuestMergeItems(out.GuestMerge.Skipped),
			Warnings: toGuestMergeItems(out.GuestMerge.Warnings),
		}
	}
	c.JSON(http.StatusOK, resp)
	return nil
}

// handleLinkDiscord 處理 POST /me/identities/discord：綁定 Discord 或在衝突時回傳 409 problem+json 與合併預覽。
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
	if res.Linked {
		c.JSON(http.StatusOK, linkDiscordResponse{
			LoginMethods: loginMethods{PIN: res.HasPIN, Discord: true},
		})
		return nil
	}

	preview := res.MergePreview
	code, detail := ErrMergeRequired.Code, ErrMergeRequired.Message
	if len(preview.Blockers) > 0 {
		code, detail = ErrMergeBlocked.Code, ErrMergeBlocked.Message
	}
	problem := mergeConflictProblem{
		Type:         "about:blank",
		Title:        http.StatusText(http.StatusConflict),
		Status:       http.StatusConflict,
		Code:         code,
		Detail:       detail,
		RequestID:    httpx.RequestIDFrom(ctx),
		MergePreview: toMergePreviewResponse(*preview),
	}
	body, err := json.Marshal(problem)
	if err != nil {
		return err
	}
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusConflict, "application/problem+json", body)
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

// handleConfirmAccountMerge 處理 POST /me/account-merges：確認帳號合併、換發 session cookie 與 X-Oneshort-Session。
func (m *Module) handleConfirmAccountMerge(c *gin.Context) error {
	var req confirmAccountMergeRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.ConfirmAccountMerge(ctx, principal.From(ctx), ConfirmAccountMergeInput{
		MergeToken: *req.MergeToken,
		UserAgent:  c.Request.UserAgent(),
		IP:         httpx.ClientIP(c.Request, m.trustedProxyHops),
	})
	if err != nil {
		return err
	}
	httpx.SetSessionCookie(c, out.Token, out.CookieMaxAge)
	c.Header(sessionChangedHeader, "changed")
	c.JSON(http.StatusOK, confirmAccountMergeResponse{
		Account:      meAccount{ID: out.AccountID, Kind: string(out.Kind), IsAdmin: out.IsAdmin},
		Character:    toMECharacter(out.Character),
		LoginMethods: loginMethods{PIN: out.HasPIN, Discord: out.HasDiscord},
	})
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

func toMergePreviewResponse(p MergePreview) mergePreviewResponse {
	var exp *time.Time
	if p.ExpiresAt != nil {
		u := p.ExpiresAt.UTC()
		exp = &u
	}
	blockers := make([]mergeBlockerResponse, len(p.Blockers))
	for i, b := range p.Blockers {
		blockers[i] = mergeBlockerResponse(b)
	}
	warnings := append([]string{}, p.Warnings...)
	return mergePreviewResponse{
		MergeToken:    p.MergeToken,
		ExpiresAt:     exp,
		SourceAccount: toMergeAccountResponse(p.SourceAccount),
		TargetAccount: toMergeAccountResponse(p.TargetAccount),
		Blockers:      blockers,
		Warnings:      warnings,
	}
}

func toMergeAccountResponse(a MergeAccountSummary) mergeAccountResponse {
	chars := make([]mergeCharacterResponse, len(a.Characters))
	for i, c := range a.Characters {
		chars[i] = mergeCharacterResponse(c)
	}
	return mergeAccountResponse{
		ID:         a.ID,
		HasPIN:     a.HasPIN,
		HasDiscord: a.HasDiscord,
		Characters: chars,
	}
}
