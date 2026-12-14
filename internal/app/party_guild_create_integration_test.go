//go:build integration

// 用途：驗證建立公會隊伍時的會員資格、交易回應，以及拒絕建隊時保留的原有申請。

package app_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
)

func TestPartyGuildCreate_ResponseAtCommit(t *testing.T) {
	s := newIdentityServer(t)
	host := s.member(t, "GCREPLY", 80)
	guildID := s.partyReadGuild(t, host)
	// 在提交時才停用公會，區分本次寫入的回應與提交後的重新查詢。
	_, err := s.pool.Exec(t.Context(), `CREATE FUNCTION guild.deactivate_on_create() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			UPDATE guild.guilds SET is_active=false WHERE id=NEW.guild_id;
			RETURN NULL;
		END $$`)
	require.NoError(t, err)
	_, err = s.pool.Exec(t.Context(), `CREATE CONSTRAINT TRIGGER deactivate_on_create AFTER INSERT ON party.parties
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.guild_id IS NOT NULL)
		EXECUTE FUNCTION guild.deactivate_on_create()`)
	require.NoError(t, err)
	body := createBody(host.characterID, s.firstRaidTargetID(t), `"scope":"GUILD"`, fmt.Sprintf(`"guild_id":%q`, guildID),
		`"requires_password":true`, `"password":"週末密碼"`)
	r, _ := s.send(t, http.MethodPost, "/parties", randomIP(), host.token, body)
	s.requireGuildCount(t, 1, `SELECT count(*) FROM party.parties WHERE guild_id=$1`, guildID)
	s.requireGuildCount(t, 1, `SELECT count(*) FROM guild.guilds WHERE id=$1 AND NOT is_active`, guildID)
	require.Equal(t, http.StatusCreated, r.status, string(r.body))
	var room partyBody
	r.decode(t, &room)
	require.True(t, room.Viewer.IsManager)
	require.True(t, room.Viewer.IsMember)
	require.Len(t, room.Slots, 2)
	require.NotNil(t, room.Slots[0].Member)
	require.Equal(t, host.characterID, room.Slots[0].Member.Character.ID)
	require.Nil(t, room.Password)
	require.NotContains(t, string(r.body), "週末密碼")
	require.Equal(t, 1, s.outboxCount(t, "parties.changed", room.ID))
	s.readPartyAs(t, host, "/parties/"+room.ID.String(), http.StatusNotFound)
}

func TestPartyGuildCreate_CommitFailureReturnsZeroDetail(t *testing.T) {
	s := newIdentityServer(t)
	ctx := t.Context()
	host := s.member(t, "GCFAIL", 80)
	guildID := s.partyReadGuild(t, host)
	raid := uuid.MustParse(s.firstRaidTargetID(t))
	public := s.approvalParty(t, s.member(t, "GCPUBLIC", 80), raid.String())
	pending, _ := s.apply(t, host, public.ID, "", http.StatusCreated)
	require.Equal(t, "PENDING", pending.Status)
	actor, err := s.container.Identity.Resolve(ctx, host.token)
	require.NoError(t, err)
	// 即時建隊會取消原申請。等通知已寫入、詳情已組好才讓提交失敗。
	_, err = s.pool.Exec(ctx, `CREATE FUNCTION messaging.reject_create_cancellation() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION '拒絕建隊取消申請通知的提交'; END $$`)
	require.NoError(t, err)
	_, err = s.pool.Exec(ctx, `CREATE CONSTRAINT TRIGGER reject_create_cancellation AFTER INSERT ON messaging.notifications
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.type='party.application_auto_cancelled')
		EXECUTE FUNCTION messaging.reject_create_cancellation()`)
	require.NoError(t, err)
	before := s.guildCreateCounts(t)
	detail, err := s.container.Party.CreateParty(ctx, actor, party.CreateInput{
		LeaderCharacterID: host.characterID, Kind: domain.KindStandard, Scope: domain.ScopeGuild, GuildID: &guildID,
		Type: domain.TypeBoss, TargetRaidID: &raid, Title: "週末練王", AllowUnlinked: true, Slots: []domain.SlotInput{{}, {}},
	})
	require.ErrorContains(t, err, "拒絕建隊取消申請通知的提交")
	require.Zero(t, detail)
	require.Equal(t, before, s.guildCreateCounts(t))
	status, reason := s.applicationStatus(t, pending.ID)
	require.Equal(t, "PENDING", status)
	require.Nil(t, reason)
}

type guildCreateCounts struct {
	parties, slots, leaders, notifications, events int
}

func (s identityServer) guildCreateCounts(t *testing.T) guildCreateCounts {
	t.Helper()
	var c guildCreateCounts
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM party.parties),
		(SELECT count(*) FROM party.party_slots),
		(SELECT count(*) FROM party.party_members WHERE role='LEADER'),
		(SELECT count(*) FROM messaging.notifications),
		(SELECT count(*) FROM platform.outbox_events)`).Scan(&c.parties, &c.slots, &c.leaders, &c.notifications, &c.events))
	return c
}

func TestPartyGuildCreate_RequiresActiveMembership(t *testing.T) {
	for _, tc := range []struct {
		name                                string
		guest, inactive, revokeWhileWaiting bool
	}{
		{name: "非會員"},
		{name: "訪客", guest: true},
		{name: "公會已停用", inactive: true},
		{name: "等待帳號鎖時失去會員資格", revokeWhileWaiting: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIdentityServer(t)
			owner := s.member(t, "GCOWNER", 80)
			guildID := s.partyReadGuild(t, owner)
			var actor partyActor
			if tc.guest {
				actor = s.guestActor(t)
			} else {
				actor = s.member(t, "GCACTOR", 80)
			}
			if tc.inactive || tc.revokeWhileWaiting {
				s.addPartyReadMember(t, guildID, actor, "MEMBER")
			}
			if tc.inactive {
				_, err := s.pool.Exec(t.Context(), `UPDATE guild.guilds SET is_active=false WHERE id=$1`, guildID)
				require.NoError(t, err)
			}
			raid := s.firstRaidTargetID(t)
			public := s.approvalParty(t, owner, raid, `"slots":[{},{}]`)
			pending, _ := s.apply(t, actor, public.ID, "", http.StatusCreated)
			require.Equal(t, "PENDING", pending.Status)
			// 若漏掉寫入前的授權，後續讀取詳情也會回 404 並回滾。讓誤寫入在此直接觸發約束錯誤。
			_, err := s.pool.Exec(t.Context(), `ALTER TABLE party.parties
				ADD CONSTRAINT test_reject_guild_create_ck CHECK (guild_id IS NULL)`)
			require.NoError(t, err)
			before := s.guildCreateCounts(t)
			body := createBody(actor.characterID, raid, `"scope":"GUILD"`, fmt.Sprintf(`"guild_id":%q`, guildID))
			create := func() result {
				r, _ := s.send(t, http.MethodPost, "/parties", randomIP(), actor.token, body)
				return r
			}
			var r result
			if tc.revokeWhileWaiting {
				r = s.raceOnAccountLock(t, actor, create, func() {
					tag, err := s.pool.Exec(t.Context(), `DELETE FROM guild.guild_members WHERE guild_id=$1 AND account_id=$2`,
						guildID, s.membershipAccount(t, actor))
					require.NoError(t, err)
					require.EqualValues(t, 1, tag.RowsAffected())
				})
			} else {
				r = create()
			}
			if tc.guest {
				require.Equal(t, http.StatusForbidden, r.status, string(r.body))
				require.Equal(t, "PARTY_GUEST_NOT_ALLOWED", problem(t, r).Code)
			} else {
				require.Equal(t, http.StatusNotFound, r.status, string(r.body))
				require.Equal(t, "PARTY_NOT_FOUND", problem(t, r).Code)
			}
			require.Equal(t, before, s.guildCreateCounts(t))
			status, reason := s.applicationStatus(t, pending.ID)
			require.Equal(t, "PENDING", status)
			require.Nil(t, reason)
		})
	}
}
