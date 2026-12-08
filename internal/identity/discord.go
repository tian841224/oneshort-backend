// 用途：產生 Discord OAuth 授權網址與帶簽章的短效 state cookie。

package identity

import (
	"context"
	"time"

	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// DiscordAuthorizeResult 是產生 Discord 授權網址與短效狀態 cookie 的結果。
type DiscordAuthorizeResult struct {
	AuthorizeURL      string
	StateCookie       string
	StateCookieMaxAge time.Duration
}

// AuthorizeDiscord 產生帶 PKCE 與防重放 state 的 Discord OAuth 授權網址。
func (m *Module) AuthorizeDiscord(_ context.Context, p principal.Principal, intent DiscordIntent) (DiscordAuthorizeResult, error) {
	if !intent.Valid() {
		return DiscordAuthorizeResult{}, ErrOAuthIntentInvalid
	}
	if err := canStartDiscordAuthorize(p, intent); err != nil {
		return DiscordAuthorizeResult{}, err
	}
	if m.discord == nil {
		return DiscordAuthorizeResult{}, ErrDiscordUnavailable
	}
	state, challenge, cookieVal, err := m.oauthState.issue(m.clock.Now(), intent, p.AccountID)
	if err != nil {
		return DiscordAuthorizeResult{}, err
	}
	return DiscordAuthorizeResult{
		AuthorizeURL:      m.discord.AuthorizeURL(state, challenge),
		StateCookie:       cookieVal,
		StateCookieMaxAge: oauthStateTTL,
	}, nil
}
