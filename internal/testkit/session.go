// 用途：讓測試直接讀寫 Redis 內的登入 session，模擬指定期限、由其他實例撤銷，以及切換目前角色。
// key 與欄位在這裡另外寫一份，正式格式若改變，使用這些函式的測試會失敗。

package testkit

import (
	"encoding/hex"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

func sessionKey(id uuid.UUID) string { return "identity:session:" + id.String() }

func accountSessionsKey(id uuid.UUID) string { return "identity:account-sessions:" + id.String() }

// Session 是 InsertSession 要建立的 session。
type Session struct {
	AccountID   uuid.UUID
	Kind        principal.Kind
	CharacterID uuid.UUID
	CreatedAt   time.Time
	ExpiresAt   time.Time
	// AbsoluteExpiresAt 是會員的絕對上限，零值代表沒有。
	AbsoluteExpiresAt time.Time
}

// InsertSession 直接寫入指定期限的 session，回傳 token 與登入身分。
func InsertSession(t testing.TB, rdb redis.Cmdable, s Session) (string, principal.Principal) {
	t.Helper()
	token, hash, err := crypto.NewToken()
	require.NoError(t, err)
	p := principal.Principal{AccountID: s.AccountID, Kind: s.Kind, CharacterID: s.CharacterID}
	// session ID 取自雜湊的前 16 位元組，再標上 UUID 版本 8。
	copy(p.SessionID[:], hash)
	p.SessionID[6] = p.SessionID[6]&0x0f | 0x80
	p.SessionID[8] = p.SessionID[8]&0x3f | 0x80
	character, absolute := "", ""
	if s.CharacterID != uuid.Nil {
		character = s.CharacterID.String()
	}
	if !s.AbsoluteExpiresAt.IsZero() {
		absolute = strconv.FormatInt(s.AbsoluteExpiresAt.UnixMicro(), 10)
	}
	created := strconv.FormatInt(s.CreatedAt.UnixMicro(), 10)
	ctx := t.Context()
	require.NoError(t, rdb.HSet(ctx, sessionKey(p.SessionID),
		"hash", hex.EncodeToString(hash), "account", s.AccountID.String(), "kind", string(s.Kind),
		"character", character, "character_at", created, "created", created, "seen", created,
		"abs", absolute, "user_agent", "", "ip", "").Err())
	require.NoError(t, rdb.ZAdd(ctx, accountSessionsKey(s.AccountID),
		redis.Z{Score: float64(s.ExpiresAt.UnixMicro()), Member: p.SessionID.String()}).Err())
	// 假時鐘與 Redis 的時間無關，只要測試期間不消失。
	require.NoError(t, rdb.Expire(ctx, sessionKey(p.SessionID), time.Hour).Err())
	require.NoError(t, rdb.Expire(ctx, accountSessionsKey(s.AccountID), time.Hour).Err())
	return token, p
}

// RevokeSession 撤銷 p 的 session，不發出通知。
func RevokeSession(t testing.TB, rdb redis.Cmdable, p principal.Principal) {
	t.Helper()
	n, err := rdb.ZRem(t.Context(), accountSessionsKey(p.AccountID), p.SessionID.String()).Result()
	require.NoError(t, err)
	require.Equal(t, int64(1), n, "session 不存在")
}

// SetSessionCharacter 直接改寫 p 的目前角色，零值代表沒有角色。
func SetSessionCharacter(t testing.TB, rdb redis.Cmdable, p principal.Principal, characterID uuid.UUID) {
	t.Helper()
	value := ""
	if characterID != uuid.Nil {
		value = characterID.String()
	}
	require.NotEmpty(t, SessionFields(t, rdb, p.SessionID), "session 不存在")
	require.NoError(t, rdb.HSet(t.Context(), sessionKey(p.SessionID), "character", value).Err())
}

// SessionFields 回傳 session 保存的欄位，不存在時為空。
func SessionFields(t testing.TB, rdb redis.Cmdable, sessionID uuid.UUID) map[string]string {
	t.Helper()
	fields, err := rdb.HGetAll(t.Context(), sessionKey(sessionID)).Result()
	require.NoError(t, err)
	return fields
}

// AccountSessions 回傳帳號尚未撤銷的 session 與到期時間。
func AccountSessions(t testing.TB, rdb redis.Cmdable, accountID uuid.UUID) map[uuid.UUID]time.Time {
	t.Helper()
	members, err := rdb.ZRangeWithScores(t.Context(), accountSessionsKey(accountID), 0, -1).Result()
	require.NoError(t, err)
	sessions := make(map[uuid.UUID]time.Time, len(members))
	for _, m := range members {
		id, err := uuid.Parse(m.Member.(string))
		require.NoError(t, err)
		sessions[id] = time.UnixMicro(int64(m.Score)).UTC()
	}
	return sessions
}
