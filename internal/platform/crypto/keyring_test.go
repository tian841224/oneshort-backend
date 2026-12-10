// 用途：AEAD keyring 的單元測試：加解密往返、金鑰輪替、AAD 綁定與格式錯誤。

package crypto_test

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
)

// key32 回傳以 b 重複 32 次的 base64 金鑰（AES-256）。
func key32(b byte) string {
	return base64.StdEncoding.EncodeToString([]byte(strings.Repeat(string([]byte{b}), 32)))
}

func TestParseKeyring_Invalid(t *testing.T) {
	short := base64.StdEncoding.EncodeToString([]byte("short"))
	cases := map[string]string{
		"空字串":       "",
		"缺少冒號":      "k1" + key32('a'),
		"金鑰 ID 為空":  ":" + key32('a'),
		"不是 base64": "k1:!!!",
		"長度不是 32":   "k1:" + short,
		"金鑰 ID 重複":  "k1:" + key32('a') + ",k1:" + key32('b'),
		"金鑰 ID 過長":  strings.Repeat("x", 256) + ":" + key32('a'),
	}
	for name, spec := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := crypto.ParseKeyring(spec)
			require.Error(t, err)
		})
	}
}

func TestKeyring_RoundTrip(t *testing.T) {
	kr, err := crypto.ParseKeyring("k1:" + key32('a'))
	require.NoError(t, err)

	blob, err := kr.Encrypt([]byte("1234"), []byte("party-1"))
	require.NoError(t, err)
	require.NotContains(t, string(blob), "1234")

	got, err := kr.Decrypt(blob, []byte("party-1"))
	require.NoError(t, err)
	require.Equal(t, []byte("1234"), got)
}

func TestKeyring_EncryptIsRandomized(t *testing.T) {
	kr, err := crypto.ParseKeyring("k1:" + key32('a'))
	require.NoError(t, err)
	a, err := kr.Encrypt([]byte("1234"), nil)
	require.NoError(t, err)
	b, err := kr.Encrypt([]byte("1234"), nil)
	require.NoError(t, err)
	require.NotEqual(t, a, b)
}

func TestKeyring_DecryptRejectsWrongAAD(t *testing.T) {
	kr, err := crypto.ParseKeyring("k1:" + key32('a'))
	require.NoError(t, err)
	blob, err := kr.Encrypt([]byte("1234"), []byte("party-1"))
	require.NoError(t, err)

	_, err = kr.Decrypt(blob, []byte("party-2"))
	require.Error(t, err)
}

func TestKeyring_DecryptRejectsTamperedAndMalformed(t *testing.T) {
	kr, err := crypto.ParseKeyring("k1:" + key32('a'))
	require.NoError(t, err)
	blob, err := kr.Encrypt([]byte("1234"), nil)
	require.NoError(t, err)

	tampered := append([]byte(nil), blob...)
	tampered[len(tampered)-1] ^= 0xff
	_, err = kr.Decrypt(tampered, nil)
	require.Error(t, err)

	for name, bad := range map[string][]byte{"空": nil, "只有長度": {2}, "ID 長度超出": {200, 'a'}, "太短": {1, 'k', 1, 2, 3}} {
		_, err = kr.Decrypt(bad, nil)
		require.Errorf(t, err, "%s", name)
	}
}

func TestKeyring_Rotation(t *testing.T) {
	old, err := crypto.ParseKeyring("k1:" + key32('a'))
	require.NoError(t, err)
	oldBlob, err := old.Encrypt([]byte("1234"), nil)
	require.NoError(t, err)

	// 輪替後第一把（k2）用於加密，舊的 k1 仍可解密。
	rotated, err := crypto.ParseKeyring("k2:" + key32('b') + ",k1:" + key32('a'))
	require.NoError(t, err)
	got, err := rotated.Decrypt(oldBlob, nil)
	require.NoError(t, err)
	require.Equal(t, []byte("1234"), got)

	newBlob, err := rotated.Encrypt([]byte("5678"), nil)
	require.NoError(t, err)
	// 只有舊金鑰的 keyring 解不開用 k2 加密的資料。
	_, err = old.Decrypt(newBlob, nil)
	require.Error(t, err)
}
