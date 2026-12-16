// 用途：啟用 Telegram 時驗證機器人設定及唯一管理員的使用者 ID。

package config

import (
	"errors"
	"regexp"
	"strconv"
)

var (
	telegramTokenPattern    = regexp.MustCompile(`^[0-9]+:[a-zA-Z0-9_-]+$`)
	telegramSecretPattern   = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,256}$`)
	telegramUsernamePattern = regexp.MustCompile(`^[a-zA-Z0-9_]{1,32}$`)
)

// TelegramAdminID 只接受一位管理員。未提供 bot token 時回傳 0，停用指令。
func (c Config) TelegramAdminID() (int64, error) {
	if c.TelegramBotToken == "" {
		return 0, nil
	}
	if !telegramTokenPattern.MatchString(c.TelegramBotToken) {
		return 0, errors.New("TELEGRAM_BOT_TOKEN 格式不正確")
	}
	if !telegramSecretPattern.MatchString(c.TelegramWebhookSecret) {
		return 0, errors.New("TELEGRAM_WEBHOOK_SECRET 必須為 1 到 256 個英數字、連字號或底線")
	}
	if !telegramUsernamePattern.MatchString(c.TelegramBotUsername) {
		return 0, errors.New("TELEGRAM_BOT_USERNAME 必須是機器人名稱，不含 @")
	}
	// 以字串接收再自行解析，避免環境變數解析錯誤將使用者 ID 寫入日誌。
	id, err := strconv.ParseInt(c.TelegramAdminUserID, 10, 64)
	if err != nil || id <= 0 || id >= 1<<52 || strconv.FormatInt(id, 10) != c.TelegramAdminUserID {
		return 0, errors.New("TELEGRAM_ADMIN_USER_ID 必須是一個有效的 Telegram 使用者 ID")
	}
	return id, nil
}
