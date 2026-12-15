// Package telegram 透過 Telegram Bot API 將管理指令的回覆以純文字送回原對話。
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"
)

const (
	maxMessageRunes  = 4096
	maxResponseBytes = 64 << 10
)

// 請求 URL 含有機器人憑證，回應可能帶有聯絡方式，不能將底層錯誤往外傳。
var errSend = errors.New("無法傳送 Telegram 回覆")

// Client 負責將一次回覆分段送至 Telegram。
type Client struct {
	token      string
	apiBaseURL string
	httpClient *http.Client
}

// NewClient 建立 Telegram 傳送端。未設定 token 時略過所有傳送。
func NewClient(token string) *Client {
	return &Client{
		token:      token,
		apiBaseURL: "https://api.telegram.org",
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// Send 依序傳送每一段，任一段失敗就停止，不重送已送出的內容。沒有話題時 threadID 傳 0。
func (c *Client) Send(ctx context.Context, chatID, threadID int64, text string) error {
	if c.token == "" {
		return nil
	}
	for {
		part, rest := nextPart(text)
		if strings.TrimSpace(part) == "" {
			return errSend
		}
		if err := c.sendMessage(ctx, chatID, threadID, part); err != nil {
			return err
		}
		if rest == "" {
			return nil
		}
		text = rest
	}
}

// nextPart 優先保留完整行。若切開後只剩空白，將最後一個可見字元留給下一段。
func nextPart(text string) (string, string) {
	count, lastLine, lastVisible := 0, 0, -1
	for i, r := range text {
		if count == maxMessageRunes {
			if lastLine > 0 {
				i = lastLine
			}
			if lastVisible >= 0 && strings.TrimSpace(text[i:]) == "" {
				i = lastVisible
			}
			return text[:i], text[i:]
		}
		if !unicode.IsSpace(r) {
			lastVisible = i
		}
		if r == '\n' && lastVisible >= 0 {
			lastLine = i + 1
		}
		count++
	}
	return text, ""
}

func (c *Client) sendMessage(ctx context.Context, chatID, threadID int64, text string) error {
	payload := struct {
		ChatID             int64           `json:"chat_id"`
		ThreadID           int64           `json:"message_thread_id,omitempty"`
		Text               string          `json:"text"`
		LinkPreviewOptions map[string]bool `json:"link_preview_options"`
	}{
		ChatID:             chatID,
		ThreadID:           threadID,
		Text:               text,
		LinkPreviewOptions: map[string]bool{"is_disabled": true},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return errSend
	}
	endpoint := c.apiBaseURL + "/bot" + c.token + "/sendMessage"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return errSend
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req) //nolint:gosec // 目的地主機固定為 Telegram，禁止重新導向。
	if err != nil {
		return errSend
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return errSend
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil || len(data) > maxResponseBytes {
		return errSend
	}
	var result struct {
		OK bool `json:"ok"`
	}
	if json.Unmarshal(data, &result) != nil || !result.OK {
		return errSend
	}
	return nil
}
