// 用途：discord.HTTPClient 的單元測試，以 httptest.Server 驗證授權網址參數、
// token 交換、讀取 /users/@me 與錯誤處理（錯誤訊息不得洩漏憑證）。

package discord_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity/discord"
)

func TestHTTPClient_AuthorizeURL(t *testing.T) {
	c := discord.NewHTTPClient(discord.ClientConfig{
		ClientID:     "cid-123",
		ClientSecret: "secret-abc",
		RedirectURL:  "https://oneshort.tian1224.com/auth/discord/callback",
	})

	raw := c.AuthorizeURL("state-xyz", "challenge-123")
	u, err := url.Parse(raw)
	require.NoError(t, err)
	require.Equal(t, "discord.com", u.Host)
	require.Equal(t, "/oauth2/authorize", u.Path)
	q := u.Query()
	require.Equal(t, "cid-123", q.Get("client_id"))
	require.Equal(t, "https://oneshort.tian1224.com/auth/discord/callback", q.Get("redirect_uri"))
	require.Equal(t, "code", q.Get("response_type"))
	require.Equal(t, "identify", q.Get("scope"))
	require.Equal(t, "state-xyz", q.Get("state"))
	require.Equal(t, "challenge-123", q.Get("code_challenge"))
	require.Equal(t, "S256", q.Get("code_challenge_method"))
	require.NotContains(t, raw, "secret-abc")
}

func TestHTTPClient_ExchangeAndIdentify_Success(t *testing.T) {
	var gotForm url.Values
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/token":
			require.Equal(t, http.MethodPost, r.Method)
			require.NoError(t, r.ParseForm())
			gotForm = r.PostForm
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"discord-access-tok"}`))
		case "/users/@me":
			require.Equal(t, http.MethodGet, r.Method)
			gotAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"123456789012345678"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := discord.NewHTTPClient(discord.ClientConfig{
		ClientID:     "cid-123",
		ClientSecret: "secret-abc",
		RedirectURL:  "https://oneshort.tian1224.com/auth/discord/callback",
		APIBaseURL:   srv.URL,
	})

	u, err := c.ExchangeAndIdentify(t.Context(), "auth-code", "pkce-verifier")
	require.NoError(t, err)
	require.Equal(t, "123456789012345678", u.ID)
	require.Equal(t, "cid-123", gotForm.Get("client_id"))
	require.Equal(t, "secret-abc", gotForm.Get("client_secret"))
	require.Equal(t, "authorization_code", gotForm.Get("grant_type"))
	require.Equal(t, "auth-code", gotForm.Get("code"))
	require.Equal(t, "https://oneshort.tian1224.com/auth/discord/callback", gotForm.Get("redirect_uri"))
	require.Equal(t, "pkce-verifier", gotForm.Get("code_verifier"))
	require.Equal(t, "Bearer discord-access-tok", gotAuth)
}

func TestHTTPClient_ExchangeAndIdentify_ErrorsAndNoSecretLeak(t *testing.T) {
	cases := map[string]struct {
		handler http.HandlerFunc
		wantErr error
	}{
		"invalid grant 400": {
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			},
			wantErr: discord.ErrInvalidGrant,
		},
		"invalid client 400": {
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
			},
			wantErr: discord.ErrUnavailable,
		},
		"token redirect blocked": {
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", "https://evil.example/steal")
				w.WriteHeader(http.StatusFound)
			},
			wantErr: discord.ErrUnavailable,
		},
		"token server 500": {
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			},
			wantErr: discord.ErrUnavailable,
		},
		"token malformed json": {
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`not-json`))
			},
			wantErr: discord.ErrUnavailable,
		},
		"user endpoint 502": {
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/oauth2/token" {
					_, _ = w.Write([]byte(`{"access_token":"secret-access-token"}`))
					return
				}
				w.WriteHeader(http.StatusBadGateway)
			},
			wantErr: discord.ErrUnavailable,
		},
		"empty user id": {
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/oauth2/token" {
					_, _ = w.Write([]byte(`{"access_token":"secret-access-token"}`))
					return
				}
				_, _ = w.Write([]byte(`{"id":""}`))
			},
			wantErr: discord.ErrUnavailable,
		},
		"too long user id": {
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/oauth2/token" {
					_, _ = w.Write([]byte(`{"access_token":"secret-access-token"}`))
					return
				}
				_, _ = w.Write([]byte(`{"id":"` + strings.Repeat("1", 65) + `"}`))
			},
			wantErr: discord.ErrUnavailable,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()

			c := discord.NewHTTPClient(discord.ClientConfig{
				ClientID:     "cid-123",
				ClientSecret: "super-secret-xyz",
				RedirectURL:  "https://oneshort.tian1224.com/auth/discord/callback",
				APIBaseURL:   srv.URL,
			})

			_, err := c.ExchangeAndIdentify(t.Context(), "auth-code", "pkce-verifier")
			require.ErrorIs(t, err, tc.wantErr)
			require.NotContains(t, err.Error(), "super-secret-xyz")
			require.NotContains(t, err.Error(), "secret-access-token")
		})
	}
}
