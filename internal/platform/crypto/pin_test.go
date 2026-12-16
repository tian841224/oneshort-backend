// 用途：PIN 雜湊與驗證的單元測試：正確匹配、錯誤 PIN、錯誤 pepper、超長 pepper 與損毀雜湊。

package crypto_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
)

func TestHashAndVerifyPIN(t *testing.T) {
	hash, err := crypto.HashPIN("1234", "pepper-a")
	require.NoError(t, err)
	require.NotContains(t, hash, "1234")
	require.NotContains(t, hash, "pepper-a")

	ok, err := crypto.VerifyPIN("1234", "pepper-a", hash)
	require.NoError(t, err)
	require.True(t, ok)

	ok, err = crypto.VerifyPIN("1235", "pepper-a", hash)
	require.NoError(t, err)
	require.False(t, ok)

	ok, err = crypto.VerifyPIN("1234", "pepper-b", hash)
	require.NoError(t, err)
	require.False(t, ok)
}

func TestVerifyPIN_DistinguishesLongPeppersPastBcryptLimit(t *testing.T) {
	prefix := strings.Repeat("p", 100)
	hash, err := crypto.HashPIN("123456", prefix+"-a")
	require.NoError(t, err)

	ok, err := crypto.VerifyPIN("123456", prefix+"-a", hash)
	require.NoError(t, err)
	require.True(t, ok)

	ok, err = crypto.VerifyPIN("123456", prefix+"-b", hash)
	require.NoError(t, err)
	require.False(t, ok, "超過 72 bytes 的 pepper 差異仍必須被辨識")
}

func TestVerifyPIN_MalformedHashReturnsError(t *testing.T) {
	ok, err := crypto.VerifyPIN("1234", "pepper", "not-a-bcrypt-hash")
	require.Error(t, err)
	require.False(t, ok)
}
