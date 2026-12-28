//go:build integration

// 用途：messaging 模組整合測試（需要真的 PostgreSQL），驗證 Notify 送達與交易回滾、
// 觸發者角色讀時 JOIN、keyset 分頁、未讀數、異動時重驗帳號狀態、已讀、刪除與 7 天到期分批清理。

package messaging_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	catalogdata "github.com/tian841224/oneshort-backend/db/catalog"
	"github.com/tian841224/oneshort-backend/internal/catalog"
	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

type messagingEnv struct {
	pool *db.Pool
	tx   db.TxRunner
	clk  *testkit.Clock
	id   *identity.Module
	msg  *messaging.Module
}

func newMessagingEnv(t *testing.T) *messagingEnv {
	t.Helper()
	pool, tx, logger := newMessagingDB(t)
	return messagingEnvOn(t, pool, tx, logger)
}

func newMessagingDB(t *testing.T) (*db.Pool, db.TxRunner, *slog.Logger) {
	t.Helper()
	pool := testkit.NewDB(t)
	tx := db.NewRunner(pool, db.Hooks{})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	cat := catalog.New(catalog.Deps{Pool: pool, Tx: tx, Logger: logger})
	seed, err := catalogdata.Load()
	require.NoError(t, err)
	_, err = cat.SeedCatalog(context.Background(), seed)
	require.NoError(t, err)
	return pool, tx, logger
}

func messagingEnvOn(t *testing.T, pool *db.Pool, tx db.TxRunner, logger *slog.Logger) *messagingEnv {
	t.Helper()
	clk := testkit.NewClock()
	idMod := identity.New(identity.Deps{
		Pool:             pool,
		Tx:               tx,
		Redis:            testkit.NewRedis(t),
		Clock:            clk,
		Logger:           logger,
		PINPepper:        "test-pepper",
		AllowDevSessions: true,
	})
	msgMod := messaging.New(messaging.Deps{
		Sessions: idMod,
		Pool:     pool,
		Tx:       tx,
		Outbox:   outbox.NewWriter(clk),
		Clock:    clk,
		Logger:   logger,
	})
	return &messagingEnv{pool: pool, tx: tx, clk: clk, id: idMod, msg: msgMod}
}

func (e *messagingEnv) createMemberPrincipal(t *testing.T, accountName, name string, jobClassID int16, level int) principal.Principal {
	t.Helper()
	res, err := e.id.CreateDevSession(context.Background(), principal.Principal{}, identity.CreateDevSessionInput{
		AccountName: accountName,
		Name:        &name,
		JobClassID:  &jobClassID,
		Level:       &level,
	})
	require.NoError(t, err)
	p, err := e.id.Resolve(context.Background(), res.Token)
	require.NoError(t, err)
	require.True(t, p.HasSession())
	return p
}

func (e *messagingEnv) createGuestPrincipal(t *testing.T, name string, jobClassID int16, level int) principal.Principal {
	t.Helper()
	res, err := e.id.CreateGuest(context.Background(), principal.Principal{}, identity.CreateGuestInput{
		Name:       name,
		JobClassID: jobClassID,
		Level:      level,
	})
	require.NoError(t, err)
	p, err := e.id.Resolve(context.Background(), res.Token)
	require.NoError(t, err)
	require.True(t, p.HasSession())
	return p
}

func countOutboxEvents(t *testing.T, pool *db.Pool, room string) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM platform.outbox_events WHERE room = $1`, room).Scan(&n))
	return n
}

func TestNotify_DeliversAllTypesDespiteLegacyPreferences(t *testing.T) {
	env := newMessagingEnv(t)
	ctx := t.Context()
	member := env.createMemberPrincipal(t, "PREFMEM", "會員", 100, 50)
	guest := env.createGuestPrincipal(t, "訪客", 100, 50)
	other := env.createMemberPrincipal(t, "OTHER", "其他玩家", 100, 50)
	_, err := env.pool.Exec(ctx, `INSERT INTO messaging.notification_preferences
		(account_id, party_invites, application_status, updated_at)
		VALUES ($1, false, false, $3), ($2, false, false, $3)`, member.AccountID, guest.AccountID, env.clk.Now())
	require.NoError(t, err)
	types := []string{
		"party.application_accepted", "party.application_rejected", "party.application_auto_cancelled",
		"guild.join_request_reviewed", "party.application_created", "party.member_joined", "party.member_left",
		"party.member_kicked", "party.member_removed", "party.closed", "party.idle_warning",
	}
	recipients := []principal.Principal{member, guest}
	var notes []messaging.Notification
	for _, p := range recipients {
		for _, typ := range types {
			notes = append(notes, messaging.Notification{AccountID: p.AccountID, Type: messaging.NotificationType(typ)})
		}
	}
	require.NoError(t, env.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		return env.msg.Notify(ctx, tx, notes)
	}))
	for _, p := range recipients {
		unread, err := env.msg.CountUnreadNotifications(ctx, p)
		require.NoError(t, err)
		require.Equal(t, int64(len(types)), unread)
		list, err := env.msg.ListNotifications(ctx, p, page.Request[messaging.NotificationCursor]{Limit: 20})
		require.NoError(t, err)
		var got []string
		for _, item := range list.Items {
			got = append(got, string(item.Type))
		}
		require.ElementsMatch(t, types, got)
		var delivered []string
		require.NoError(t, env.pool.QueryRow(ctx, `SELECT array_agg(e.data->>'type')
			FROM platform.outbox_events e JOIN messaging.notifications n ON e.data->>'notification_id'=n.id::text
			WHERE e.type='notification.created' AND e.room=$1 AND n.account_id=$2`,
			realtime.AccountRoom(p.AccountID), p.AccountID).Scan(&delivered))
		require.ElementsMatch(t, types, delivered)
	}
	unread, err := env.msg.CountUnreadNotifications(ctx, other)
	require.NoError(t, err)
	require.Zero(t, unread)
	require.Zero(t, countOutboxEvents(t, env.pool, realtime.AccountRoom(other.AccountID)))
}

// 資料庫可能還有已停用類型的通知，在保留期限內仍要能讀取。
func TestListNotifications_RetiredTypeStaysReadable(t *testing.T) {
	env := newMessagingEnv(t)
	ctx := t.Context()
	member := env.createMemberPrincipal(t, "RETIRED", "收件人", 100, 50)
	_, err := env.pool.Exec(ctx, `INSERT INTO messaging.notifications (id, account_id, type, data, created_at)
		VALUES ($1, $2, 'chat.mentioned', '{"party_id":null}', $3)`, uuid.Must(uuid.NewV7()), member.AccountID, env.clk.Now())
	require.NoError(t, err)
	list, err := env.msg.ListNotifications(ctx, member, page.Request[messaging.NotificationCursor]{Limit: 20})
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	require.Equal(t, "chat.mentioned", string(list.Items[0].Type))
	require.JSONEq(t, `{"party_id":null}`, string(list.Items[0].Data))
	unread, err := env.msg.CountUnreadNotifications(ctx, member)
	require.NoError(t, err)
	require.Equal(t, int64(1), unread)
}

func TestNotify_IndependentOfPreferenceTable(t *testing.T) {
	env := newMessagingEnv(t)
	ctx := t.Context()
	member := env.createMemberPrincipal(t, "PREFLESS", "收件人", 100, 50)
	_, err := env.pool.Exec(ctx, "ALTER TABLE messaging.notification_preferences RENAME TO unused_preferences")
	require.NoError(t, err)
	require.NoError(t, env.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		return env.msg.Notify(ctx, tx, []messaging.Notification{
			{AccountID: member.AccountID, Type: messaging.NotifyPartyMemberLeft},
		})
	}))
	list, err := env.msg.ListNotifications(ctx, member, page.Request[messaging.NotificationCursor]{Limit: 10})
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	require.Equal(t, messaging.NotifyPartyMemberLeft, list.Items[0].Type)
	require.Equal(t, 1, countOutboxEvents(t, env.pool, realtime.AccountRoom(member.AccountID)))
}

// 請求通過登入檢查後，帳號才結束或由訪客升級為會員時，寫入交易仍要拒絕舊身分。
func TestNotificationMutations_RejectStaleIdentity(t *testing.T) {
	mutations := map[string]func(context.Context, *messaging.Module, principal.Principal, uuid.UUID) error{
		"mark-one": func(ctx context.Context, m *messaging.Module, p principal.Principal, id uuid.UUID) error {
			_, err := m.MarkNotificationRead(ctx, p, id)
			return err
		},
		"mark-all": func(ctx context.Context, m *messaging.Module, p principal.Principal, _ uuid.UUID) error {
			_, err := m.MarkAllNotificationsRead(ctx, p)
			return err
		},
		"delete-one": func(ctx context.Context, m *messaging.Module, p principal.Principal, id uuid.UUID) error {
			return m.DeleteNotification(ctx, p, id)
		},
		"delete-read": func(ctx context.Context, m *messaging.Module, p principal.Principal, _ uuid.UUID) error {
			return m.DeleteReadNotifications(ctx, p, messaging.DeleteStatusRead)
		},
	}
	for _, state := range []string{"ended", "upgraded"} {
		t.Run(state, func(t *testing.T) {
			pool, tx, logger := newMessagingDB(t)
			i := 0
			for name, mutate := range mutations {
				i++
				accountName := fmt.Sprintf("AUTH%d", i)
				t.Run(name, func(t *testing.T) {
					env := messagingEnvOn(t, pool, tx, logger)
					ctx := t.Context()
					login, err := env.id.CreateDevSession(ctx, principal.Principal{}, identity.CreateDevSessionInput{AccountName: accountName})
					require.NoError(t, err)
					current, err := env.id.Resolve(ctx, login.Token)
					require.NoError(t, err)
					require.NoError(t, env.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
						return env.msg.Notify(ctx, tx, []messaging.Notification{
							{AccountID: current.AccountID, Type: messaging.NotifyPartyClosed, Data: map[string]string{"reason": "EMPTY"}},
							{AccountID: current.AccountID, Type: messaging.NotifyPartyClosed, Data: map[string]string{"reason": "LEADER_CLOSED"}},
						})
					}))
					listed, err := env.msg.ListNotifications(ctx, current, page.Request[messaging.NotificationCursor]{Limit: 20})
					require.NoError(t, err)
					require.Len(t, listed.Items, 2)
					_, err = env.msg.MarkNotificationRead(ctx, current, listed.Items[1].ID)
					require.NoError(t, err)
					snapshot := func() (rows string) {
						require.NoError(t, env.pool.QueryRow(ctx, `SELECT coalesce(json_agg(n ORDER BY n.id)::text, '')
							FROM messaging.notifications n WHERE n.account_id = $1`, current.AccountID).Scan(&rows))
						return rows
					}
					before := snapshot()
					stale := current
					setMergedInto := func(target *uuid.UUID) {
						_, err := env.pool.Exec(ctx, `UPDATE identity.accounts SET merged_into = $2 WHERE id = $1`, current.AccountID, target)
						require.NoError(t, err)
					}
					switch state {
					case "ended":
						other := env.createMemberPrincipal(t, "X"+accountName, "其他會員"+accountName, 0, 50)
						setMergedInto(&other.AccountID)
					case "upgraded":
						stale.Kind = principal.KindGuest
					}

					err = mutate(ctx, env.msg, stale, listed.Items[0].ID)
					testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)
					require.Equal(t, before, snapshot())
					setMergedInto(nil)
					require.NoError(t, mutate(ctx, env.msg, current, listed.Items[0].ID))
				})
			}
		})
	}
}

func TestNotify_OutboxRollbackAndReadTimeJoin(t *testing.T) {
	env := newMessagingEnv(t)
	ctx := context.Background()

	recipient := env.createMemberPrincipal(t, "RECIP1", "收件人", 0, 50)
	actor := env.createMemberPrincipal(t, "ACTOR1", "原本名字", 100, 120)
	guest := env.createGuestPrincipal(t, "臨時訪客", 0, 15)

	t.Run("寫入通知與 outbox，並反映角色改名後的最新資料", func(t *testing.T) {
		partyID := uuid.Must(uuid.NewV7())
		err := env.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
			return env.msg.Notify(ctx, tx, []messaging.Notification{
				{
					AccountID:        recipient.AccountID,
					Type:             messaging.NotifyPartyMemberJoined,
					Data:             map[string]any{"party_id": partyID},
					ActorCharacterID: &actor.CharacterID,
				},
			})
		})
		require.NoError(t, err)
		require.Equal(t, 1, countOutboxEvents(t, env.pool, realtime.AccountRoom(recipient.AccountID)))

		// outbox payload 應含 notification.created 與觸發當下的角色資訊。
		var evType string
		var rawPayload []byte
		require.NoError(t, env.pool.QueryRow(ctx,
			`SELECT type, data FROM platform.outbox_events WHERE room = $1 ORDER BY id DESC LIMIT 1`,
			realtime.AccountRoom(recipient.AccountID)).Scan(&evType, &rawPayload))
		require.Equal(t, events.TypeNotificationCreated, evType)
		var ev events.NotificationCreated
		require.NoError(t, json.Unmarshal(rawPayload, &ev))
		require.Equal(t, "party.member_joined", ev.Type)
		require.NotNil(t, ev.Actor)
		require.Equal(t, "原本名字", ev.Actor.Name)
		var actorCode string
		require.NoError(t, env.pool.QueryRow(ctx, `SELECT player_code FROM identity.characters WHERE id=$1`, actor.CharacterID).Scan(&actorCode))
		require.Equal(t, &actorCode, ev.Actor.PlayerCode)

		// 觸發者改名與升級後，讀取通知列表立即回傳最新角色資料。
		newName := "改名大神"
		newLevel := 180
		_, err = env.id.UpdateCharacter(ctx, actor, identity.UpdateCharacterInput{
			CharacterID: actor.CharacterID,
			Name:        opt.Of(newName),
			Level:       opt.Of(newLevel),
		})
		require.NoError(t, err)

		pageRes, err := env.msg.ListNotifications(ctx, recipient, page.Request[messaging.NotificationCursor]{Limit: 20})
		require.NoError(t, err)
		require.Len(t, pageRes.Items, 1)
		require.NotNil(t, pageRes.Items[0].Actor)
		require.Equal(t, "改名大神", pageRes.Items[0].Actor.Name)
		require.Equal(t, int16(180), pageRes.Items[0].Actor.Level)
		require.NotNil(t, pageRes.Items[0].Actor.PlayerCode)
		var playerCode string
		require.NoError(t, env.pool.QueryRow(ctx, `SELECT player_code FROM identity.characters WHERE id=$1`, actor.CharacterID).Scan(&playerCode))
		require.Equal(t, playerCode, *pageRes.Items[0].Actor.PlayerCode)
	})

	t.Run("交易回滾時通知與 outbox 皆不得留存", func(t *testing.T) {
		beforeUnread, err := env.msg.CountUnreadNotifications(ctx, recipient)
		require.NoError(t, err)
		beforeOutbox := countOutboxEvents(t, env.pool, realtime.AccountRoom(recipient.AccountID))

		sentinel := errors.New("強制回滾")
		err = env.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
			if err := env.msg.Notify(ctx, tx, []messaging.Notification{
				{AccountID: recipient.AccountID, Type: messaging.NotifyPartyClosed, Data: map[string]any{"close_reason": "LEADER_CLOSED"}},
			}); err != nil {
				return err
			}
			return sentinel
		})
		require.ErrorIs(t, err, sentinel)

		afterUnread, err := env.msg.CountUnreadNotifications(ctx, recipient)
		require.NoError(t, err)
		require.Equal(t, beforeUnread, afterUnread)
		require.Equal(t, beforeOutbox, countOutboxEvents(t, env.pool, realtime.AccountRoom(recipient.AccountID)))
	})

	t.Run("舊偏好關閉的類型單獨送出也會寫入通知與事件", func(t *testing.T) {
		_, err := env.pool.Exec(ctx, `INSERT INTO messaging.notification_preferences
			(account_id, party_invites, updated_at) VALUES ($1, false, $2)`, recipient.AccountID, env.clk.Now())
		require.NoError(t, err)
		beforeOutbox := countOutboxEvents(t, env.pool, realtime.AccountRoom(recipient.AccountID))
		beforeUnread, err := env.msg.CountUnreadNotifications(ctx, recipient)
		require.NoError(t, err)
		err = env.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
			return env.msg.Notify(ctx, tx, []messaging.Notification{
				{AccountID: recipient.AccountID, Type: messaging.NotifyPartyMemberLeft},
			})
		})
		require.NoError(t, err)
		afterUnread, err := env.msg.CountUnreadNotifications(ctx, recipient)
		require.NoError(t, err)
		require.Equal(t, beforeUnread+1, afterUnread)
		require.Equal(t, beforeOutbox+1, countOutboxEvents(t, env.pool, realtime.AccountRoom(recipient.AccountID)))
	})

	t.Run("觸發者訪客帳號被清除後通知保留且 actor 變為 null", func(t *testing.T) {
		err := env.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
			return env.msg.Notify(ctx, tx, []messaging.Notification{
				{
					AccountID:        recipient.AccountID,
					Type:             messaging.NotifyPartyClosed,
					ActorCharacterID: &guest.CharacterID,
				},
			})
		})
		require.NoError(t, err)

		_, err = env.pool.Exec(ctx, `DELETE FROM identity.accounts WHERE id = $1`, guest.AccountID)
		require.NoError(t, err)

		pageRes, err := env.msg.ListNotifications(ctx, recipient, page.Request[messaging.NotificationCursor]{Limit: 1})
		require.NoError(t, err)
		require.Len(t, pageRes.Items, 1)
		require.Equal(t, messaging.NotifyPartyClosed, pageRes.Items[0].Type)
		require.Nil(t, pageRes.Items[0].Actor)
	})
}

func TestNotifications_PaginationReadDeleteAndRetention(t *testing.T) {
	env := newMessagingEnv(t)
	ctx := context.Background()

	userA := env.createMemberPrincipal(t, "USERA1", "玩家A", 0, 20)
	userB := env.createMemberPrincipal(t, "USERB1", "玩家B", 0, 20)

	// 寫入 5 筆通知：第 1、2 筆同時間，驗證 (created_at DESC, id DESC) keyset 分頁穩定。
	t0 := env.clk.Now()
	err := env.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		return env.msg.Notify(ctx, tx, []messaging.Notification{
			{AccountID: userA.AccountID, Type: messaging.NotifyPartyClosed, Data: map[string]int{"seq": 1}},
			{AccountID: userA.AccountID, Type: messaging.NotifyPartyClosed, Data: map[string]int{"seq": 2}},
		})
	})
	require.NoError(t, err)

	for seq := 3; seq <= 5; seq++ {
		env.clk.Advance(time.Minute)
		err = env.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
			return env.msg.Notify(ctx, tx, []messaging.Notification{
				{AccountID: userA.AccountID, Type: messaging.NotifyPartyIdleWarning, Data: map[string]int{"seq": seq}},
			})
		})
		require.NoError(t, err)
	}
	// userB 也建一筆通知，確保跨帳號隔離。
	err = env.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		return env.msg.Notify(ctx, tx, []messaging.Notification{
			{AccountID: userB.AccountID, Type: messaging.NotifyPartyClosed},
		})
	})
	require.NoError(t, err)

	unreadA, err := env.msg.CountUnreadNotifications(ctx, userA)
	require.NoError(t, err)
	require.Equal(t, int64(5), unreadA)

	var prefRows int
	require.NoError(t, env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM messaging.notification_preferences WHERE account_id = $1`, userA.AccountID).Scan(&prefRows))
	require.Zero(t, prefRows)

	// 以 limit=2 走完 3 頁，不漏不重複。
	var collected []messaging.NotificationItem
	var cursor *string
	for {
		req, err := page.NewRequest[messaging.NotificationCursor](intPtr(2), cursor)
		require.NoError(t, err)
		res, err := env.msg.ListNotifications(ctx, userA, req)
		require.NoError(t, err)
		collected = append(collected, res.Items...)
		if res.NextCursor == nil {
			break
		}
		cursor = res.NextCursor
	}
	require.Len(t, collected, 5)
	seen := make(map[uuid.UUID]struct{}, 5)
	for _, it := range collected {
		seen[it.ID] = struct{}{}
	}
	require.Len(t, seen, 5)

	// 跨帳號標記與刪除必須回 404。
	_, err = env.msg.MarkNotificationRead(ctx, userB, collected[0].ID)
	testkit.RequireCode(t, err, messaging.ErrNotificationNotFound.Code)
	err = env.msg.DeleteNotification(ctx, userB, collected[0].ID)
	testkit.RequireCode(t, err, messaging.ErrNotificationNotFound.Code)

	// 標記單筆已讀（含並發），第二次重呼叫應保留第一次的 read_at。
	env.clk.Advance(time.Minute)
	firstReadAt := env.clk.Now().UTC()
	marked, err := env.msg.MarkNotificationRead(ctx, userA, collected[0].ID)
	require.NoError(t, err)
	require.NotNil(t, marked.ReadAt)
	require.True(t, marked.ReadAt.Equal(firstReadAt))

	env.clk.Advance(time.Minute)
	markedAgain, err := env.msg.MarkNotificationRead(ctx, userA, collected[0].ID)
	require.NoError(t, err)
	require.NotNil(t, markedAgain.ReadAt)
	require.True(t, markedAgain.ReadAt.Equal(firstReadAt))

	// 並發標記第 2 筆已讀應皆成功。
	errs := testkit.RunConcurrently(4, func(_ int) error {
		_, err := env.msg.MarkNotificationRead(ctx, userA, collected[1].ID)
		return err
	})
	for _, e := range errs {
		require.NoError(t, e)
	}

	// 全部標記已讀應只更新剩下的 3 筆，且不影響 userB。
	updatedCount, err := env.msg.MarkAllNotificationsRead(ctx, userA)
	require.NoError(t, err)
	require.Equal(t, int64(3), updatedCount)
	unreadA, err = env.msg.CountUnreadNotifications(ctx, userA)
	require.NoError(t, err)
	require.Equal(t, int64(0), unreadA)
	unreadB, err := env.msg.CountUnreadNotifications(ctx, userB)
	require.NoError(t, err)
	require.Equal(t, int64(1), unreadB)

	// 刪除單筆、再新增 1 筆未讀，接著只刪除已讀通知，應保留那筆未讀。
	require.NoError(t, env.msg.DeleteNotification(ctx, userA, collected[4].ID))
	// 讓 userA 的未讀通知落在 t0 + 6 分鐘（userB 在 t0 + 3 分鐘），
	// 7 天清理測試把時鐘推進到 t0 + 7 天 + 4 分鐘時，t0 的 550 筆與 userB 的未讀通知都會到期，userA 這筆保留。
	env.clk.Set(t0.Add(6 * time.Minute))
	require.NoError(t, env.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		return env.msg.Notify(ctx, tx, []messaging.Notification{
			{AccountID: userA.AccountID, Type: messaging.NotifyPartyIdleWarning},
		})
	}))
	require.NoError(t, env.msg.DeleteReadNotifications(ctx, userA, messaging.DeleteStatusRead))
	remaining, err := env.msg.ListNotifications(ctx, userA, page.Request[messaging.NotificationCursor]{Limit: 20})
	require.NoError(t, err)
	require.Len(t, remaining.Items, 1)
	require.Nil(t, remaining.Items[0].ReadAt)

	// 7 天保留清除：準備超過 500 筆（測試分批），並驗證未到 7 天者保留。
	expiredTime := t0.UTC()
	var ids []uuid.UUID
	var accountIDs []uuid.UUID
	var types []string
	var datas [][]byte
	var createdAts []time.Time
	for i := 0; i < 550; i++ {
		ids = append(ids, uuid.Must(uuid.NewV7()))
		accountIDs = append(accountIDs, userA.AccountID)
		types = append(types, string(messaging.NotifyPartyClosed))
		datas = append(datas, []byte(`{}`))
		createdAts = append(createdAts, expiredTime)
	}
	_, err = env.pool.Exec(ctx, `
		INSERT INTO messaging.notifications (id, account_id, type, data, created_at)
		SELECT unnest($1::uuid[]), unnest($2::uuid[]), unnest($3::text[]), unnest($4::jsonb[]), unnest($5::timestamptz[])`,
		ids, accountIDs, types, datas, createdAts)
	require.NoError(t, err)

	// 推進時鐘到 t0 + 7 天 + 4 分鐘：t0 的 550 筆與 userB（t0 + 3 分鐘）皆到期被刪，userA（t0 + 6 分鐘）未過期保留。
	env.clk.Set(t0.Add(messaging.NotificationRetention + 4*time.Minute))
	purged, err := env.msg.PurgeExpiredNotifications(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(551), purged)

	afterA, err := env.msg.CountUnreadNotifications(ctx, userA)
	require.NoError(t, err)
	require.Equal(t, int64(1), afterA)
	afterB, err := env.msg.CountUnreadNotifications(ctx, userB)
	require.NoError(t, err)
	require.Equal(t, int64(0), afterB)
}

func intPtr(v int) *int { return &v }

var _ clock.Clock = (*testkit.Clock)(nil)
