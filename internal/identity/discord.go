// 用途：產生 Discord OAuth 授權網址與帶簽章的短效 state cookie。

package identity

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// 訪客開始授權後若已登出或切換身分，callback 不得替新身分決定升級或註冊。
func discordLoginSession(p principal.Principal) uuid.UUID {
	if p.IsGuest() {
		return p.SessionID
	}
	return uuid.Nil
}

// DiscordAuthorizeResult 是產生 Discord 授權網址與短效狀態 cookie 的結果。
type DiscordAuthorizeResult struct {
	AuthorizeURL      string
	StateCookie       string
	StateCookieMaxAge time.Duration
}

// AuthorizeDiscord 產生帶 PKCE 與防重放 state 的 Discord OAuth 授權網址。
func (m *Module) AuthorizeDiscord(ctx context.Context, p principal.Principal, intent DiscordIntent) (DiscordAuthorizeResult, error) {
	if !intent.Valid() {
		return DiscordAuthorizeResult{}, ErrOAuthIntentInvalid
	}
	// 無法建立 session 時不能完成登入，先拒絕，不讓使用者白跑一趟 Discord。綁定沿用目前的 session，不需檢查。
	if intent == DiscordIntentLogin {
		if err := m.sessions.ready(ctx); err != nil {
			return DiscordAuthorizeResult{}, err
		}
	}
	if err := canStartDiscordAuthorize(p, intent); err != nil {
		return DiscordAuthorizeResult{}, err
	}
	if m.discord == nil {
		return DiscordAuthorizeResult{}, ErrDiscordUnavailable
	}
	binding := p.AccountID
	if intent == DiscordIntentLogin {
		binding = discordLoginSession(p)
	}
	state, challenge, cookieVal, err := m.oauthState.issue(m.clock.Now(), intent, binding)
	if err != nil {
		return DiscordAuthorizeResult{}, err
	}
	return DiscordAuthorizeResult{
		AuthorizeURL:      m.discord.AuthorizeURL(state, challenge),
		StateCookie:       cookieVal,
		StateCookieMaxAge: oauthStateTTL,
	}, nil
}
