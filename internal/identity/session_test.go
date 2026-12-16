// 用途：session 解析與登出遇到格式不合的 token 時不查資料庫的單元測試。
// 模組接上連不上的資料庫：格式不合的 token 照常回匿名、登出不回錯誤；
// 格式正確的 token 則會因為查資料庫而失敗，證明前者真的沒有碰資料庫。

package identity_test

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// noBroadcast 收到撤銷或帳號快取失效廣播時，直接讓測試失敗。
type noBroadcast struct{ t *testing.T }

func (b noBroadcast) PublishSessionRevoked(context.Context, uuid.UUID) error {
	b.t.Error("空字串或格式錯誤的 token 不應觸發撤銷廣播")
	return nil
}

func (b noBroadcast) PublishAccountSessionsInvalidated(context.Context, uuid.UUID) error {
	b.t.Error("空字串或格式錯誤的 token 不應觸發帳號快取失效廣播")
	return nil
}

// unreachableModule 回傳接上連不上資料庫的 identity 模組；連線池不會在建立時連線。
func unreachableModule(t *testing.T) *identity.Module {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), "postgres://nobody@127.0.0.1:1/none?connect_timeout=1")
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return identity.New(identity.Deps{
		Pool: pool, Tx: db.NewRunner(pool, db.Hooks{}), Clock: testkit.NewClock(),
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sessions: noBroadcast{t: t},
	})
}

func TestMalformedToken_SkipsDatabase(t *testing.T) {
	m := unreachableModule(t)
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

	t.Run("well-formed token reaches the database", func(t *testing.T) {
		_, err := m.Resolve(t.Context(), valid)
		require.Error(t, err, "對照組：格式正確時會查資料庫，連不上就回錯誤")
	})
}
