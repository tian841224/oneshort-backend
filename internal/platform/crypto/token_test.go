// 用途：token 產生與雜湊的單元測試：長度、編碼、雜湊一致，且每次產生的 token 都不同；
// 以及格式檢查只接受 NewToken 產生的格式。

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

func TestValidToken(t *testing.T) {
	token, _, err := crypto.NewToken()
	require.NoError(t, err)
	require.True(t, crypto.ValidToken(token))

	for name, s := range map[string]string{
		"empty":            "",
		"too short":        token[:42],
		"too long":         token + "A",
		"standard base64":  base64.StdEncoding.EncodeToString(make([]byte, 32)),
		"invalid char":     "+" + token[1:],
		"padding":          token[:42] + "=",
		"wrong byte count": base64.RawURLEncoding.EncodeToString(make([]byte, 31)),
	} {
		t.Run(name, func(t *testing.T) {
			require.False(t, crypto.ValidToken(s))
		})
	}
}
