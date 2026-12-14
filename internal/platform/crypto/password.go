// 用途：使用 SHA-256 與 bcrypt 雜湊及驗證一般密碼（例如公會加入密碼）。
// 先以 SHA-256 轉成固定 43-byte ASCII 字串，避免多字元密碼超過 bcrypt 72-byte 上限被截斷。

package crypto

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"

	"golang.org/x/crypto/bcrypt"
)

func passwordDigest(password string) []byte {
	sum := sha256.Sum256([]byte(password))
	return []byte(base64.RawURLEncoding.EncodeToString(sum[:]))
}

// HashPassword 雜湊密碼並回傳可直接存進資料庫的 bcrypt 字串。
func HashPassword(password string) (string, error) {
	sum, err := bcrypt.GenerateFromPassword(passwordDigest(password), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("crypto: 計算密碼雜湊失敗: %w", err)
	}
	return string(sum), nil
}

// VerifyPassword 比對密碼與 bcrypt 雜湊。密碼不符回傳 (false, nil)；雜湊格式損毀時回傳錯誤。
func VerifyPassword(password, encodedHash string) (bool, error) {
	err := bcrypt.CompareHashAndPassword([]byte(encodedHash), passwordDigest(password))
	if errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("crypto: 驗證密碼失敗: %w", err)
	}
	return true, nil
}
