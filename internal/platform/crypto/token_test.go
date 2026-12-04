// 用途：token 產生與雜湊的單元測試：長度、編碼、雜湊一致，且每次產生的 token 都不同。

package crypto_test

import (
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
)

func TestNewToken(t *testing.T) {
	seen := map[string]bool{}
	for range 100 {
		token, hash, err := crypto.NewToken()
		require.NoError(t, err)

		raw, err := base64.RawURLEncoding.DecodeString(token)
		require.NoError(t, err, "token 是 base64url（無填充）")
		require.Len(t, raw, 32)
		require.Len(t, hash, 32)
		require.Equal(t, crypto.HashToken(token), hash)
		require.False(t, seen[token], "token 不能重複")
		seen[token] = true
	}
}
