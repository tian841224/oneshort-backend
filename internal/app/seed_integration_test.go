//go:build integration

// 用途：從命令列寫入示範資料，確認重跑只補缺的隊伍，並保留公會、隊伍與公告的後續異動。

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
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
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

func seedDemo(t *testing.T, created int) string {
	t.Helper()
	var out, stderr bytes.Buffer
	require.Equal(t, 0, app.Main([]string{"seed"}, &out, &stderr), stderr.String())
	require.Contains(t, out.String(), fmt.Sprintf("parties=%d", created))
	return out.String()
}

func requireSeedAccounts(t *testing.T, pool *db.Pool, wantPlayers int) {
	t.Helper()
	var players, system int
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE id <> $1),
		count(*) FILTER (WHERE id = $1 AND kind = 'MEMBER' AND is_admin AND pin_hash IS NULL)
		FROM identity.accounts`, uuid.MustParse("01900000-0000-7000-8000-000000000402")).Scan(&players, &system))
	require.Equal(t, 1, system, "寫入示範帳號不得影響系統管理員")
	require.Equal(t, wantPlayers, players)
}

func TestSeedCLI_AnnouncementKeepsEditsAndRemoval(t *testing.T) {
	s := newDemoServer(t)
	require.Contains(t, seedDemo(t, 2), "announcements=1")
	const announcementID = "01900000-0000-7000-8000-000000000401"
	const events = `SELECT count(*) FROM platform.outbox_events
		WHERE type='system.announcements.changed' AND room='broadcast' AND data='{}'::jsonb`
	var created time.Time
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT created_at FROM moderation.announcements
		WHERE id=$1 AND created_by='01900000-0000-7000-8000-000000000101'
		  AND active AND NOT pinned AND content LIKE '%歡迎%'`, announcementID).Scan(&created))
	s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.notices")
	s.requireGuildCount(t, 1, events)
	s.clk.Set(created.Add(time.Minute))
	admin := s.loginExistingMember(t, "ADMIN01")
	path := "/admin/announcements/" + announcementID
	s.membershipRequest(t, admin, http.MethodPatch, path, `{"content":"管理員已修改","active":false}`, http.StatusOK)
	require.Contains(t, seedDemo(t, 0), "announcements=0")
	s.requireGuildCount(t, 1, `SELECT count(*) FROM moderation.announcements
		WHERE id=$1 AND content='管理員已修改' AND NOT active AND created_at=$2`, announcementID, created)
	s.requireGuildCount(t, 2, events)
	s.membershipRequest(t, admin, http.MethodDelete, path, "", http.StatusNoContent)
	require.Contains(t, seedDemo(t, 0), "announcements=0")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.announcements")
	s.requireGuildCount(t, 2, events)
}

func TestSeedCLI_SkipsAnnouncementWithoutDemoAdmin(t *testing.T) {
	for name, change := range map[string]string{
		"demoted": `UPDATE identity.accounts SET is_admin=false WHERE is_admin
			AND account_name='ADMIN01'`,
		"removed": `UPDATE identity.characters SET deleted_at=created_at, is_primary=false WHERE player_code='DEMO0001'`,
		"transferred": `UPDATE identity.characters SET is_primary=false,
			account_id=(SELECT id FROM identity.accounts WHERE account_name='DEMO01') WHERE player_code='DEMO0001'`,
		"replaced": `UPDATE identity.characters SET id='01900000-0000-7000-8000-000000000299' WHERE player_code='DEMO0001'`,
	} {
		t.Run(name, func(t *testing.T) {
			s := newDemoServer(t)
			seeder := identity.NewSeeder(identity.SeederDeps{Tx: s.container.Tx, Clock: s.clk, PINPepper: testPINPepper})
			_, err := seeder.SeedDemo(t.Context(), identity.DefaultDemoAccounts())
			require.NoError(t, err)
			result, err := s.pool.Exec(t.Context(), change)
			require.NoError(t, err)
			require.Equal(t, int64(1), result.RowsAffected())
			require.Contains(t, seedDemo(t, 1), "announcements=0")
			requireSeedAccounts(t, s.pool, 3)
			s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.announcements")
			s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.demo_announcement_seed")
			s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE type='system.announcements.changed'")
		})
	}
}

// 示範管理員以帳號識別，改掉玩家代碼仍是同一個人。
func TestSeedCLI_AnnouncesAfterDemoAdminChangesPlayerCode(t *testing.T) {
	s := newDemoServer(t)
	seeder := identity.NewSeeder(identity.SeederDeps{Tx: s.container.Tx, Clock: s.clk, PINPepper: testPINPepper})
	_, err := seeder.SeedDemo(t.Context(), identity.DefaultDemoAccounts())
	require.NoError(t, err)
	s.requireGuildCount(t, 1, `WITH changed AS (UPDATE identity.characters SET player_code='RENAMED'
		WHERE player_code='DEMO0001' RETURNING 1) SELECT count(*) FROM changed`)
	require.Contains(t, seedDemo(t, 2), "announcements=1")
}

func TestSeedCLI_AnnouncementEventFailureRollsBackAllData(t *testing.T) {
	s := newDemoServer(t)
	_, err := s.pool.Exec(t.Context(), `ALTER TABLE platform.outbox_events
		ADD CONSTRAINT reject_demo_announcement_ck CHECK (type <> 'system.announcements.changed')`)
	require.NoError(t, err)
	require.Equal(t, 1, app.Main([]string{"seed"}, io.Discard, io.Discard))
	requireSeedAccounts(t, s.pool, 0)
	s.requireGuildCount(t, 0, `SELECT (SELECT count(*) FROM identity.characters) + (SELECT count(*) FROM guild.guilds)
		+ (SELECT count(*) FROM party.parties) + (SELECT count(*) FROM moderation.announcements)
		+ (SELECT count(*) FROM moderation.demo_announcement_seed) + (SELECT count(*) FROM platform.outbox_events)`)
}

func TestSeedCLI_GuildKeepsMemberChangesAndDisbandment(t *testing.T) {
	s := newDemoServer(t)
	require.Contains(t, seedDemo(t, 2), "guilds=1")
	var guildID uuid.UUID
	var created time.Time
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT id, created_at FROM guild.guilds WHERE is_active`).Scan(&guildID, &created))
	s.clk.Set(created.Add(time.Minute))
	admin := s.loginExistingMember(t, "ADMIN01")
	member := s.loginExistingMember(t, "DEMO01")
	path := "/guilds/" + guildID.String()
	var detail guildDetailResp
	s.membershipRequest(t, member, http.MethodGet, path, "", http.StatusOK).decode(t, &detail)
	require.Equal(t, "示範公會", detail.Name)
	require.Equal(t, "OPEN", detail.JoinMode)
	require.Equal(t, int32(2), detail.MemberCount)
	require.NotNil(t, detail.MyRole)
	require.Equal(t, "MEMBER", *detail.MyRole)
	require.Len(t, detail.Officers, 1)
	require.Equal(t, "LEADER", detail.Officers[0].Role)
	require.Equal(t, s.membershipAccount(t, admin), detail.Officers[0].AccountID)
	s.requireGuildCount(t, 2, "SELECT count(*) FROM guild.guild_members")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_member_preferences")

	s.membershipRequest(t, admin, http.MethodPatch, path, `{"name":"改名後的公會"}`, http.StatusOK)
	s.membershipRequest(t, member, http.MethodDelete, path+"/members/me", "", http.StatusNoContent)
	require.Contains(t, seedDemo(t, 0), "guilds=0")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guilds WHERE id=$1 AND name='改名後的公會'", guildID)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_members WHERE guild_id=$1", guildID)
	s.membershipRequest(t, admin, http.MethodDelete, path, "", http.StatusNoContent)
	require.Contains(t, seedDemo(t, 0), "guilds=0")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guilds WHERE id=$1 AND NOT is_active", guildID)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_members")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guilds WHERE is_active")
	for _, event := range []string{"guild.created", "guild.member_joined"} {
		s.requireGuildCount(t, 1, `SELECT count(*) FROM platform.outbox_events
			WHERE type=$1 AND room=$2 AND data->>'guild_id'=$3`, event, "guild:"+guildID.String(), guildID.String())
	}
}

func TestSeedCLI_AddsGuildToExistingDemoWithoutUsingPlayerGuild(t *testing.T) {
	s := newDemoServer(t)
	player := s.member(t, "SAME01", 90)
	path := s.membershipGuild(t, player, `{"name":"示範公會","join_mode":"APPROVAL"}`)
	parties, err := party.PrepareDemoParties(s.clk)
	require.NoError(t, err)
	seeder := identity.NewSeeder(identity.SeederDeps{
		Tx: s.container.Tx, Clock: s.clk, PINPepper: testPINPepper, Parties: parties,
	})
	counts, err := seeder.SeedDemo(t.Context(), identity.DefaultDemoAccounts())
	require.NoError(t, err)
	require.Equal(t, int64(2), counts.Parties)

	require.Contains(t, seedDemo(t, 0), "accounts=0 characters=0 parties=0 guilds=1 announcements=1")
	s.requireGuildCount(t, 2, "SELECT count(*) FROM guild.guilds WHERE name='示範公會'")
	var detail guildDetailResp
	s.membershipRequest(t, player, http.MethodGet, path, "", http.StatusOK).decode(t, &detail)
	require.Equal(t, "APPROVAL", detail.JoinMode)
	require.Equal(t, int32(1), detail.MemberCount)
	require.NotNil(t, detail.MyRole)
	require.Equal(t, "LEADER", *detail.MyRole)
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
	admin := s.loginExistingMember(t, "ADMIN01")
	member := s.loginExistingMember(t, "DEMO01")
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
	requireSeedAccounts(t, s.pool, 3)
	var parties, events int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT
        (SELECT count(*) FROM party.parties),
        (SELECT count(*) FROM platform.outbox_events WHERE type='parties.changed' AND room='parties:public')`).
		Scan(&parties, &events))
	require.Equal(t, 2, parties)
	require.Equal(t, 2, events)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guilds")
	s.requireGuildCount(t, 2, "SELECT count(*) FROM guild.guild_members")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM platform.outbox_events WHERE type='guild.created'")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.announcements")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.demo_announcement_seed")
	s.requireGuildCount(t, 1, `SELECT count(*) FROM platform.outbox_events WHERE type='system.announcements.changed' AND room='broadcast'`)
}

func TestSeedCLI_ConcurrentRegistrationSkipsWholeDemoAccount(t *testing.T) {
	s := newDemoServer(t)
	ctx := t.Context()
	// 玩家已占用註冊帳號，但要等 session 解除鎖定才能送出整筆註冊。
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
			`{"intent":"register","account_name":"DEMO01","pin":"5678"}`)
		registered <- r
	}()
	registrationPID := s.waitForPartyQueryLock(t, blocker, "identity.sessions")

	var out, stderr bytes.Buffer
	seeded := make(chan int, 1)
	go func() { seeded <- app.Main([]string{"seed"}, &out, &stderr) }()
	// 示範會員使用相同註冊帳號，必須等玩家提交後才判斷占用。
	s.waitForPartyQueryLock(t, registrationPID, "pg_advisory_xact_lock")
	require.NoError(t, tx.Commit(ctx))
	response := <-registered
	exitCode := <-seeded
	require.Equal(t, http.StatusOK, response.status, string(response.body))
	require.Equal(t, 0, exitCode, stderr.String())
	require.Contains(t, out.String(), "accounts=2 characters=2 parties=1")
	seedDemo(t, 0)

	var player accountLoginBody
	response.decode(t, &player)
	requireSeedAccounts(t, s.pool, 3)
	var characters, original, parties, quick, guests int
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM identity.characters),
		(SELECT count(*) FROM identity.accounts WHERE id=$1 AND account_name='DEMO01'),
		(SELECT count(*) FROM party.parties),
		(SELECT count(*) FROM party.parties WHERE kind='QUICK'),
		(SELECT count(*) FROM identity.accounts WHERE kind='GUEST')`, player.Account.ID).
		Scan(&characters, &original, &parties, &quick, &guests))
	require.Equal(t, 2, characters, "只有示範管理員與訪客各一個角色")
	require.Equal(t, 1, original)
	require.Equal(t, 1, parties)
	require.Equal(t, 1, quick)
	require.Equal(t, 1, guests)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guilds")
}

func TestSeedCLI_DoesNotUsePlayersOrCancelApplications(t *testing.T) {
	s := newDemoServer(t)
	player := s.quickLoginMember(t, "DEMO01", 60)
	require.Contains(t, seedDemo(t, 1), "announcements=1")
	const welcome = `SELECT count(*) FROM moderation.announcements
		WHERE id='01900000-0000-7000-8000-000000000401'
		AND created_by='01900000-0000-7000-8000-000000000101' AND active AND NOT pinned`
	s.requireGuildCount(t, 1, welcome)
	s.requireModerationEvents(t, 1, 0)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guilds")
	var room uuid.UUID
	var started time.Time
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT id, created_at FROM party.parties WHERE kind='QUICK'`).Scan(&room, &started))
	s.clk.Set(started.Add(time.Minute))
	originalID := player.characterID
	player = s.loginExistingMember(t, "DEMO01")
	require.Equal(t, originalID, player.characterID)
	admin := s.loginExistingMember(t, "ADMIN01")
	s.disbandParty(t, admin, room, 204)

	own := s.approvalParty(t, player, s.firstRaidTargetID(t), `"slots":[{},{}]`)
	pending, _ := s.apply(t, admin, own.ID, "", 201)
	require.Contains(t, seedDemo(t, 0), "announcements=0")
	s.requireGuildCount(t, 1, welcome)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.announcements")
	s.requireModerationEvents(t, 1, 0)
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
	admin := s.loginExistingMember(t, "ADMIN01")
	member := s.loginExistingMember(t, "DEMO01")
	s.disbandParty(t, admin, quick, http.StatusNoContent)
	s.disbandParty(t, member, scheduled, http.StatusNoContent)
	removed, _ := s.send(t, http.MethodDelete, "/me/characters/"+admin.characterID.String(), randomIP(), admin.token, "")
	require.Equal(t, http.StatusNoContent, removed.status, string(removed.body))
	renamed, _ := s.send(t, http.MethodPatch, "/me/characters/"+member.characterID.String(), randomIP(), member.token, `{"player_code":"RENAME"}`)
	require.Equal(t, http.StatusOK, renamed.status, string(renamed.body))
	// 釋出的玩家代碼由別人使用時，示範隊伍仍由原本的示範會員帶隊。
	player := s.registerWithCharacter(t, "PLAYER1", `{"player_code":"DEMO0002","name":"玩家","job_class_id":100,"level":60}`)
	seedDemo(t, 1)
	var count int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM identity.characters
		WHERE (id=$1 AND player_code IS NULL AND deleted_at IS NOT NULL)
		   OR (id=$2 AND player_code='RENAME' AND deleted_at IS NULL)
		   OR (id=$3 AND player_code='DEMO0002' AND level=60 AND deleted_at IS NULL)`,
		admin.characterID, member.characterID, player.characterID).Scan(&count))
	require.Equal(t, 3, count)
	s.requireGuildCount(t, 3, `SELECT count(*) FROM party.parties`)
	s.requireGuildCount(t, 0, `SELECT count(*) FROM party.party_members WHERE character_id=$1`, player.characterID)
}

func TestSeedCLI_RollsBackAccountsAndPartiesTogether(t *testing.T) {
	s := newDemoServer(t)
	ctx := t.Context()
	_, err := s.pool.Exec(ctx, `ALTER TABLE party.parties ADD CONSTRAINT reject_demo_schedule_ck CHECK (scheduled_at IS NULL)`)
	require.NoError(t, err)
	require.Equal(t, 1, app.Main([]string{"seed"}, io.Discard, io.Discard))
	requireSeedAccounts(t, s.pool, 0)
	var rows int
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM guild.guilds) + (SELECT count(*) FROM guild.guild_members)
        + (SELECT count(*) FROM party.parties) + (SELECT count(*) FROM platform.outbox_events)`).Scan(&rows))
	require.Zero(t, rows)
}
