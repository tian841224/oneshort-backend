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
	"log/slog"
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
	oauthStateRedisTimeout  = 300 * time.Millisecond
	oauthStateSweepInterval = time.Minute
	oauthStateMaxEntries    = 10_000
)

type oauthStatePayload struct {
	State          string `json:"s"`
	Verifier       string `json:"v"`
	Intent         string `json:"i"`
	AccountID      string `json:"a,omitempty"`
	GuestSessionID string `json:"g,omitempty"`
	ExpiresAt      int64  `json:"e"`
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
func (c oauthStateCodec) issue(now time.Time, intent DiscordIntent, binding uuid.UUID) (state, codeChallenge, cookieValue string, err error) {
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
		payload.AccountID = binding.String()
	} else if binding != uuid.Nil {
		payload.GuestSessionID = binding.String()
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
func (c oauthStateCodec) verify(now time.Time, cookieValue, reqState string, expectedIntent DiscordIntent, binding uuid.UUID) (verifier string, expiresAt time.Time, err error) {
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
		if binding == uuid.Nil || payload.AccountID != binding.String() {
			return "", time.Time{}, ErrOAuthStateInvalid
		}
	} else {
		var guestSessionID string
		if binding != uuid.Nil {
			guestSessionID = binding.String()
		}
		if payload.GuestSessionID != guestSessionID {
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
	logger *slog.Logger
	prefix string

	mu        sync.Mutex
	used      map[string]time.Time
	lastSweep time.Time
}

func newOAuthStateGuard(rdb redis.Cmdable, clk clock.Clock, logger *slog.Logger, prefix string) *oauthStateGuard {
	if prefix == "" {
		prefix = defaultOAuthStatePrefix
	}
	return &oauthStateGuard{
		redis:  rdb,
		clock:  clk,
		logger: logger,
		prefix: prefix,
		used:   make(map[string]time.Time),
	}
}

// consume 標記 state 已使用；已被消費過時回傳 false，防止重複利用同一份 state 與 cookie。
// 有 Redis 且可用時直接以 SetNX 記錄，不重複寫入本機 map；Redis 出錯時記警訊並退回本機防重放表。
func (g *oauthStateGuard) consume(ctx context.Context, state string, expiresAt time.Time) bool {
	now := g.clock.Now()
	ttl := expiresAt.Sub(now)
	if ttl <= 0 {
		return false
	}
	key := hex.EncodeToString(crypto.HashToken(state))
	if g.redis != nil {
		rctx, cancel := context.WithTimeout(ctx, oauthStateRedisTimeout)
		ok, err := g.redis.SetNX(rctx, g.prefix+key, "1", ttl).Result()
		cancel()
		if err == nil {
			if !ok {
				return false
			}
			// 檢查降級期間是否已在本機消費過同一 key
			if g.seenLocal(key, now) {
				return false
			}
			return true
		}
		if g.logger != nil {
			g.logger.WarnContext(ctx, "OAuth state 防重放寫入 Redis 失敗，改用本機記憶體", slog.Any("error", err))
		}
	}
	return g.consumeLocal(key, now, expiresAt)
}

func (g *oauthStateGuard) seenLocal(key string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	exp, exists := g.used[key]
	if !exists {
		return false
	}
	if !now.Before(exp) {
		delete(g.used, key)
		return false
	}
	return true
}

func (g *oauthStateGuard) consumeLocal(key string, now, expiresAt time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.sweepLocked(now, false)
	if exp, exists := g.used[key]; exists && now.Before(exp) {
		return false
	}
	if len(g.used) >= oauthStateMaxEntries {
		g.sweepLocked(now, true)
		for k := range g.used {
			if len(g.used) < oauthStateMaxEntries {
				break
			}
			delete(g.used, k)
		}
	}
	g.used[key] = expiresAt
	return true
}

func (g *oauthStateGuard) sweepLocked(now time.Time, force bool) {
	if !force && !g.lastSweep.IsZero() && now.Sub(g.lastSweep) < oauthStateSweepInterval {
		return
	}
	g.lastSweep = now
	for k, exp := range g.used {
		if !now.Before(exp) {
			delete(g.used, k)
		}
	}
}
