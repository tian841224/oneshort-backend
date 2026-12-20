//go:build integration

// 用途：從真正的 HTTP 組裝驗證 Telegram 私訊與指令。只使用測試用傳送端及獨立資料庫。

package app_test

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/moderation"
	"github.com/tian841224/oneshort-backend/internal/moderation/telegram"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/config"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const (
	botHeader = "X-Telegram-Bot-Api-Secret-Token"
	botSecret = "test-webhook-secret"
	ownerID   = int64(5678901234)
	botAuthor = "01900000-0000-7000-8000-000000000402"
)

type botServer struct {
	identityServer
	out  *telegram.Fake
	logs *botLogs
}

// HTTP 處理與背景回覆可能同時寫入，測試會在重送前後各讀一次。
type botLogs struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *botLogs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *botLogs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

func newBotServer(t *testing.T) botServer {
	t.Helper()
	out := &telegram.Fake{}
	logs := new(botLogs)
	return botServer{identityServer: startBotServer(t, out, logs), out: out, logs: logs}
}

func startBotServer(t *testing.T, sender moderation.TelegramSender, logs io.Writer) identityServer {
	t.Helper()
	p := testPlatform(t, config.EnvDemo, discord.NewFake(frontend+"/auth/discord/callback"), testkit.NewRedis(t))
	p.Logger = slog.New(slog.NewTextHandler(logs, nil))
	p.Config.TelegramBotUsername = "Demo_Bot"
	p.Config.TelegramBotToken = "9876:offline_test"
	p.Config.TelegramWebhookSecret = botSecret
	p.Config.TelegramAdminUserID = "5678901234"
	p.Telegram = sender
	c := buildTestContainer(t, p)
	h, err := c.HTTPHandlerWithTestRoutes(c.Moderation.BugReportRoutes())
	require.NoError(t, err)
	return startIdentityServer(t, c, h)
}

func ownerUpdate(id int64, text string) string {
	return fmt.Sprintf(`{"update_id":%d,"message":{"message_id":12,"chat":{"type":"private","id":5678901234},"from":{"id":5678901234,"is_bot":false,"first_name":"測試"},"text":%q}}`, id, text)
}

func (s identityServer) webhook(t *testing.T, body string, extra http.Header) result {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.srv.URL+app.APIPrefix+"/webhooks/telegram", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(botHeader, botSecret)
	req.Header.Set("X-Forwarded-For", randomIP())
	for k, v := range extra {
		req.Header[http.CanonicalHeaderKey(k)] = v
	}
	resp, err := s.srv.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return result{req: req, status: resp.StatusCode, header: resp.Header, body: data}
}

func (s botServer) command(t *testing.T, id int64, text string) string {
	t.Helper()
	before := len(s.out.Messages())
	r := s.webhook(t, ownerUpdate(id, text), nil)
	require.Equal(t, 200, r.status, string(r.body))
	require.Empty(t, r.body)
	require.Eventually(t, func() bool { return len(s.out.Messages()) == before+1 }, 3*time.Second, 5*time.Millisecond)
	m := s.out.Messages()[before]
	require.Equal(t, ownerID, m.ChatID)
	require.Zero(t, m.ThreadID)
	return m.Text
}

func TestTelegram_VerificationAndOrigin(t *testing.T) {
	s := newBotServer(t)
	body := ownerUpdate(1, "/announce 不應發送")
	for _, secret := range [][]string{nil, {""}, {"different"}, {botSecret, botSecret}} {
		r := s.webhook(t, body, http.Header{botHeader: secret})
		require.Equal(t, 401, r.status)
		require.Equal(t, "MODERATION_TELEGRAM_UNAUTHORIZED", problem(t, r).Code)
		require.NotContains(t, string(r.body), botSecret)
	}
	foreign := s.webhook(t, body, origin("https://foreign.example"))
	require.Equal(t, 403, foreign.status)
	require.Equal(t, apperr.CodeAccessOriginRejected, problem(t, foreign).Code)
	for _, bad := range []string{`{}`, `{"update_id":0}`, `{"update_id":"3"}`, body + ` {}`, strings.Replace(body, `"update_id":1`, `"update_id":2,"update_id":1`, 1)} {
		r := s.webhook(t, bad, nil)
		require.Equal(t, 400, r.status, bad)
		require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, r).Code)
	}
	s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.telegram_updates")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.announcements")

	member := s.member(t, "TGWEB", 40)
	h := origin(frontend)
	h.Set("Cookie", httpx.SessionCookieName+"="+member.token)
	h.Set("Idempotency-Key", uuid.NewString())
	for i := 1; i <= 2; i++ {
		r := s.webhook(t, ownerUpdate(int64(i), "/announce 已核對"), h)
		require.Equal(t, 200, r.status, string(r.body))
		require.Empty(t, r.header.Get("Set-Cookie"))
	}
	s.requireGuildCount(t, 2, "SELECT count(*) FROM moderation.announcements WHERE created_by=$1", botAuthor)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.idempotency_keys")
	require.Eventually(t, func() bool { return len(s.out.Messages()) == 2 }, 3*time.Second, 5*time.Millisecond)
}

// Telegram 的更新都來自少數出口 IP；非管理員本人的私訊直接忽略、不計入限流，才不會擋住管理員指令。
func TestTelegram_StrangerMessagesDoNotExhaustRateLimit(t *testing.T) {
	s := newBotServer(t)
	ip := http.Header{"X-Forwarded-For": {randomIP()}}
	stranger := strings.ReplaceAll(ownerUpdate(1, "/help"), "5678901234", "1234")
	for range 25 {
		r := s.webhook(t, stranger, ip)
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		require.Empty(t, r.body)
	}
	before := len(s.out.Messages())
	r := s.webhook(t, ownerUpdate(2, "/help"), ip)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.Eventually(t, func() bool { return len(s.out.Messages()) == before+1 }, 3*time.Second, 5*time.Millisecond)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.telegram_updates")
}

func TestTelegram_OnlyOwnerPrivateMessages(t *testing.T) {
	s := newBotServer(t)
	msg := ownerUpdate(1, "/announce 不該寫入")
	for _, body := range []string{
		strings.ReplaceAll(msg, "5678901234", "1234"),
		strings.Replace(msg, `"id":5678901234`, `"id":99`, 1),
		strings.Replace(msg, `"from":{"id":5678901234`, `"from":{"id":99`, 1),
		strings.Replace(msg, `"private"`, `"group"`, 1),
		strings.Replace(msg, `"private"`, `"supergroup"`, 1),
		strings.Replace(msg, `"private"`, `"channel"`, 1),
		strings.Replace(msg, `"is_bot":false`, `"is_bot":true`, 1),
		strings.Replace(msg, `"is_bot":false,`, "", 1),
		strings.Replace(msg, `"from"`, `"sender_chat"`, 1),
		strings.Replace(msg, `"message"`, `"edited_message"`, 1),
		strings.Replace(msg, `"text":`, `"forward_origin":{"type":"user"},"text":`, 1),
		strings.Replace(msg, `"text":`, `"via_bot":{},"text":`, 1),
		strings.Replace(msg, `"text":`, `"sender_chat":{},"text":`, 1),
		strings.Replace(msg, `"text":`, `"business_connection_id":"other","text":`, 1),
		ownerUpdate(1, "/announce@another_bot 別人"),
		ownerUpdate(1, "一般訊息"),
	} {
		r := s.webhook(t, body, nil)
		require.Equal(t, 200, r.status, string(r.body))
		require.Empty(t, r.body)
	}
	s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.telegram_updates")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.announcements")
	require.Empty(t, s.out.Messages())
	help := s.command(t, 1, "/help@dEMO_bOt")
	for _, name := range []string{"/announce", "/delete", "/clear", "/notice", "/notice_clear", "/bugs", "/bug ", "/bug_status", "/bug_reply", "/help"} {
		require.Contains(t, help, name)
	}
	require.Equal(t, "未知指令，請用 /help", s.command(t, 2, "/unknown"))
	withTopic := strings.Replace(ownerUpdate(3, "/help"), `"text":`, `"message_thread_id":178,"is_topic_message":true,"text":`, 1)
	require.Equal(t, 200, s.webhook(t, withTopic, nil).status)
	require.Eventually(t, func() bool { return len(s.out.Messages()) == 3 }, 3*time.Second, 5*time.Millisecond)
	require.Equal(t, telegram.Message{ChatID: ownerID, ThreadID: 178, Text: help}, s.out.Messages()[2])
	s.requireGuildCount(t, 3, "SELECT count(*) FROM moderation.telegram_updates")
}
