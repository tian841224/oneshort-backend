//go:build integration

// 用途：驗證訪客離隊沿用原交易，重試不重複移出，會員的席位與看房授權不受影響。

package party_test

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/catalog"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func newPartyTestModule(t *testing.T, pool *db.Pool, runner db.TxRunner, clk *testkit.Clock) *party.Module {
	t.Helper()
	return party.New(newPartyTestDeps(t, pool, runner, clk))
}

func newPartyTestDeps(t *testing.T, pool *db.Pool, runner db.TxRunner, clk *testkit.Clock) party.Deps {
	t.Helper()
	writer := outbox.NewWriter(clk)
	keys, err := crypto.ParseKeyring("test:" + base64.StdEncoding.EncodeToString(make([]byte, 32)))
	require.NoError(t, err)
	logger := slog.Default()
	return party.Deps{
		Pool: pool, Tx: runner, Clock: clk, Outbox: writer, PasswordKeys: keys,
		Catalog:   catalog.New(catalog.Deps{Pool: pool, Tx: runner, Logger: logger}),
		Identity:  identity.New(identity.Deps{Pool: pool, Tx: runner, Clock: clk, Logger: logger}),
		Messaging: messaging.New(messaging.Deps{Pool: pool, Tx: runner, Clock: clk, Outbox: writer}),
		Limiter:   ratelimit.New(nil, clk, logger, ratelimit.Hooks{}),
	}
}

func TestGuestExpiry_AccountScopeAndRetries(t *testing.T) {
	ctx := t.Context()
	pool := testkit.NewDB(t)
	runner := db.NewRunner(pool, db.Hooks{})
	clk := testkit.NewClock()
	now := clk.Now()
	m := newPartyTestModule(t, pool, runner, clk)

	guest, member := uuid.New(), uuid.New()
	a, b := uuid.New(), uuid.New()
	lead, player := uuid.New(), uuid.New()
	main, room, pending := uuid.New(), uuid.New(), uuid.New()
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO catalog.job_classes(id,name) VALUES (100,'戰士')`)
	exec(`INSERT INTO identity.accounts(id,kind,created_at,guest_expired_at) VALUES ($1,'GUEST',$3,$3),($2,'MEMBER',$3,NULL)`, guest, member, now)
	exec(`INSERT INTO identity.characters(id,account_id,name,job_class_id,level,is_primary,created_at,updated_at)
  VALUES ($1,$2,'訪客',100,60,true,$5,$5),($3,$4,'會員',100,60,true,$5,$5)`, a, guest, b, member, now)
	q := sqlcgen.New(pool)
	name := "測試"
	for _, id := range []uuid.UUID{main, room, pending} {
		require.NoError(t, q.InsertParty(ctx, sqlcgen.InsertPartyParams{
			ID: id, Kind: "QUICK", Scope: "PUBLIC", Timing: "IMMEDIATE", Type: "BOSS", TargetCustomName: &name, Title: "招募",
			AllowUnlinked: true, RequiresApproval: id == pending, Status: "RECRUITING", LastActivityAt: now, ActiveUntil: now.Add(time.Hour), Revision: 1, CreatedAt: now,
		}))
	}
	for i, id := range []uuid.UUID{lead, player} {
		require.NoError(t, q.InsertSlot(ctx, sqlcgen.InsertSlotParams{ID: id, PartyID: main, SlotOrder: int16(i + 1), JobClassIds: []int16{}}))
	}
	// 模擬建隊主機的時間稍快，離隊與取消時間仍須合理。
	joined := now.Add(time.Second)
	guestSeat, memberSeat := uuid.New(), uuid.New()
	require.NoError(t, q.InsertLeaderMember(ctx, sqlcgen.InsertLeaderMemberParams{ID: guestSeat, PartyID: main, SlotID: &lead, CharacterID: &a, Exclusive: true, JoinedAt: joined}))
	require.NoError(t, q.InsertMember(ctx, sqlcgen.InsertMemberParams{ID: memberSeat, PartyID: main, SlotID: &player, CharacterID: &b, Exclusive: true, JoinedAt: joined}))
	for _, id := range []uuid.UUID{a, b} {
		require.NoError(t, q.InsertApplication(ctx, sqlcgen.InsertApplicationParams{ID: uuid.New(), PartyID: pending, CharacterID: id, CreatedAt: joined}))
	}
	exec(`UPDATE party.parties SET requires_password=true,password_ciphertext='test' WHERE id=$1`, room)
	exec(`INSERT INTO party.party_visitors(party_id,character_id,password_verified,entered_at)
   VALUES ($1,$2,true,$4),($1,$3,true,$4)`, room, a, b, now)
	exec(`INSERT INTO party.party_password_grants(party_id,account_id,granted_at,expires_at)
   VALUES ($1,$2,$4,$5),($1,$3,$4,$5)`, room, guest, member, now, now.Add(time.Hour))

	expire := func(accountID uuid.UUID, expected bool, expectedCancelled int, rollback error) {
		t.Helper()
		err := runner.Run(ctx, func(ctx context.Context, tx db.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT id FROM identity.accounts WHERE id=$1 FOR NO KEY UPDATE`, accountID); err != nil {
				return err
			}
			left, cancelled, err := m.OnGuestExpired(ctx, tx, accountID)
			if err != nil {
				return err
			}
			require.Equal(t, expected, left)
			require.Equal(t, expectedCancelled, cancelled)
			return rollback
		})
		require.ErrorIs(t, err, rollback)
	}
	expire(member, false, 0, nil)
	expire(guest, true, 1, errors.New("回滾"))
	expire(guest, true, 1, nil)
	expire(guest, false, 0, nil)

	var intact bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT
   EXISTS (SELECT 1 FROM party.party_members WHERE party_id=$1 AND id=$2 AND role='LEADER' AND left_at IS NULL)
   AND EXISTS (SELECT 1 FROM party.party_members WHERE party_id=$1 AND id=$3 AND left_at=$4 AND leave_reason='GUEST_EXPIRED'
     AND member_count_at_leave=2 AND left_revision=2)
   AND (SELECT revision FROM party.parties WHERE id=$1)=2
   AND (SELECT count(*) FROM platform.outbox_events WHERE type='party.member_left')=1
   AND (SELECT count(*) FROM platform.outbox_events WHERE type='subscription.revoked')=2
   AND NOT EXISTS (SELECT 1 FROM messaging.notifications)`, main, memberSeat, guestSeat, joined).Scan(&intact))
	require.True(t, intact)
	for _, tc := range []struct {
		account, character uuid.UUID
		keep               bool
	}{{guest, a, false}, {member, b, true}} {
		var visit, grant, waiting bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT
    EXISTS (SELECT 1 FROM party.party_visitors WHERE party_id=$1 AND character_id=$2 AND password_verified),
    EXISTS (SELECT 1 FROM party.party_password_grants WHERE party_id=$1 AND account_id=$3),
    EXISTS (SELECT 1 FROM party.party_applications WHERE party_id=$4 AND character_id=$2 AND status='PENDING')`, room, tc.character, tc.account, pending).Scan(&visit, &grant, &waiting))
		require.Equal(t, tc.keep, visit)
		require.Equal(t, tc.keep, grant)
		require.Equal(t, tc.keep, waiting)
	}
	var cancelled bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT status='CANCELLED' AND cancel_reason='GUEST_EXPIRED' AND decided_at=created_at
  FROM party.party_applications WHERE party_id=$1 AND character_id=$2`, pending, a).Scan(&cancelled))
	require.True(t, cancelled)
}
