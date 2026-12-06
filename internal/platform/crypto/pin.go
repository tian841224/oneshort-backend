// 用途：使用 HMAC-SHA256(pepper, pin) 與 bcrypt 雜湊及驗證快速登入 PIN。
// 先以 HMAC-SHA256 轉成固定長度字串，避免 bcrypt 72-byte 截斷導致超長 pepper 失效。

package crypto

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"

	"golang.org/x/crypto/bcrypt"
)

// pinDigest 把 PIN 與 pepper 轉成固定 43-byte 的 ASCII 字串，安全送進 bcrypt。
func pinDigest(pin, pepper string) []byte {
	mac := hmac.New(sha256.New, []byte(pepper))
	_, _ = mac.Write([]byte(pin))
	return []byte(base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))
}

// HashPIN 以 pepper 雜湊 PIN，回傳可直接寫入資料庫的 bcrypt 字串。
func HashPIN(pin, pepper string) (string, error) {
	sum, err := bcrypt.GenerateFromPassword(pinDigest(pin, pepper), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("crypto: 計算 PIN 雜湊失敗: %w", err)
	}
	return string(sum), nil
}

// VerifyPIN 比對 PIN 與雜湊值。PIN 或 pepper 不符回傳 (false, nil)；雜湊格式損毀才回傳錯誤。
func VerifyPIN(pin, pepper, encodedHash string) (bool, error) {
	err := bcrypt.CompareHashAndPassword([]byte(encodedHash), pinDigest(pin, pepper))
	if errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("crypto: 驗證 PIN 失敗: %w", err)
	}
	return true, nil
}
