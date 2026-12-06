// 用途：手寫的 Discord OAuth 測試替身，用於整合測試與 HTTP 端到端測試，
// 不對真實 Discord API 送出網路請求。

package discord

import (
	"context"
	"net/url"
	"sync"
)

// FakeCall 記錄一次授權碼交換呼叫的參數。
type FakeCall struct {
	Code         string
	CodeVerifier string
}

// Fake 是執行緒安全的 Discord OAuth 測試替身，可依授權碼設定回傳的使用者或錯誤。
type Fake struct {
	mu          sync.Mutex
	RedirectURL string
	users       map[string]User
	errs        map[string]error
	verifiers   map[string]string
	calls       []FakeCall
}

// NewFake 建立空的 Discord 測試替身。
func NewFake(redirectURL string) *Fake {
	return &Fake{
		RedirectURL: redirectURL,
		users:       make(map[string]User),
		errs:        make(map[string]error),
		verifiers:   make(map[string]string),
	}
}

// SetUser 設定指定授權碼成功交換後回傳的 Discord 使用者。
func (f *Fake) SetUser(code string, user User) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.errs, code)
	f.users[code] = user
}

// SetError 設定指定授權碼交換時要回傳的錯誤。
func (f *Fake) SetError(code string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.users, code)
	f.errs[code] = err
}

// RequireVerifier 要求指定授權碼必須帶上預期的 PKCE code_verifier，否則回傳 ErrInvalidGrant。
func (f *Fake) RequireVerifier(code, verifier string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.verifiers[code] = verifier
}

// Calls 回傳至今收到的授權碼交換呼叫紀錄副本。
func (f *Fake) Calls() []FakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]FakeCall, len(f.calls))
	copy(out, f.calls)
	return out
}

// AuthorizeURL 組合測試用的 Discord 授權網址。
func (f *Fake) AuthorizeURL(state, codeChallenge string) string {
	u := &url.URL{Scheme: "https", Host: "discord.example", Path: "/oauth2/authorize"}
	q := u.Query()
	q.Set("redirect_uri", f.RedirectURL)
	q.Set("response_type", "code")
	q.Set("scope", "identify")
	q.Set("state", state)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	u.RawQuery = q.Encode()
	return u.String()
}

// ExchangeAndIdentify 依測試替身設定回傳對應使用者或錯誤。
func (f *Fake) ExchangeAndIdentify(_ context.Context, code, codeVerifier string) (User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, FakeCall{Code: code, CodeVerifier: codeVerifier})
	if wantVerifier, ok := f.verifiers[code]; ok && wantVerifier != codeVerifier {
		return User{}, ErrInvalidGrant
	}
	if err, ok := f.errs[code]; ok {
		return User{}, err
	}
	if u, ok := f.users[code]; ok {
		return u, nil
	}
	return User{}, ErrInvalidGrant
}
