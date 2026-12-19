//go:build integration

// 用途：messaging 模組 HTTP 端點與 WebSocket notification.created 端到端整合測試（需要真的 PostgreSQL 與 Redis）。

package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func disableLegacyNotifications(t *testing.T, pool *db.Pool, accountID uuid.UUID, now time.Time) {
	t.Helper()
	_, err := pool.Exec(t.Context(), `INSERT INTO messaging.notification_preferences
		(account_id, party_invites, application_status, updated_at) VALUES ($1, false, false, $2)`, accountID, now)
	require.NoError(t, err)
}

func TestMessagingAPI_NotificationPreferencesUnavailable(t *testing.T) {
	s := newIdentityServer(t)
	member := s.member(t, "OLDPREF", 65)
	guest := s.guest(t)
	revoked := s.member(t, "OLDPREF2", 60)
	s.logoutBeforeGuest(t, revoked)
	for role, token := range map[string]string{"匿名": "", "訪客": guest, "會員": member.token, "已登出": revoked.token} {
		for _, method := range []string{http.MethodGet, http.MethodPut} {
			t.Run(role+"/"+method, func(t *testing.T) {
				body := ""
				if method == http.MethodPut {
					body = `{"party_invites":false,"application_status":false,"discord_dm":false,"marketing":false}`
				}
				res, _ := s.send(t, method, "/me/notification-preferences", randomIP(), token, body)
				require.Equal(t, http.StatusNotFound, res.status, string(res.body))
				require.Equal(t, apperr.CodeRequestNotFound, problem(t, res).Code)
			})
		}
	}
	s.requireGuildCount(t, 0, "SELECT count(*) FROM messaging.notification_preferences")
}

func TestMessagingAPI_NotificationsLifecycle(t *testing.T) {
	c, srv := newRealtimeAppServer(t)
	s := identityServer{srv: srv, pool: c.Pool}
	clk := c.Clock.(*testkit.Clock)

	// 匿名呼叫應一律回 401。
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/me/notifications", ""},
		{http.MethodGet, "/me/notifications/unread-count", ""},
		{http.MethodPatch, "/me/notifications", `{"read":true}`},
		{http.MethodDelete, "/me/notifications?status=read", ""},
	} {
		r, _ := s.send(t, tc.method, tc.path, randomIP(), "", tc.body)
		require.Equal(t, http.StatusUnauthorized, r.status, "%s %s: %s", tc.method, tc.path, string(r.body))
		require.Equal(t, apperr.CodeAccessSessionRequired, problem(t, r).Code)
	}

	// 建立訪客與兩個會員帳號。
	guestToken := s.guest(t)
	regA, cookiesA := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
		`{"code":"MSGUSRA","pin":"1234","name":"通知收件人","job_class_id":100,"level":50}`)
	require.Equal(t, http.StatusOK, regA.status, string(regA.body))
	tokenA := cookiesA[0].Value
	var bodyA struct {
		Account struct {
			ID uuid.UUID `json:"id"`
		} `json:"account"`
		Character struct {
			ID uuid.UUID `json:"id"`
		} `json:"character"`
	}
	regA.decode(t, &bodyA)

	regB, cookiesB := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
		`{"code":"MSGUSRB","pin":"1234","name":"觸發玩家","job_class_id":100,"level":80}`)
	require.Equal(t, http.StatusOK, regB.status, string(regB.body))
	tokenB := cookiesB[0].Value
	var bodyB struct {
		Account struct {
			ID uuid.UUID `json:"id"`
		} `json:"account"`
		Character struct {
			ID uuid.UUID `json:"id"`
		} `json:"character"`
	}
	regB.decode(t, &bodyB)

	// 訪客可以讀取自己的通知。
	emptyList, _ := s.send(t, http.MethodGet, "/me/notifications", randomIP(), guestToken, "")
	require.Equal(t, http.StatusOK, emptyList.status)
	require.Equal(t, "no-store", emptyList.header.Get("Cache-Control"))
	require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(emptyList.body))

	// 寫入 3 筆通知給會員 A，1 筆給訪客（確認訪客同樣能收讀與操作通知）。
	ctx := context.Background()
	guestMe, _ := s.send(t, http.MethodGet, "/me", randomIP(), guestToken, "")
	var guestMeBody struct {
		Account struct {
			ID uuid.UUID `json:"id"`
		} `json:"account"`
	}
	guestMe.decode(t, &guestMeBody)
	disableLegacyNotifications(t, c.Pool, guestMeBody.Account.ID, clk.Now())

	for i := 0; i < 3; i++ {
		clk.Advance(time.Second)
		require.NoError(t, c.Tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
			return c.Messaging.Notify(ctx, tx, []messaging.Notification{
				{
					AccountID:        bodyA.Account.ID,
					Type:             messaging.NotifyPartyMemberJoined,
					Data:             map[string]int{"seq": i + 1},
					ActorCharacterID: &bodyB.Character.ID,
				},
			})
		}))
	}
	require.NoError(t, c.Tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		return c.Messaging.Notify(ctx, tx, []messaging.Notification{
			{AccountID: guestMeBody.Account.ID, Type: messaging.NotifyPartyApplicationAccepted},
		})
	}))

	// 訪客也能讀取自己的通知。
	guestList, _ := s.send(t, http.MethodGet, "/me/notifications", randomIP(), guestToken, "")
	require.Equal(t, http.StatusOK, guestList.status)
	var guestPage struct {
		Items []messaging.NotificationItem `json:"items"`
	}
	guestList.decode(t, &guestPage)
	require.Len(t, guestPage.Items, 1)
	require.Equal(t, messaging.NotifyPartyApplicationAccepted, guestPage.Items[0].Type)

	// 驗證未讀數端點沒有被 /:notificationId 路由誤吃。
	unreadRes, _ := s.send(t, http.MethodGet, "/me/notifications/unread-count", randomIP(), tokenA, "")
	require.Equal(t, http.StatusOK, unreadRes.status, string(unreadRes.body))
	require.Equal(t, "no-store", unreadRes.header.Get("Cache-Control"))
	require.JSONEq(t, `{"unread_count":3}`, string(unreadRes.body))

	// 分頁讀取第 1 頁（limit=2）與第 2 頁。
	page1Res, _ := s.send(t, http.MethodGet, "/me/notifications?limit=2", randomIP(), tokenA, "")
	require.Equal(t, http.StatusOK, page1Res.status, string(page1Res.body))
	var page1 struct {
		Items      []messaging.NotificationItem `json:"items"`
		NextCursor *string                      `json:"next_cursor"`
	}
	page1Res.decode(t, &page1)
	require.Len(t, page1.Items, 2)
	require.NotNil(t, page1.NextCursor)
	require.NotNil(t, page1.Items[0].Actor)
	require.Equal(t, "觸發玩家", page1.Items[0].Actor.Name)

	page2Res, _ := s.send(t, http.MethodGet, "/me/notifications?limit=2&cursor="+*page1.NextCursor, randomIP(), tokenA, "")
	require.Equal(t, http.StatusOK, page2Res.status)
	var page2 struct {
		Items      []messaging.NotificationItem `json:"items"`
		NextCursor *string                      `json:"next_cursor"`
	}
	page2Res.decode(t, &page2)
	require.Len(t, page2.Items, 1)
	require.Nil(t, page2.NextCursor)

	// 參數驗證錯誤：limit 超限、無效 cursor、read=false、缺 status、非法 status。
	badLimit, _ := s.send(t, http.MethodGet, "/me/notifications?limit=101", randomIP(), tokenA, "")
	require.Equal(t, http.StatusBadRequest, badLimit.status)
	require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, badLimit).Code)

	badCursor, _ := s.send(t, http.MethodGet, "/me/notifications?cursor=not-valid", randomIP(), tokenA, "")
	require.Equal(t, http.StatusBadRequest, badCursor.status)
	require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, badCursor).Code)

	badReadSingle, _ := s.send(t, http.MethodPatch, "/me/notifications/"+page1.Items[0].ID.String(), randomIP(), tokenA, `{"read":false}`)
	require.Equal(t, http.StatusBadRequest, badReadSingle.status)
	require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, badReadSingle).Code)

	badReadAll, _ := s.send(t, http.MethodPatch, "/me/notifications", randomIP(), tokenA, `{"read":false}`)
	require.Equal(t, http.StatusBadRequest, badReadAll.status)
	require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, badReadAll).Code)

	missingStatus, _ := s.send(t, http.MethodDelete, "/me/notifications", randomIP(), tokenA, "")
	require.Equal(t, http.StatusBadRequest, missingStatus.status)
	require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, missingStatus).Code)

	badStatus, _ := s.send(t, http.MethodDelete, "/me/notifications?status=unread", randomIP(), tokenA, "")
	require.Equal(t, http.StatusBadRequest, badStatus.status)
	require.Equal(t, messaging.ErrNotificationStatusInvalid.Code, problem(t, badStatus).Code)

	// 跨帳號標記與刪除回 404。
	otherPatch, _ := s.send(t, http.MethodPatch, "/me/notifications/"+page1.Items[0].ID.String(), randomIP(), tokenB, `{"read":true}`)
	require.Equal(t, http.StatusNotFound, otherPatch.status)
	require.Equal(t, messaging.ErrNotificationNotFound.Code, problem(t, otherPatch).Code)

	otherDel, _ := s.send(t, http.MethodDelete, "/me/notifications/"+page1.Items[0].ID.String(), randomIP(), tokenB, "")
	require.Equal(t, http.StatusNotFound, otherDel.status)
	require.Equal(t, messaging.ErrNotificationNotFound.Code, problem(t, otherDel).Code)

	// 單筆標記已讀回傳通知物件（含 actor 與 read_at）。
	markOne, _ := s.send(t, http.MethodPatch, "/me/notifications/"+page1.Items[0].ID.String(), randomIP(), tokenA, `{"read":true}`)
	require.Equal(t, http.StatusOK, markOne.status, string(markOne.body))
	var markedItem messaging.NotificationItem
	markOne.decode(t, &markedItem)
	require.NotNil(t, markedItem.ReadAt)
	require.NotNil(t, markedItem.Actor)

	// 只刪除已讀通知，應保留剩下的 2 筆未讀通知。
	delRead, _ := s.send(t, http.MethodDelete, "/me/notifications?status=read", randomIP(), tokenA, "")
	require.Equal(t, http.StatusNoContent, delRead.status)
	unreadAfterDelRead, _ := s.send(t, http.MethodGet, "/me/notifications/unread-count", randomIP(), tokenA, "")
	require.JSONEq(t, `{"unread_count":2}`, string(unreadAfterDelRead.body))

	// 全部標記已讀回傳 updated_count，再刪除單筆回 204。
	markAll, _ := s.send(t, http.MethodPatch, "/me/notifications", randomIP(), tokenA, `{"read":true}`)
	require.Equal(t, http.StatusOK, markAll.status)
	require.JSONEq(t, `{"updated_count":2}`, string(markAll.body))

	delOne, _ := s.send(t, http.MethodDelete, "/me/notifications/"+page2.Items[0].ID.String(), randomIP(), tokenA, "")
	require.Equal(t, http.StatusNoContent, delOne.status)
}

func TestAccountMerge_NotificationsAndReports(t *testing.T) {
	for _, custom := range []bool{false, true} {
		s, dc := newIdentityServerWithDiscord(t)
		other := s.member(t, "MSGOTHER", 60)
		otherID := s.membershipAccount(t, other)
		updated := s.clk.Now().Add(-time.Minute)
		created := updated.Add(-time.Hour)
		source := s.member(t, "MSGSRC", 60)
		target := s.member(t, "MSGTGT", 60)
		sourceID, targetID := s.membershipAccount(t, source), s.membershipAccount(t, target)
		_, err := s.pool.Exec(t.Context(), `INSERT INTO messaging.notification_preferences
			(account_id, party_invites, application_status, discord_dm, marketing, updated_at)
			VALUES ($1, false, false, true, true, $2)`, sourceID, created)
		require.NoError(t, err)
		if custom {
			_, err = s.pool.Exec(t.Context(), `INSERT INTO messaging.notification_preferences
				(account_id, party_invites, marketing, updated_at) VALUES ($1, false, true, $2)`, targetID, created)
			require.NoError(t, err)
		}
		read, unread, existing := uuid.New(), uuid.New(), uuid.New()
		_, err = s.pool.Exec(t.Context(), `INSERT INTO messaging.notifications
			(id, account_id, type, data, actor_character_id, read_at, created_at) VALUES
			($1, $4, 'party.member_joined', '{"seq":1}', $6, $7, $8),
			($2, $4, 'party.closed', '{}', NULL, NULL, $8),
			($3, $5, 'party.closed', '{}', NULL, NULL, $8)`,
			read, unread, existing, sourceID, targetID, other.characterID, updated, created)
		require.NoError(t, err)
		done, anonymous, third := uuid.New(), uuid.New(), uuid.New()
		_, err = s.pool.Exec(t.Context(), `INSERT INTO moderation.bug_reports
			(id, reporter_account_id, title, description, contact, status, developer_reply, created_at, updated_at) VALUES
			($1, $4, '回報', '說明', '聯絡方式', 'COMPLETED', '已處理', $6, $7),
			($2, NULL, '匿名', '說明', NULL, 'OPEN', NULL, $6, $6),
			($3, $5, '其他會員', '說明', NULL, 'OPEN', NULL, $6, $6)`,
			done, anonymous, third, sourceID, otherID, created, updated)
		require.NoError(t, err)

		token := s.accountMergeToken(t, dc, source, target)
		target.token = s.confirmAccountMerge(t, target, token)

		s.requireGuildCount(t, 3, `SELECT count(*) FROM messaging.notifications
			WHERE account_id=$1 AND created_at=$2 AND (
				(id=$3 AND read_at=$4 AND actor_character_id=$5 AND type='party.member_joined' AND data='{"seq":1}')
				OR (id IN ($6,$7) AND read_at IS NULL AND type='party.closed'))`,
			targetID, created, read, updated, other.characterID, unread, existing)
		s.requireGuildCount(t, 3, `SELECT count(*) FROM messaging.notifications WHERE account_id IN ($1,$2)`, sourceID, targetID)
		s.requireGuildCount(t, 0, `SELECT count(*) FROM platform.outbox_events WHERE type='notification.created'`)
		s.requireGuildCount(t, 3, `SELECT count(*) FROM moderation.bug_reports WHERE
			(id=$1 AND reporter_account_id=$4 AND status='COMPLETED' AND developer_reply='已處理'
			 AND title='回報' AND description='說明' AND contact='聯絡方式' AND created_at=$6 AND updated_at=$7)
			OR (id=$2 AND reporter_account_id IS NULL) OR (id=$3 AND reporter_account_id=$5)`,
			done, anonymous, third, targetID, otherID, created, updated)
		if custom {
			s.requireGuildCount(t, 1, `SELECT count(*) FROM messaging.notification_preferences WHERE account_id=$1
				AND NOT party_invites AND application_status AND NOT discord_dm AND marketing AND updated_at=$2`, targetID, created)
		} else {
			s.requireGuildCount(t, 0, `SELECT count(*) FROM messaging.notification_preferences WHERE account_id=$1`, targetID)
		}
		require.NoError(t, s.container.Tx.Run(t.Context(), func(ctx context.Context, tx db.Tx) error {
			return s.container.Messaging.Notify(ctx, tx, []messaging.Notification{
				{AccountID: targetID, Type: messaging.NotifyPartyMemberJoined},
			})
		}))
		unreadCount, _ := s.send(t, http.MethodGet, "/me/notifications/unread-count", randomIP(), target.token, "")
		require.Equal(t, http.StatusOK, unreadCount.status, string(unreadCount.body))
		require.JSONEq(t, `{"unread_count":3}`, string(unreadCount.body))
		s.requireGuildCount(t, 1, `SELECT count(*) FROM platform.outbox_events WHERE type='notification.created'
			AND room=$1 AND data->>'type'='party.member_joined'`, realtime.AccountRoom(targetID))
	}
}

func TestMessaging_NotificationCreatedEndToEndOutboxToWebSocket(t *testing.T) {
	c, srv := newRealtimeAppServer(t)
	s := identityServer{srv: srv, pool: c.Pool}

	regA, cookiesA := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
		`{"code":"WSNOTIFA","pin":"1234","name":"收件玩家","job_class_id":100,"level":50}`)
	require.Equal(t, http.StatusOK, regA.status, string(regA.body))
	tokenA := cookiesA[0].Value
	var bodyA struct {
		Account struct {
			ID uuid.UUID `json:"id"`
		} `json:"account"`
	}
	regA.decode(t, &bodyA)

	regB, cookiesB := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
		`{"code":"WSNOTIFB","pin":"1234","name":"旁觀玩家","job_class_id":100,"level":90}`)
	require.Equal(t, http.StatusOK, regB.status, string(regB.body))
	tokenB := cookiesB[0].Value
	var bodyB struct {
		Character struct {
			ID uuid.UUID `json:"id"`
		} `json:"character"`
	}
	regB.decode(t, &bodyB)

	disableLegacyNotifications(t, c.Pool, bodyA.Account.ID, c.Clock.Now())

	wsA := dialTestWS(t, srv, tokenA)
	wsB := dialTestWS(t, srv, tokenB)
	startGatewayAndOutbox(t, c, true)
	_ = readWSUntil(t, wsA, func(ev realtime.WireEvent) bool { return ev.Type == realtime.EventSystemResync })
	_ = readWSUntil(t, wsB, func(ev realtime.WireEvent) bool { return ev.Type == realtime.EventSystemResync })

	partyID := uuid.Must(uuid.NewV7())
	require.NoError(t, c.Tx.Run(context.Background(), func(ctx context.Context, tx db.Tx) error {
		return c.Messaging.Notify(ctx, tx, []messaging.Notification{
			{
				AccountID:        bodyA.Account.ID,
				Type:             messaging.NotifyPartyApplicationAccepted,
				Data:             map[string]any{"party_id": partyID},
				ActorCharacterID: &bodyB.Character.ID,
			},
			{
				AccountID:        bodyA.Account.ID,
				Type:             messaging.NotifyPartyApplicationCreated,
				Data:             map[string]any{"party_id": partyID},
				ActorCharacterID: &bodyB.Character.ID,
			},
		})
	}))

	var delivered []string
	for range 2 {
		ev := readWSUntil(t, wsA, func(ev realtime.WireEvent) bool {
			return ev.Type == events.TypeNotificationCreated
		})
		require.Equal(t, realtime.AccountRoom(bodyA.Account.ID), ev.Room)
		require.NotEmpty(t, ev.ID)
		var payload events.NotificationCreated
		require.NoError(t, json.Unmarshal(ev.Data, &payload))
		require.NotNil(t, payload.Actor)
		require.Equal(t, "旁觀玩家", payload.Actor.Name)
		delivered = append(delivered, payload.Type)
	}
	require.ElementsMatch(t, []string{"party.application_accepted", "party.application_created"}, delivered)

	noMsgCtx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	_, _, err := wsB.Read(noMsgCtx)
	require.Error(t, err, "其他帳號不應收到他人通知")
}
