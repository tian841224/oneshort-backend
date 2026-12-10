// 用途：AES-256-GCM 的金鑰環（keyring），加密需要日後還原的機密（隊伍密碼）。
// 支援金鑰輪替：設定的第一把金鑰用於加密，其餘金鑰只用於解密舊資料。

package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// keyringKeySize 是 AES-256 的金鑰長度（位元組）。
const keyringKeySize = 32

// maxKeyIDLen 是金鑰 ID 的長度上限，密文以單一位元組記錄 ID 長度。
const maxKeyIDLen = 255

// Keyring 是一組 AES-GCM 金鑰；可以被多個 goroutine 同時使用。
type Keyring struct {
	primaryID string
	aeads     map[string]cipher.AEAD
}

// ParseKeyring 解析 `<keyId>:<base64>` 以逗號分隔的設定，第一把用於加密。
// 錯誤訊息不會帶出金鑰內容。
func ParseKeyring(spec string) (*Keyring, error) {
	if strings.TrimSpace(spec) == "" {
		return nil, errors.New("crypto: keyring 設定為空")
	}
	kr := &Keyring{aeads: make(map[string]cipher.AEAD)}
	for i, entry := range strings.Split(spec, ",") {
		id, encoded, ok := strings.Cut(strings.TrimSpace(entry), ":")
		if !ok || id == "" || len(id) > maxKeyIDLen {
			return nil, fmt.Errorf("crypto: keyring 第 %d 項必須是 <keyId>:<base64>，且金鑰 ID 為 1–%d 字元", i+1, maxKeyIDLen)
		}
		if _, dup := kr.aeads[id]; dup {
			return nil, fmt.Errorf("crypto: keyring 的金鑰 ID %q 重複", id)
		}
		key, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || len(key) != keyringKeySize {
			return nil, fmt.Errorf("crypto: keyring 金鑰 %q 必須是 base64 編碼的 %d 位元組", id, keyringKeySize)
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, fmt.Errorf("crypto: 建立金鑰 %q 失敗: %w", id, err)
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, fmt.Errorf("crypto: 建立金鑰 %q 失敗: %w", id, err)
		}
		if i == 0 {
			kr.primaryID = id
		}
		kr.aeads[id] = aead
	}
	return kr, nil
}

// Encrypt 用第一把金鑰加密 plaintext。aad 會一起被驗證但不放進密文，解密時要給同一份
// （例如隊伍 ID，避免密文被搬到別的隊伍）。密文格式：金鑰 ID 長度（1 位元組）‖金鑰 ID‖nonce‖密文與標籤。
func (k *Keyring) Encrypt(plaintext, aad []byte) ([]byte, error) {
	aead := k.aeads[k.primaryID]
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("crypto: 產生 nonce 失敗: %w", err)
	}
	out := make([]byte, 0, 1+len(k.primaryID)+len(nonce)+len(plaintext)+aead.Overhead())
	out = append(out, byte(len(k.primaryID))) //nolint:gosec // ParseKeyring 已限制金鑰 ID 長度不超過 255
	out = append(out, k.primaryID...)
	out = append(out, nonce...)
	return aead.Seal(out, nonce, plaintext, aad), nil
}

// Decrypt 依密文記錄的金鑰 ID 選擇金鑰解密；格式不符、金鑰不存在或驗證失敗都回傳錯誤。
func (k *Keyring) Decrypt(blob, aad []byte) ([]byte, error) {
	errMalformed := errors.New("crypto: 密文格式不正確或無法驗證")
	if len(blob) < 1 {
		return nil, errMalformed
	}
	idLen := int(blob[0])
	if len(blob) < 1+idLen {
		return nil, errMalformed
	}
	aead, ok := k.aeads[string(blob[1:1+idLen])]
	if !ok {
		return nil, errMalformed
	}
	rest := blob[1+idLen:]
	if len(rest) < aead.NonceSize()+aead.Overhead() {
		return nil, errMalformed
	}
	plain, err := aead.Open(nil, rest[:aead.NonceSize()], rest[aead.NonceSize():], aad)
	if err != nil {
		return nil, errMalformed
	}
	return plain, nil
}
