// 用途：使用 bcrypt 雜湊及驗證一般密碼（例如公會加入密碼），並明確拒絕超過 72 位元組上限的密碼以避免比對截斷。

package crypto

import (
	"errors"
	"fmt"

	"golang.org/x/crypto/bcrypt"
)

const maxBcryptPasswordBytes = 72

// HashPassword 雜湊密碼並回傳可直接存進資料庫的 bcrypt 字串；超過 bcrypt 72 位元組上限時回傳錯誤。
func HashPassword(password string) (string, error) {
	sum, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("crypto: 計算密碼雜湊失敗: %w", err)
	}
	return string(sum), nil
}

// VerifyPassword 比對密碼與 bcrypt 雜湊。密碼不符或超過 72 位元組回傳 (false, nil)；雜湊格式損毀時回傳錯誤。
func VerifyPassword(password, encodedHash string) (bool, error) {
	if len(password) > maxBcryptPasswordBytes {
		return false, nil
	}
	err := bcrypt.CompareHashAndPassword([]byte(encodedHash), []byte(password))
	if errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("crypto: 驗證密碼失敗: %w", err)
	}
	return true, nil
}
