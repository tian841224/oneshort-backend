// 用途：Discord OAuth 流程的 state 與 PKCE 編碼、HMAC 簽章驗證與一次性消費防重放。
// state／verifier／intent／發起帳號與期限以簽章包進短效 HttpOnly cookie，不佔用資料庫；
// 消費紀錄優先寫進 Redis（PX TTL 自動過期），Redis 不可用時退回單機記憶體。

package identity

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
)

const (
	oauthStateTTL           = 5 * time.Minute
	defaultOAuthStatePrefix = "oauth_state_used:"
	oauthStateHMACPurpose   = "oneshort:discord-oauth-state:v1"
)

type oauthStatePayload struct {
	State     string `json:"s"`
	Verifier  string `json:"v"`
	Intent    string `json:"i"`
	AccountID string `json:"a,omitempty"`
	ExpiresAt int64  `json:"e"`
}

type oauthStateCodec struct {
	hmacKey []byte
}

func newOAuthStateCodec(secret string) oauthStateCodec {
	if secret == "" {
		return oauthStateCodec{}
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(oauthStateHMACPurpose))
	return oauthStateCodec{hmacKey: mac.Sum(nil)}
}

// issue 產生隨機 state 與 PKCE verifier，並簽章編碼為可存於 HttpOnly cookie 的值。
func (c oauthStateCodec) issue(now time.Time, intent DiscordIntent, accountID uuid.UUID) (state, codeChallenge, cookieValue string, err error) {
	if len(c.hmacKey) == 0 {
		return "", "", "", ErrDiscordUnavailable
	}
	state, _, err = crypto.NewToken()
	if err != nil {
		return "", "", "", err
	}
	verifier, verifierHash, err := crypto.NewToken()
	if err != nil {
		return "", "", "", err
	}
	codeChallenge = base64.RawURLEncoding.EncodeToString(verifierHash)

	payload := oauthStatePayload{
		State:     state,
		Verifier:  verifier,
		Intent:    string(intent),
		ExpiresAt: now.Add(oauthStateTTL).Unix(),
	}
	if intent == DiscordIntentLink {
		payload.AccountID = accountID.String()
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", "", "", err
	}
	encoded := base64.RawURLEncoding.EncodeToString(raw)
	sig := c.sign(encoded)
	return state, codeChallenge, encoded + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// verify 驗證 OAuth state cookie 的簽章、期限、state 比對、intent 與綁定發起者身分。
func (c oauthStateCodec) verify(now time.Time, cookieValue, reqState string, expectedIntent DiscordIntent, callerAccountID uuid.UUID) (verifier string, expiresAt time.Time, err error) {
	if len(c.hmacKey) == 0 || cookieValue == "" || reqState == "" {
		return "", time.Time{}, ErrOAuthStateInvalid
	}
	dot := strings.IndexByte(cookieValue, '.')
	if dot <= 0 || dot >= len(cookieValue)-1 {
		return "", time.Time{}, ErrOAuthStateInvalid
	}
	encoded := cookieValue[:dot]
	sigEncoded := cookieValue[dot+1:]
	sig, err := base64.RawURLEncoding.DecodeString(sigEncoded)
	if err != nil || !hmac.Equal(sig, c.sign(encoded)) {
		return "", time.Time{}, ErrOAuthStateInvalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", time.Time{}, ErrOAuthStateInvalid
	}
	var payload oauthStatePayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", time.Time{}, ErrOAuthStateInvalid
	}
	exp := time.Unix(payload.ExpiresAt, 0)
	if !now.Before(exp) {
		return "", time.Time{}, ErrOAuthStateInvalid
	}
	if subtle.ConstantTimeCompare([]byte(payload.State), []byte(reqState)) != 1 {
		return "", time.Time{}, ErrOAuthStateInvalid
	}
	if payload.Intent != string(expectedIntent) || payload.Verifier == "" {
		return "", time.Time{}, ErrOAuthStateInvalid
	}
	if expectedIntent == DiscordIntentLink {
		if callerAccountID == uuid.Nil || payload.AccountID != callerAccountID.String() {
			return "", time.Time{}, ErrOAuthStateInvalid
		}
	}
	return payload.Verifier, exp, nil
}

func (c oauthStateCodec) sign(encoded string) []byte {
	mac := hmac.New(sha256.New, c.hmacKey)
	_, _ = mac.Write([]byte(encoded))
	return mac.Sum(nil)
}

// oauthStateGuard 防止同一個已驗證的 OAuth state 在有效期內被重放使用。
type oauthStateGuard struct {
	redis  redis.Cmdable
	clock  clock.Clock
	prefix string

	mu   sync.Mutex
	used map[string]time.Time
}

func newOAuthStateGuard(rdb redis.Cmdable, clk clock.Clock, prefix string) *oauthStateGuard {
	if prefix == "" {
		prefix = defaultOAuthStatePrefix
	}
	return &oauthStateGuard{
		redis:  rdb,
		clock:  clk,
		prefix: prefix,
		used:   make(map[string]time.Time),
	}
}

// consume 標記 state 已使用；已被消費過時回傳 false，防止重複利用同一份 state 與 cookie。
func (g *oauthStateGuard) consume(ctx context.Context, state string, expiresAt time.Time) bool {
	now := g.clock.Now()
	ttl := expiresAt.Sub(now)
	if ttl <= 0 {
		return false
	}
	key := hex.EncodeToString(crypto.HashToken(state))
	if !g.consumeLocal(key, now, expiresAt) {
		return false
	}
	if g.redis != nil {
		ok, err := g.redis.SetNX(ctx, g.prefix+key, "1", ttl).Result()
		if err == nil && !ok {
			return false
		}
	}
	return true
}

func (g *oauthStateGuard) consumeLocal(key string, now, expiresAt time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for k, exp := range g.used {
		if !now.Before(exp) {
			delete(g.used, k)
		}
	}
	if exp, exists := g.used[key]; exists && now.Before(exp) {
		return false
	}
	g.used[key] = expiresAt
	return true
}
