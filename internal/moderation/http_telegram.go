// 用途：驗證 Telegram webhook 的來源密鑰並接收更新，不使用網站登入資訊。

package moderation

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

type telegramUpdate struct {
	UpdateID int64            `json:"update_id" binding:"gt=0"`
	Message  *telegramMessage `json:"message"`
}

type telegramMessage struct {
	From *struct {
		ID    int64 `json:"id"`
		IsBot *bool `json:"is_bot"`
	} `json:"from"`
	Chat struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	} `json:"chat"`
	Text                 string    `json:"text"`
	IsTopicMessage       bool      `json:"is_topic_message"`
	ThreadID             int64     `json:"message_thread_id"`
	ForwardOrigin        *struct{} `json:"forward_origin"`
	ForwardDate          int64     `json:"forward_date"`
	SenderChat           *struct{} `json:"sender_chat"`
	ViaBot               *struct{} `json:"via_bot"`
	BusinessConnectionID string    `json:"business_connection_id"`
	SenderBusinessBot    *struct{} `json:"sender_business_bot"`
}

func (m *Module) verifyTelegram(c *gin.Context) error {
	if m.bot == nil {
		return ErrTelegramDisabled
	}
	headers := c.Request.Header.Values("X-Telegram-Bot-Api-Secret-Token")
	if len(headers) != 1 {
		return ErrTelegramUnauthorized
	}
	digest := sha256.Sum256([]byte(headers[0]))
	if subtle.ConstantTimeCompare(digest[:], m.bot.secret[:]) != 1 {
		return ErrTelegramUnauthorized
	}
	return nil
}

func (m *Module) handleTelegram(c *gin.Context) error {
	var update telegramUpdate
	if err := httpx.BindWebhookJSON(c, &update); err != nil {
		return err
	}
	if err := m.processTelegram(c.Request.Context(), update); err != nil {
		return err
	}
	c.Status(http.StatusOK)
	return nil
}
