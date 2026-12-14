// 用途：驗證 platform/crypto 的公會密碼雜湊與比對，確保長 UTF-8 密碼不受 bcrypt 72 位元組截斷影響。

package crypto_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
)

func TestHashAndVerifyPassword(t *testing.T) {
	hash, err := crypto.HashPassword("guild-pass-123")
	require.NoError(t, err)
	require.NotEmpty(t, hash)

	ok, err := crypto.VerifyPassword("guild-pass-123", hash)
	require.NoError(t, err)
	require.True(t, ok)

	ok, err = crypto.VerifyPassword("wrong-password", hash)
	require.NoError(t, err)
	require.False(t, ok)

	_, err = crypto.VerifyPassword("guild-pass-123", "not-a-valid-hash")
	require.Error(t, err)
}

func TestHashPassword_LongMultibyteDoesNotTruncateAt72Bytes(t *testing.T) {
	// 19 個 4-byte emoji（76 bytes）+ 1 個不同尾字 emoji（總計 20 字元、80 bytes），
	// 若直接送 bcrypt 會在第 72 byte 截斷而無法區分。
	prefix := strings.Repeat("🔥", 19)
	p1 := prefix + "⭐"
	p2 := prefix + "🌙"

	hash, err := crypto.HashPassword(p1)
	require.NoError(t, err)

	ok, err := crypto.VerifyPassword(p1, hash)
	require.NoError(t, err)
	require.True(t, ok)

	ok, err = crypto.VerifyPassword(p2, hash)
	require.NoError(t, err)
	require.False(t, ok)
}
