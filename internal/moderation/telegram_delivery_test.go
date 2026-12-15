// 用途：檢查背景回覆在 HTTP 結束後仍有自己的期限，滿載或失敗時不記錄敏感內容。

package moderation

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type stalledSender struct {
	release   chan struct{}
	calls     atomic.Int32
	unbounded atomic.Bool
}

func (s *stalledSender) Send(ctx context.Context, _, _ int64, text string) error {
	s.calls.Add(1)
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 10*time.Second || ctx.Err() != nil {
		s.unbounded.Store(true)
	}
	select {
	case <-s.release:
	case <-ctx.Done():
		s.unbounded.Store(true)
	}
	return errors.New("測試錯誤包含 " + text)
}

func TestTelegramReply_BackpressureAndLogging(t *testing.T) {
	var log bytes.Buffer
	sender := &stalledSender{release: make(chan struct{})}
	bot := newTelegramBot(TelegramConfig{
		AdminID: 123456789, Username: "Test_Bot", Secret: "test-secret", Sender: sender,
	}, slog.New(slog.NewTextHandler(&log, nil)))
	m := &Module{bot: bot}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 21 {
		bot.reply(ctx, 0, "聯絡方式@example.test")
	}
	close(sender.release)
	m.Close()
	bot.reply(ctx, 0, "停機後的訊息")
	m.Close()
	require.EqualValues(t, 20, sender.calls.Load())
	require.False(t, sender.unbounded.Load())
	require.Equal(t, 22, strings.Count(log.String(), "回覆傳送失敗"))
	require.Contains(t, log.String(), "已達並行上限")
	require.Contains(t, log.String(), "服務正在關閉")
	for _, private := range []string{"test-secret", "123456789", "測試錯誤", "停機後的訊息", "聯絡方式@example.test"} {
		require.NotContains(t, log.String(), private)
	}
}
