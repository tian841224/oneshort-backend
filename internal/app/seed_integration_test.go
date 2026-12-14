//go:build integration

// 用途：從命令列寫入示範資料，確認重跑只補缺的隊伍，並保留現有操作。

package app_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func newDemoServer(t *testing.T) identityServer {
	t.Helper()
	s := newIdentityServer(t)
	t.Setenv("APP_ENV", "demo")
	t.Setenv("DB_URL", s.pool.Config().ConnString())
	t.Setenv("PIN_PEPPER", testPINPepper)
	return s
}

func seedDemo(t *testing.T, created int) {
	t.Helper()
	var out, stderr bytes.Buffer
	require.Equal(t, 0, app.Main([]string{"seed"}, &out, &stderr), stderr.String())
	require.Contains(t, out.String(), fmt.Sprintf("parties=%d", created))
}

func TestSeedCLI_ReplacesOnlyClosedDemoParties(t *testing.T) {
	s := newDemoServer(t)
	ctx := t.Context()
	seedDemo(t, 2)

	var quick, scheduled uuid.UUID
	var started time.Time
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT id, created_at FROM party.parties
        WHERE kind='QUICK' AND scope='PUBLIC' AND timing='IMMEDIATE' AND status='RECRUITING'
          AND NOT requires_password AND NOT requires_approval AND allow_unlinked`).Scan(&quick, &started))
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT id FROM party.parties
        WHERE kind='STANDARD' AND scope='PUBLIC' AND timing='SCHEDULED' AND status='RECRUITING'
          AND scheduled_at = created_at + interval '24 hours'
          AND requires_approval AND NOT requires_password AND allow_unlinked`).Scan(&scheduled))
	// CLI 使用系統時鐘，測試伺服器從建隊時間開始操作。
	s.clk.Set(started.Add(time.Minute))
	admin := s.quickLoginMember(t, "ADMIN01", 200)
	member := s.quickLoginMember(t, "DEMO01", 160)
	for id, leader := range map[uuid.UUID]partyActor{quick: admin, scheduled: member} {
		room := s.partyDetail(t, leader, id)
		require.True(t, room.Viewer.IsManager)
		require.Len(t, room.Slots, 6)
		require.Equal(t, leader.characterID, room.Slots[0].Member.Character.ID)
		require.Equal(t, "LEADER", room.Slots[0].Member.Role)
		require.Nil(t, room.Slots[1].Member)
		require.Equal(t, 1, s.outboxCount(t, "parties.changed", id))
	}

	s.patchParty(t, member, scheduled, `{"title":"隊長已經改名","hidden":true}`, 200)
	s.disbandParty(t, admin, quick, http.StatusNoContent)
	seedDemo(t, 1)
	var nextQuick uuid.UUID
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT id FROM party.parties WHERE kind='QUICK' AND status='RECRUITING'`).Scan(&nextQuick))
	require.NotEqual(t, quick, nextQuick)
	var count int
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT count(*) FROM party.parties WHERE id=$1
        AND status='HIDDEN' AND title='隊長已經改名' AND revision=2`, scheduled).Scan(&count))
	require.Equal(t, 1, count)
	require.Equal(t, "CLOSED", s.partyDetail(t, admin, quick).Status)

	s.disbandParty(t, member, scheduled, http.StatusNoContent)
	seedDemo(t, 1)
	seedDemo(t, 0)
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT count(*) FROM party.parties`).Scan(&count))
	require.Equal(t, 4, count)
	require.Equal(t, "CLOSED", s.partyDetail(t, member, scheduled).Status)
	require.Equal(t, 1, s.outboxCount(t, "parties.changed", nextQuick))
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT count(*) FROM party.parties
        WHERE id<>$1 AND timing='SCHEDULED' AND status='RECRUITING'`, scheduled).Scan(&count))
	require.Equal(t, 1, count)
}

func TestSeedCLI_ConcurrentRunsCreateOneSet(t *testing.T) {
	s := newDemoServer(t)
	errs := testkit.RunConcurrently(3, func(_ int) error {
		if code := app.Main([]string{"seed"}, io.Discard, io.Discard); code != 0 {
			return fmt.Errorf("寫入示範資料失敗，結束碼 %d", code)
		}
		return nil
	})
	for _, err := range errs {
		require.NoError(t, err)
	}
	var accounts, parties, events int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT
        (SELECT count(*) FROM identity.accounts),
        (SELECT count(*) FROM party.parties),
        (SELECT count(*) FROM platform.outbox_events WHERE type='parties.changed' AND room='parties:public')`).
		Scan(&accounts, &parties, &events))
	require.Equal(t, 3, accounts)
	require.Equal(t, 2, parties)
	require.Equal(t, 2, events)
}

func TestSeedCLI_ConcurrentRegistrationSkipsWholeDemoAccount(t *testing.T) {
	s := newDemoServer(t)
	ctx := t.Context()
	// 玩家已寫入角色，但要等 session 解除鎖定才能送出整筆註冊。
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	_, err = tx.Exec(ctx, `LOCK TABLE identity.sessions IN SHARE MODE`)
	require.NoError(t, err)
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&blocker))
	registered := make(chan result, 1)
	go func() {
		defer close(registered)
		r, _ := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "",
			`{"code":"DEMO01B","pin":"5678","name":"玩家本人","job_class_id":100,"level":60}`)
		registered <- r
	}()
	registrationPID := s.waitForPartyQueryLock(t, blocker, "identity.sessions")

	var out, stderr bytes.Buffer
	seeded := make(chan int, 1)
	go func() { seeded <- app.Main([]string{"seed"}, &out, &stderr) }()
	// 預查時尚未看見這筆註冊，寫入第二個示範角色時才會等玩家提交。
	s.waitForPartyQueryLock(t, registrationPID, "identity.characters")
	require.NoError(t, tx.Commit(ctx))
	response := <-registered
	exitCode := <-seeded
	require.Equal(t, http.StatusOK, response.status, string(response.body))
	require.Equal(t, 0, exitCode, stderr.String())
	require.Contains(t, out.String(), "accounts=2 characters=2 parties=1")
	seedDemo(t, 0)

	var player struct {
		Character struct {
			ID uuid.UUID `json:"id"`
		} `json:"character"`
	}
	response.decode(t, &player)
	var accounts, characters, original, parties, quick, guests int
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM identity.accounts),
		(SELECT count(*) FROM identity.characters),
		(SELECT count(*) FROM identity.characters WHERE id=$1 AND code='DEMO01B' AND name='玩家本人' AND level=60 AND is_primary),
		(SELECT count(*) FROM party.parties),
		(SELECT count(*) FROM party.parties WHERE kind='QUICK'),
		(SELECT count(*) FROM identity.accounts WHERE kind='GUEST')`, player.Character.ID).
		Scan(&accounts, &characters, &original, &parties, &quick, &guests))
	require.Equal(t, 3, accounts)
	require.Equal(t, 3, characters)
	require.Equal(t, 1, original)
	require.Equal(t, 1, parties)
	require.Equal(t, 1, quick)
	require.Equal(t, 1, guests)
}

func TestSeedCLI_DoesNotUsePlayersOrCancelApplications(t *testing.T) {
	s := newDemoServer(t)
	player := s.quickLoginMember(t, "DEMO01", 60)
	seedDemo(t, 1)
	var room uuid.UUID
	var started time.Time
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT id, created_at FROM party.parties WHERE kind='QUICK'`).Scan(&room, &started))
	s.clk.Set(started.Add(time.Minute))
	originalID := player.characterID
	player = s.quickLoginMember(t, "DEMO01", 60)
	require.Equal(t, originalID, player.characterID)
	admin := s.quickLoginMember(t, "ADMIN01", 200)
	s.disbandParty(t, admin, room, 204)

	own := s.approvalParty(t, player, s.firstRaidTargetID(t), `"slots":[{},{}]`)
	pending, _ := s.apply(t, admin, own.ID, "", 201)
	seedDemo(t, 0)
	state, _ := s.applicationStatus(t, pending.ID)
	require.Equal(t, "PENDING", state)
	s.review(t, player, own.ID, pending.ID, "accept", 200)
	seedDemo(t, 0)
	require.True(t, s.partyDetail(t, admin, own.ID).Viewer.IsMember)
	var count int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.parties`).Scan(&count))
	require.Equal(t, 2, count)
}

func TestSeedCLI_SkipsUnavailableLeaders(t *testing.T) {
	s := newDemoServer(t)
	seedDemo(t, 2)
	var quick, scheduled uuid.UUID
	var started time.Time
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT id, created_at FROM party.parties WHERE kind='QUICK'`).Scan(&quick, &started))
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT id FROM party.parties WHERE timing='SCHEDULED'`).Scan(&scheduled))
	s.clk.Set(started.Add(time.Minute))
	admin := s.quickLoginMember(t, "ADMIN01", 200)
	member := s.quickLoginMember(t, "DEMO01", 160)
	s.disbandParty(t, admin, quick, http.StatusNoContent)
	s.disbandParty(t, member, scheduled, http.StatusNoContent)
	removed, _ := s.send(t, http.MethodDelete, "/me/characters/"+admin.characterID.String(), randomIP(), admin.token, "")
	require.Equal(t, http.StatusNoContent, removed.status, string(removed.body))
	renamed, _ := s.send(t, http.MethodPatch, "/me/characters/"+member.characterID.String(), randomIP(), member.token, `{"code":"RENAME"}`)
	require.Equal(t, http.StatusOK, renamed.status, string(renamed.body))
	player := s.quickLoginMember(t, "DEMO01", 60)
	require.NotEqual(t, member.characterID, player.characterID)
	seedDemo(t, 0)
	var count int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM identity.characters
		WHERE (id=$1 AND code='ADMIN01' AND deleted_at IS NOT NULL)
		   OR (id=$2 AND code='RENAME' AND deleted_at IS NULL)
		   OR (id=$3 AND code='DEMO01' AND level=60 AND deleted_at IS NULL)`,
		admin.characterID, member.characterID, player.characterID).Scan(&count))
	require.Equal(t, 3, count)
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.parties`).Scan(&count))
	require.Equal(t, 2, count)
}

func TestSeedCLI_RollsBackAccountsAndPartiesTogether(t *testing.T) {
	s := newDemoServer(t)
	ctx := t.Context()
	_, err := s.pool.Exec(ctx, `ALTER TABLE party.parties ADD CONSTRAINT reject_demo_schedule_ck CHECK (scheduled_at IS NULL)`)
	require.NoError(t, err)
	require.Equal(t, 1, app.Main([]string{"seed"}, io.Discard, io.Discard))
	var rows int
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM identity.accounts)
        + (SELECT count(*) FROM party.parties) + (SELECT count(*) FROM platform.outbox_events)`).Scan(&rows))
	require.Zero(t, rows)
}
