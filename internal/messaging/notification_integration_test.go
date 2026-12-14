//go:build integration

// 用途：messaging 模組整合測試（需要真的 PostgreSQL），驗證 Notify 偏好過濾與交易回滾、
// 觸發者角色讀時 JOIN、keyset 分頁、未讀數、異動時重驗 session、已讀、刪除、偏好更新與 7 天到期分批清理。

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
	return messagingEnvOn(newMessagingDB(t))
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

func messagingEnvOn(pool *db.Pool, tx db.TxRunner, logger *slog.Logger) *messagingEnv {
	clk := testkit.NewClock()
	idMod := identity.New(identity.Deps{
		Pool:             pool,
		Tx:               tx,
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

func (e *messagingEnv) createMemberPrincipal(t *testing.T, code, name string, jobClassID int16, level int) principal.Principal {
	t.Helper()
	res, err := e.id.CreateDevSession(context.Background(), principal.Principal{}, identity.CreateDevSessionInput{
		Code:       code,
		Name:       &name,
		JobClassID: &jobClassID,
		Level:      &level,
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

func TestPreferences_RejectGuestAndRevokedSession(t *testing.T) {
	env := newMessagingEnv(t)
	guest := env.createGuestPrincipal(t, "訪客", 100, 50)
	_, err := env.msg.GetPreferences(t.Context(), guest)
	testkit.RequireCode(t, err, "ACCESS_MEMBER_REQUIRED")
	_, err = env.msg.UpdatePreferences(t.Context(), guest, messaging.DefaultPreferences())
	testkit.RequireCode(t, err, "ACCESS_MEMBER_REQUIRED")
	stale := guest
	stale.Kind = principal.KindMember
	_, err = env.msg.UpdatePreferences(t.Context(), stale, messaging.DefaultPreferences())
	testkit.RequireCode(t, err, "ACCESS_MEMBER_REQUIRED")

	member := env.createMemberPrincipal(t, "PREFMEM", "會員", 100, 50)
	_, err = env.pool.Exec(t.Context(), `UPDATE identity.sessions SET current_character_id = NULL WHERE id = $1`, member.SessionID)
	require.NoError(t, err)
	_, err = env.msg.UpdatePreferences(t.Context(), member, messaging.DefaultPreferences())
	require.NoError(t, err)
	_, err = env.pool.Exec(t.Context(), `UPDATE identity.sessions SET revoked_at = $1 WHERE id = $2`, env.clk.Now(), member.SessionID)
	require.NoError(t, err)
	_, err = env.msg.UpdatePreferences(t.Context(), member, messaging.Preferences{})
	testkit.RequireCode(t, err, "ACCESS_SESSION_REQUIRED")
	got, err := env.msg.GetPreferences(t.Context(), member)
	require.NoError(t, err)
	require.Equal(t, messaging.DefaultPreferences(), got)

	var rows int
	require.NoError(t, env.pool.QueryRow(t.Context(), `SELECT count(*) FROM messaging.notification_preferences WHERE account_id = $1`, guest.AccountID).Scan(&rows))
	require.Zero(t, rows)
}

func TestNotificationMutations_RejectInactiveSession(t *testing.T) {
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
	for _, state := range []string{"revoked", "expired", "wrong-account"} {
		t.Run(state, func(t *testing.T) {
			pool, tx, logger := newMessagingDB(t)
			i := 0
			for name, mutate := range mutations {
				i++
				code := fmt.Sprintf("AUTH%d", i)
				t.Run(name, func(t *testing.T) {
					env := messagingEnvOn(pool, tx, logger)
					ctx := t.Context()
					login, err := env.id.CreateDevSession(ctx, principal.Principal{}, identity.CreateDevSessionInput{Code: code})
					require.NoError(t, err)
					stale, err := env.id.Resolve(ctx, login.Token)
					require.NoError(t, err)

					switch state {
					case "revoked":
						require.NoError(t, env.id.Logout(ctx, login.Token))
					case "expired":
						env.clk.Advance(31 * 24 * time.Hour)
					case "wrong-account":
						other := env.createMemberPrincipal(t, "X"+code, "其他會員"+code, 0, 50)
						stale.SessionID = other.SessionID
					}
					currentLogin, err := env.id.CreateDevSession(ctx, principal.Principal{}, identity.CreateDevSessionInput{Code: code})
					require.NoError(t, err)
					current, err := env.id.Resolve(ctx, currentLogin.Token)
					require.NoError(t, err)
					require.Equal(t, stale.AccountID, current.AccountID)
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
					before, err := env.msg.ListNotifications(ctx, current, page.Request[messaging.NotificationCursor]{Limit: 20})
					require.NoError(t, err)

					err = mutate(ctx, env.msg, stale, listed.Items[0].ID)
					testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)
					after, err := env.msg.ListNotifications(ctx, current, page.Request[messaging.NotificationCursor]{Limit: 20})
					require.NoError(t, err)
					require.Equal(t, before, after)
					require.NoError(t, mutate(ctx, env.msg, current, listed.Items[0].ID))
				})
			}
		})
	}
}

func TestNotify_PreferencesOutboxRollbackAndReadTimeJoin(t *testing.T) {
	env := newMessagingEnv(t)
	ctx := context.Background()

	recipient := env.createMemberPrincipal(t, "RECIP1", "收件人", 0, 50)
	actor := env.createMemberPrincipal(t, "ACTOR1", "原本名字", 100, 120)
	guest := env.createGuestPrincipal(t, "臨時訪客", 0, 15)

	t.Run("預設偏好寫入通知與 outbox，並反映角色改名後的最新資料", func(t *testing.T) {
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
		require.NotNil(t, pageRes.Items[0].Actor.Code)
		require.Equal(t, "ACTOR1", *pageRes.Items[0].Actor.Code)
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

	t.Run("關閉偏好後可關閉類型不寫入且不寫 outbox，不可關閉類型仍寫入", func(t *testing.T) {
		_, err := env.msg.UpdatePreferences(ctx, recipient, messaging.Preferences{
			PartyInvites:      false,
			ApplicationStatus: false,
			DiscordDM:         true,
			Marketing:         false,
		})
		require.NoError(t, err)

		beforeOutbox := countOutboxEvents(t, env.pool, realtime.AccountRoom(recipient.AccountID))
		beforeUnread, err := env.msg.CountUnreadNotifications(ctx, recipient)
		require.NoError(t, err)

		err = env.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
			return env.msg.Notify(ctx, tx, []messaging.Notification{
				{AccountID: recipient.AccountID, Type: messaging.NotifyPartyApplicationCreated},
				{AccountID: recipient.AccountID, Type: messaging.NotifyPartyApplicationAccepted},
				{AccountID: recipient.AccountID, Type: messaging.NotifyGuildJoinRequestReviewed},
				{AccountID: recipient.AccountID, Type: messaging.NotifyPartyMemberKicked},
			})
		})
		require.NoError(t, err)

		afterUnread, err := env.msg.CountUnreadNotifications(ctx, recipient)
		require.NoError(t, err)
		require.Equal(t, beforeUnread+1, afterUnread)
		require.Equal(t, beforeOutbox+1, countOutboxEvents(t, env.pool, realtime.AccountRoom(recipient.AccountID)))

		// 全部被過濾時不寫入也不入 outbox。
		err = env.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
			return env.msg.Notify(ctx, tx, []messaging.Notification{
				{AccountID: recipient.AccountID, Type: messaging.NotifyPartyMemberLeft},
			})
		})
		require.NoError(t, err)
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
		require.Equal(t, string(messaging.NotifyPartyClosed), pageRes.Items[0].Type)
		require.Nil(t, pageRes.Items[0].Actor)
	})
}

func TestNotifications_PaginationReadDeletePreferencesAndRetention(t *testing.T) {
	env := newMessagingEnv(t)
	ctx := context.Background()

	userA := env.createMemberPrincipal(t, "USERA1", "玩家A", 0, 20)
	userB := env.createMemberPrincipal(t, "USERB1", "玩家B", 0, 20)

	// 尚未設定偏好時 GetPreferences 回傳預設且不寫入資料表。
	prefs, err := env.msg.GetPreferences(ctx, userA)
	require.NoError(t, err)
	require.Equal(t, messaging.DefaultPreferences(), prefs)
	var prefRows int
	require.NoError(t, env.pool.QueryRow(ctx, `SELECT COUNT(*) FROM messaging.notification_preferences WHERE account_id = $1`, userA.AccountID).Scan(&prefRows))
	require.Equal(t, 0, prefRows)

	// 寫入 5 筆通知：第 1、2 筆同時間，驗證 (created_at DESC, id DESC) keyset 分頁穩定。
	t0 := env.clk.Now()
	err = env.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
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
				{AccountID: userA.AccountID, Type: messaging.NotifyPartyStatusChanged, Data: map[string]int{"seq": seq}},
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
