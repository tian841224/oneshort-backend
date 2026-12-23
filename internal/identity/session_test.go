// 用途：驗證格式不合的 token 不查 Redis，以及連不上 Redis 時回報暫時無法驗證，而不是當成未登入。

package identity_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// noBroadcast 收到撤銷廣播時，直接讓測試失敗。
type noBroadcast struct{ t *testing.T }

func (b noBroadcast) PublishSessionRevoked(context.Context, uuid.UUID) error {
	b.t.Error("沒有撤銷任何 session 時不應廣播")
	return nil
}

func TestMalformedToken_SkipsRedis(t *testing.T) {
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 100 * time.Millisecond, MaxRetries: -1})
	t.Cleanup(func() { _ = rdb.Close() })
	m := identity.New(identity.Deps{
		Redis: rdb, Clock: testkit.NewClock(), Sessions: noBroadcast{t: t},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	valid, _, err := crypto.NewToken()
	require.NoError(t, err)

	for name, token := range map[string]string{
		"empty token":   "",
		"short":         "not-a-real-token",
		"too long":      valid + "A",
		"invalid chars": "+" + valid[1:],
	} {
		t.Run(name, func(t *testing.T) {
			p, err := m.Resolve(t.Context(), token)
			require.NoError(t, err)
			require.True(t, p.IsAnonymous())
			require.NoError(t, m.Logout(t.Context(), token), "空字串或格式錯誤的 token 登出應直接成功")
		})
	}

	t.Run("格式正確時連不上 Redis 要回報可重試的錯誤", func(t *testing.T) {
		_, err := m.Resolve(t.Context(), valid)
		testkit.RequireCode(t, err, "SYSTEM_SESSION_VERIFYING")
		testkit.RequireCode(t, m.Logout(t.Context(), valid), "SYSTEM_SESSION_VERIFYING")
	})
}
