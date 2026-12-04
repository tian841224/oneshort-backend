// Package crypto 提供不含業務知識的密碼學工具：不可預測的 token 與它的雜湊。
//
// 用途：session 與帳號合併確認都用 NewToken 產生 token，資料庫只存 HashToken 的結果，
// 原始 token 只交給使用者（cookie），資料庫外洩也無法拿來登入。
package crypto

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
)

// tokenBytes 是 token 的隨機位元組數。
const tokenBytes = 32

// NewToken 產生 32 bytes 的隨機 token，回傳 base64url（無填充）字串與它的 SHA-256。
func NewToken() (token string, hash []byte, err error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", nil, fmt.Errorf("crypto: read random bytes: %w", err)
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, HashToken(token), nil
}

// ValidToken 回報 token 是否可能是 NewToken 產生的：base64url（無填充）、解碼後剛好 32 bytes。
// 格式不合的值一定不是有效 token，呼叫端可以不查資料庫直接拒絕。
func ValidToken(token string) bool {
	if len(token) != base64.RawURLEncoding.EncodedLen(tokenBytes) {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	return err == nil && len(raw) == tokenBytes
}

// HashToken 回傳 token 的 SHA-256（32 bytes）。查詢 session 時用它比對資料庫。
func HashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
