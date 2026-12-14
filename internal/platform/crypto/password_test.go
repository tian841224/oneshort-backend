// 用途：驗證 platform/crypto 的一般密碼 bcrypt 雜湊與比對，包含 72 位元組邊界與超長拒絕。

package crypto_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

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

func TestHashPassword_EnforcesBcrypt72ByteLimit(t *testing.T) {
	// 20 個中文字（60 bytes）與 18 個 4-byte emoji（72 bytes）應可正常雜湊並區分差異。
	cjk20 := strings.Repeat("密", 19) + "碼"
	cjkOther := strings.Repeat("密", 19) + "號"
	emoji18 := strings.Repeat("🔥", 17) + "🌟"
	emojiOther := strings.Repeat("🔥", 17) + "🌙"
	require.Len(t, emoji18, 72)
	require.Len(t, emojiOther, 72)

	for _, tc := range []struct {
		pass  string
		other string
	}{
		{pass: cjk20, other: cjkOther},
		{pass: emoji18, other: emojiOther},
	} {
		hash, err := crypto.HashPassword(tc.pass)
		require.NoError(t, err)

		ok, err := crypto.VerifyPassword(tc.pass, hash)
		require.NoError(t, err)
		require.True(t, ok)

		ok, err = crypto.VerifyPassword(tc.other, hash)
		require.NoError(t, err)
		require.False(t, ok)
	}

	// 超過 72 位元組（19 個 4-byte emoji = 76 bytes）必須由 HashPassword 拒絕，VerifyPassword 亦應安全回傳 false。
	over72 := strings.Repeat("🔥", 19)
	_, err := crypto.HashPassword(over72)
	require.ErrorIs(t, err, bcrypt.ErrPasswordTooLong)

	validHash, err := crypto.HashPassword(emoji18)
	require.NoError(t, err)
	ok, err := crypto.VerifyPassword(over72, validHash)
	require.NoError(t, err)
	require.False(t, ok)

	// 即使前 72 位元組完全相同，超過 72 位元組仍不得通過驗證（避免 bcrypt.CompareHashAndPassword 靜默截斷）。
	samePrefixOver72 := emoji18 + "🔥"
	ok, err = crypto.VerifyPassword(samePrefixOver72, validHash)
	require.NoError(t, err)
	require.False(t, ok)
}
