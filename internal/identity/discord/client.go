// Package discord 實作 Discord OAuth2 授權網址組合、授權碼交換與身分查詢轉接。
//
// 用途：本檔案提供正式的 HTTPClient，負責產生帶 PKCE 的授權網址，並呼叫 Discord API
// 交換 token 與讀取目前使用者（/users/@me）。錯誤與回傳型別不含敏感憑證。
package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultAuthorizeURL = "https://discord.com/oauth2/authorize"
	defaultAPIBaseURL   = "https://discord.com/api/v10"
	defaultHTTPTimeout  = 10 * time.Second
	maxResponseBytes    = 64 << 10
	maxSubjectLen       = 64
)

var (
	// ErrInvalidGrant 表示授權碼、redirect URI 或 PKCE verifier 無效、已過期或已被使用。
	ErrInvalidGrant = errors.New("discord: 授權碼無效或已過期")
	// ErrUnavailable 表示 Discord OAuth 服務暫時無法連線、回應格式異常或伺服器端失敗。
	ErrUnavailable = errors.New("discord: 服務暫時無法使用")
)

// User 是從 Discord `/users/@me` 取得的使用者識別。
type User struct {
	ID string
}

// ClientConfig 設定 Discord OAuth2 客戶端參數。
type ClientConfig struct {
	ClientID     string
	ClientSecret string
	RedirectURL  string
	AuthorizeURL string
	APIBaseURL   string
	HTTPClient   *http.Client
}

// HTTPClient 透過 HTTP 呼叫 Discord OAuth2 與 API。
type HTTPClient struct {
	clientID     string
	clientSecret string
	redirectURL  string
	authorizeURL string
	apiBaseURL   string
	httpClient   *http.Client
}

// NewHTTPClient 建立 Discord OAuth2 客戶端，未指定端點或 HTTP client 時使用預設值。
func NewHTTPClient(cfg ClientConfig) *HTTPClient {
	authURL := cfg.AuthorizeURL
	if authURL == "" {
		authURL = defaultAuthorizeURL
	}
	apiBase := strings.TrimRight(cfg.APIBaseURL, "/")
	if apiBase == "" {
		apiBase = defaultAPIBaseURL
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{
			Timeout: defaultHTTPTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &HTTPClient{
		clientID:     cfg.ClientID,
		clientSecret: cfg.ClientSecret,
		redirectURL:  cfg.RedirectURL,
		authorizeURL: authURL,
		apiBaseURL:   apiBase,
		httpClient:   hc,
	}
}

// AuthorizeURL 組合帶 PKCE（S256）與 state 的 Discord OAuth2 授權網址。
func (c *HTTPClient) AuthorizeURL(state, codeChallenge string) string {
	u, err := url.Parse(c.authorizeURL)
	if err != nil {
		return ""
	}
	q := u.Query()
	q.Set("client_id", c.clientID)
	q.Set("redirect_uri", c.redirectURL)
	q.Set("response_type", "code")
	q.Set("scope", "identify")
	q.Set("state", state)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	u.RawQuery = q.Encode()
	return u.String()
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
}

type userResponse struct {
	ID string `json:"id"`
}

// ExchangeAndIdentify 以授權碼與 PKCE verifier 向 Discord 交換 token，再取得使用者 ID。
func (c *HTTPClient) ExchangeAndIdentify(ctx context.Context, code, codeVerifier string) (User, error) {
	accessToken, err := c.exchangeToken(ctx, code, codeVerifier)
	if err != nil {
		return User{}, err
	}
	return c.fetchCurrentUser(ctx, accessToken)
}

func (c *HTTPClient) exchangeToken(ctx context.Context, code, codeVerifier string) (string, error) {
	form := url.Values{
		"client_id":     {c.clientID},
		"client_secret": {c.clientSecret},
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {c.redirectURL},
		"code_verifier": {codeVerifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiBaseURL+"/oauth2/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("%w: 建立 token 請求失敗", ErrUnavailable)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req) //nolint:gosec // 目標 URL 為系統設定的 Discord API 端點
	if err != nil {
		return "", fmt.Errorf("%w: 送出 token 請求失敗", ErrUnavailable)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return "", fmt.Errorf("%w: 讀取 token 回應失敗", ErrUnavailable)
	}
	if resp.StatusCode == http.StatusBadRequest {
		var oauthErr struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &oauthErr) == nil && (oauthErr.Error == "" || oauthErr.Error == "invalid_grant") {
			return "", ErrInvalidGrant
		}
		return "", fmt.Errorf("%w: token 端點回傳 400（非 invalid_grant）", ErrUnavailable)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: token 回應狀態碼異常 %d", ErrUnavailable, resp.StatusCode)
	}
	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil || tr.AccessToken == "" {
		return "", fmt.Errorf("%w: 解析 token 回應失敗", ErrUnavailable)
	}
	return tr.AccessToken, nil
}

func (c *HTTPClient) fetchCurrentUser(ctx context.Context, accessToken string) (User, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.apiBaseURL+"/users/@me", nil)
	if err != nil {
		return User{}, fmt.Errorf("%w: 建立使用者資訊請求失敗", ErrUnavailable)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req) //nolint:gosec // 目標 URL 為系統設定的 Discord API 端點
	if err != nil {
		return User{}, fmt.Errorf("%w: 送出使用者資訊請求失敗", ErrUnavailable)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return User{}, fmt.Errorf("%w: 讀取使用者資訊回應失敗", ErrUnavailable)
	}
	if resp.StatusCode != http.StatusOK {
		return User{}, fmt.Errorf("%w: 使用者資訊回應狀態碼異常 %d", ErrUnavailable, resp.StatusCode)
	}
	var ur userResponse
	if err := json.Unmarshal(body, &ur); err != nil {
		return User{}, fmt.Errorf("%w: 解析使用者資訊回應失敗", ErrUnavailable)
	}
	if ur.ID == "" || len(ur.ID) > maxSubjectLen {
		return User{}, fmt.Errorf("%w: 使用者 ID 無效", ErrUnavailable)
	}
	return User(ur), nil
}
