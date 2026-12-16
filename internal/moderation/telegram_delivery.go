// 用途：限制 Telegram 背景回覆的並行數和時間，停機時等候已開始的傳送。

package moderation

import (
	"context"
	"crypto/sha256"
	"log/slog"
	"sync"
	"time"
)

type telegramBot struct {
	owner    int64
	username string
	secret   [sha256.Size]byte
	sender   TelegramSender
	logger   *slog.Logger

	mu      sync.Mutex
	closed  bool
	slots   chan struct{}
	pending sync.WaitGroup
}

func newTelegramBot(cfg TelegramConfig, logger *slog.Logger) *telegramBot {
	if cfg.AdminID == 0 {
		return nil
	}
	if cfg.AdminID < 0 || cfg.Username == "" || cfg.Secret == "" || cfg.Sender == nil || logger == nil {
		panic("moderation: Telegram 設定不完整")
	}
	return &telegramBot{
		owner: cfg.AdminID, username: cfg.Username, secret: sha256.Sum256([]byte(cfg.Secret)),
		sender: cfg.Sender, logger: logger, slots: make(chan struct{}, 20),
	}
}

// 回覆只送至設定中的管理員。傳送失敗不補送，也不記錄可能含有個資的錯誤或內文。
func (b *telegramBot) reply(ctx context.Context, threadID int64, text string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		b.logger.Warn("Telegram 回覆傳送失敗，服務正在關閉")
		return
	}
	select {
	case b.slots <- struct{}{}:
	default:
		b.logger.Warn("Telegram 回覆傳送失敗，已達並行上限")
		return
	}
	b.pending.Go(func() {
		defer func() { <-b.slots }()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := b.sender.Send(ctx, b.owner, threadID, text); err != nil {
			b.logger.Warn("Telegram 回覆傳送失敗")
		}
	})
}

// Close 停止接受新回覆並等候傳送結束。
func (m *Module) Close() {
	if m.bot == nil {
		return
	}
	m.bot.mu.Lock()
	m.bot.closed = true
	m.bot.mu.Unlock()
	m.bot.pending.Wait()
}
