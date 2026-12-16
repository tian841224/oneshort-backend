// 用途：讓管理指令測試能在本機核對回覆內容及收件人，不連線至 Telegram。

package telegram

import (
	"context"
	"slices"
	"sync"
)

// Message 是一次完整的指令回覆，保留原對話和話題。
type Message struct {
	ChatID   int64
	ThreadID int64
	Text     string
}

// Fake 供測試並行傳送及查詢訊息，零值即可使用。
type Fake struct {
	mu       sync.Mutex
	messages []Message
}

// Send 記錄分段前的完整回覆。
func (f *Fake) Send(_ context.Context, chatID, threadID int64, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.messages = append(f.messages, Message{ChatID: chatID, ThreadID: threadID, Text: text})
	return nil
}

// Messages 回傳目前的訊息副本。
func (f *Fake) Messages() []Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.messages)
}
