//go:build integration

// 用途：驗證 Telegram 重送、撤權、交易回復及背景回覆失敗的行為。

package app_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestTelegram_ConcurrentDelivery(t *testing.T) {
	s := newBotServer(t)
	body := ownerUpdate(900, "/announce 只刊登一則")
	var replies [8]result
	testkit.RunConcurrently(len(replies), func(i int) error {
		replies[i] = s.webhook(t, body, nil)
		return nil
	})
	for _, r := range replies {
		require.Equal(t, 200, r.status, string(r.body))
	}
	require.Equal(t, 200, s.webhook(t, ownerUpdate(900, "/clear"), nil).status)
	s.container.Moderation.Close()
	require.Len(t, s.out.Messages(), 1)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.announcements WHERE content='只刊登一則'")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.telegram_updates WHERE update_id=900 AND received_at=$1", s.clk.Now())
	s.requireModerationEvents(t, 1, 0)
}

func TestTelegram_RollbackAndRetry(t *testing.T) {
	s := newBotServer(t)
	ctx := t.Context()
	_, err := s.pool.Exec(ctx, `ALTER TABLE platform.outbox_events ADD CONSTRAINT test_bot_event_ck CHECK (type <> 'system.announcements.changed')`)
	require.NoError(t, err)
	r := s.webhook(t, ownerUpdate(1, "/announce 測試公告"), nil)
	require.Equal(t, 500, r.status)
	require.Equal(t, 1, strings.Count(s.logs.String(), "Telegram 指令交易失敗"))
	for _, private := range []string{"test_bot_event_ck", "測試公告", botSecret} {
		require.NotContains(t, string(r.body), private)
	}
	s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.announcements")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.telegram_updates")
	require.Empty(t, s.out.Messages())
	_, err = s.pool.Exec(ctx, "ALTER TABLE platform.outbox_events DROP CONSTRAINT test_bot_event_ck")
	require.NoError(t, err)
	s.command(t, 1, "/announce 測試公告")
	logs := s.logs.String()
	require.Equal(t, 1, strings.Count(logs, "Telegram 指令交易失敗"))
	for _, private := range []string{"test_bot_event_ck", "SQLSTATE", "/announce", "測試公告", "update_id", botSecret} {
		require.NotContains(t, logs, private)
	}
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.announcements")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.telegram_updates")
	s.requireModerationEvents(t, 1, 0)
}

func TestTelegram_ReplyOnlyAfterFinalCommit(t *testing.T) {
	s := newBotServer(t)
	ctx := t.Context()
	// 序號不隨交易回滾。第一個請求耗盡三次機會，重送後也要先回滾一次才成功。
	_, err := s.pool.Exec(ctx, `CREATE SEQUENCE moderation.commit_attempts;
		CREATE FUNCTION moderation.defer_commit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF nextval('moderation.commit_attempts') <= 4 THEN
				RAISE EXCEPTION '測試提交失敗' USING ERRCODE = '40001';
			END IF;
			RETURN NEW;
		END $$;
		CREATE CONSTRAINT TRIGGER defer_announcement AFTER INSERT ON moderation.announcements
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION moderation.defer_commit()`)
	require.NoError(t, err)
	body := ownerUpdate(67, "/announce 只回覆已提交的公告")
	r := s.webhook(t, body, nil)
	require.Equal(t, 500, r.status)
	require.Equal(t, "SYSTEM_INTERNAL_ERROR", problem(t, r).Code)
	s.requireGuildCount(t, 3, "SELECT last_value FROM moderation.commit_attempts")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.announcements")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.telegram_updates")
	s.requireModerationEvents(t, 0, 0)
	require.Empty(t, s.out.Messages())

	r = s.webhook(t, body, nil)
	require.Equal(t, 200, r.status, string(r.body))
	s.container.Moderation.Close()
	s.requireGuildCount(t, 5, "SELECT last_value FROM moderation.commit_attempts")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.announcements")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.telegram_updates WHERE update_id=67")
	s.requireModerationEvents(t, 1, 0)
	var id string
	require.NoError(t, s.pool.QueryRow(ctx, "SELECT id::text FROM moderation.announcements").Scan(&id))
	messages := s.out.Messages()
	require.Len(t, messages, 1)
	require.Equal(t, "已新增公告 "+id, messages[0].Text)
}

func TestTelegram_RevokedSystemAdmin(t *testing.T) {
	s := newBotServer(t)
	ctx := t.Context()
	s.command(t, 1, "/announce 應保留")
	_, err := s.pool.Exec(ctx, "UPDATE identity.accounts SET is_admin=false WHERE id=$1", botAuthor)
	require.NoError(t, err)
	for i, cmd := range []string{"/clear", "/bugs all", "/notice 不可寫入", "/help"} {
		r := s.webhook(t, ownerUpdate(int64(i+2), cmd), nil)
		require.Equal(t, 200, r.status)
	}
	s.requireGuildCount(t, 1, "SELECT count(*) FROM identity.accounts WHERE id=$1 AND NOT is_admin", botAuthor)
	_, err = s.pool.Exec(ctx, "UPDATE identity.accounts SET is_admin=true WHERE id=$1", botAuthor)
	require.NoError(t, err)
	// 權限恢復後，撤權期間被拒的更新也不能重新執行。
	require.Equal(t, 200, s.webhook(t, ownerUpdate(2, "/clear"), nil).status)
	s.container.Moderation.Close()
	require.Len(t, s.out.Messages(), 1)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.announcements")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.notices")
	s.requireModerationEvents(t, 1, 0)
}

func TestTelegram_RateLimitByIP(t *testing.T) {
	s := newBotServer(t)
	h := http.Header{"X-Forwarded-For": {randomIP()}}
	for range 20 {
		require.Equal(t, 200, s.webhook(t, ownerUpdate(1, "/help"), h).status)
	}
	require.Equal(t, 429, s.webhook(t, ownerUpdate(2, "/clear"), h).status)
	require.Equal(t, 200, s.webhook(t, ownerUpdate(2, "/clear"), nil).status)
	s.container.Moderation.Close()
	require.Len(t, s.out.Messages(), 2)
	s.requireGuildCount(t, 2, "SELECT count(*) FROM moderation.telegram_updates")
}

type unavailableBot struct {
	started chan struct{}
	finish  chan struct{}
	calls   atomic.Int32
	expired atomic.Bool
}

func (b *unavailableBot) Send(ctx context.Context, _, _ int64, _ string) error {
	if b.calls.Add(1) == 1 {
		close(b.started)
	}
	select {
	case <-ctx.Done():
		b.expired.Store(true)
	case <-b.finish:
	}
	return errors.New("測試傳送失敗")
}

func TestTelegram_SendFailureDoesNotUndoOrRetry(t *testing.T) {
	out := &unavailableBot{started: make(chan struct{}), finish: make(chan struct{})}
	s := startBotServer(t, out, io.Discard)
	body := ownerUpdate(31, "/notice 發送失敗")
	r := s.webhook(t, body, nil)
	require.Equal(t, 200, r.status)
	select {
	case <-out.started:
	case <-time.After(3 * time.Second):
		t.Fatal("未嘗試回覆")
	}
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.notices WHERE active AND content='發送失敗'")
	require.False(t, out.expired.Load())
	close(out.finish)
	require.Equal(t, 200, s.webhook(t, body, nil).status)
	s.container.Moderation.Close()
	require.False(t, out.expired.Load())
	require.EqualValues(t, 1, out.calls.Load())
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.telegram_updates")
	s.requireModerationEvents(t, 0, 1)
}
