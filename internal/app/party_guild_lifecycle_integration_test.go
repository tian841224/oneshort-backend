//go:build integration

// 用途：驗證公會職務變動、離會交接與回滾、權限撤銷和公會隊伍關團。

package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func (s identityServer) guildParty(t *testing.T, path string, host partyActor, extra ...string) partyBody {
	t.Helper()
	fields := []string{`"scope":"GUILD"`, fmt.Sprintf(`"guild_id":%q`, strings.TrimPrefix(path, "/guilds/")), `"slots":[{},{},{},{}]`}
	body := createBody(host.characterID, s.firstRaidTargetID(t), append(fields, extra...)...)
	room, _ := s.createParty(t, host, body, http.StatusCreated)
	return room
}

func (s identityServer) guildRoomReason(t *testing.T, id uuid.UUID, want string) {
	t.Helper()
	var reason string
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT close_reason FROM party.parties WHERE id=$1 AND status='CLOSED'`, id).Scan(&reason))
	require.Equal(t, want, reason)
	require.Equal(t, 1, s.outboxCount(t, "party.closed", id))
}

// 不啟動 outbox 派送，在同帳號標記前核對每個直接發布的事件和持久化的事件 ID。
func (s identityServer) watchGuildRevocations(t *testing.T, actor partyActor) func(...string) {
	t.Helper()
	ws := dialTestWS(t, s.srv, actor.token)
	account := realtime.AccountRoom(s.membershipAccount(t, actor))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.Equal(t, "ack", lobbyWSCall(t, ctx, ws, map[string]string{"op": "subscribe", "room": realtime.RoomPartiesPublic, "ref": "ready"}).Op)
	startGatewayAndOutbox(t, s.container, false)
	readWSUntil(t, ws, func(ev realtime.WireEvent) bool { return ev.Type == realtime.EventSystemResync })
	return func(want ...string) {
		t.Helper()
		s.container.Publisher.PublishDirect(t.Context(), realtime.DirectEvent{Room: account, Type: "test.marker"})
		var got []string
		readWSUntil(t, ws, func(ev realtime.WireEvent) bool {
			if ev.Type == realtime.EventSubscriptionRevoked {
				require.Equal(t, account, ev.Room)
				var stored string
				require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT data::text FROM platform.outbox_events WHERE id::text=$1 AND room=$2 AND type='subscription.revoked'`, ev.ID, account).Scan(&stored))
				require.JSONEq(t, stored, string(ev.Data))
				var revoked realtime.SubscriptionRevoked
				require.NoError(t, json.Unmarshal(ev.Data, &revoked))
				require.Empty(t, revoked.RoomPrefixes)
				if revoked.Room != "" {
					got = append(got, revoked.Room)
				}
				got = append(got, revoked.Rooms...)
			}
			return ev.Type == "test.marker" && ev.Room == account
		})
		require.ElementsMatch(t, want, got)
	}
}

func TestPartyGuildLifecycle_LeaveHandsOffAndCloses(t *testing.T) {
	s := newIdentityServer(t)
	owner, host, player := s.member(t, "LFO1", 80), s.member(t, "LFH1", 80), s.member(t, "LFP1", 80)
	path := s.membershipGuild(t, owner, `{"name":"交接公會","join_mode":"OPEN"}`)
	s.joinGuildAs(t, host, path, "{}", "JOINED")
	s.joinGuildAs(t, player, path, "{}", "JOINED")
	room := s.guildParty(t, path, host)
	alt := s.leaveAlt(t, host, "LFA1")
	s.editSlot(t, host, http.MethodPatch, fmt.Sprintf("/parties/%s/slots/%s", room.ID, room.Slots[1].ID), fmt.Sprintf(`{"character_id":%q}`, alt.characterID), 200)
	s.editSlot(t, host, http.MethodPatch, fmt.Sprintf("/parties/%s/slots/%s", room.ID, room.Slots[2].ID), `{"placeholder_label":"保留"}`, 200)
	app, _ := s.apply(t, player, room.ID, "", 201)
	require.Equal(t, "ACCEPTED", app.Status)
	later := fmt.Sprintf(`"scheduled_at":%q`, s.clk.Now().Add(3*time.Hour).Format(time.RFC3339))
	alone := s.guildParty(t, path, host, later)
	s.patchParty(t, host, alone.ID, `{"hidden":true}`, 200)
	before := s.outboxCount(t, "party.updated", room.ID)
	direct := s.watchGuildRevocations(t, host)
	s.clk.Advance(-time.Second)
	s.membershipRequest(t, host, http.MethodDelete, path+"/members/me", "", 204)
	guildRoom := "guild:" + strings.TrimPrefix(path, "/guilds/")
	direct(guildRoom, guildRoom+":officers", realtime.PartyRoom(room.ID), realtime.PartyChatRoom(room.ID),
		realtime.PartyRoom(alone.ID), realtime.PartyChatRoom(alone.ID))
	s.guildRoomReason(t, alone.ID, "EMPTY")
	s.requireGuildCount(t, 1, `SELECT count(*) FROM party.parties p JOIN party.party_members m ON p.id=m.party_id
		WHERE p.id=$1 AND m.left_revision=p.revision AND p.closed_at>=m.left_at AND p.closed_at>=p.created_at`, alone.ID)
	after := s.partyDetail(t, player, room.ID)
	require.Equal(t, "RECRUITING", after.Status)
	require.Nil(t, after.Slots[0].Member)
	require.Nil(t, after.Slots[1].Member)
	require.NotNil(t, after.Slots[3].Member)
	require.Equal(t, "LEADER", after.Slots[3].Member.Role)
	require.Equal(t, player.characterID, after.Slots[3].Member.Character.ID)
	require.Equal(t, before+1, s.outboxCount(t, "party.updated", room.ID))
	require.NotContains(t, s.notificationTypes(t, player), "party.member_left")
	s.requireGuildCount(t, 3, `SELECT count(*) FROM party.party_members WHERE party_id IN ($1,$2) AND leave_reason='GUILD_LEFT'`, room.ID, alone.ID)
	s.requireGuildCount(t, 0, `SELECT count(*) FROM platform.outbox_events WHERE type='parties.changed'
		AND data->>'party_id' IN ($1,$2) AND room<>$3`, room.ID.String(), alone.ID.String(), "guild:"+strings.TrimPrefix(path, "/guilds/"))
	s.membershipRequest(t, host, http.MethodGet, "/parties/"+room.ID.String(), "", 404)
}

func TestPartyGuildLifecycle_OfficerClosesHiddenParty(t *testing.T) {
	for _, tc := range []struct {
		name   string
		seated bool
	}{
		{name: "幹部未入隊"},
		{name: "幹部在隊", seated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGuildWriteFixture(t, `"requires_approval":false`, `"slots":[{},{},{},{}]`)
			id := f.party.ID
			joined, _ := f.apply(t, f.member, id, "", http.StatusCreated)
			require.Equal(t, "ACCEPTED", joined.Status)
			if tc.seated {
				joined, _ := f.apply(t, f.officer, id, "", http.StatusCreated)
				require.Equal(t, "ACCEPTED", joined.Status)
			}
			f.patchParty(t, f.leader, id, `{"hidden":true}`, http.StatusOK)
			f.disbandParty(t, f.officer, id, http.StatusNoContent)
			f.guildRoomReason(t, id, "LEADER_CLOSED")
			for _, who := range []partyActor{f.leader, f.member} {
				require.Len(t, filter(f.notificationTypes(t, who), "party.closed"), 1)
			}
			for _, who := range []partyActor{f.officer, f.owner} {
				require.NotContains(t, f.notificationTypes(t, who), "party.closed")
			}
			f.requireGuildCount(t, 2, `SELECT count(*) FROM messaging.notifications
				WHERE type='party.closed' AND actor_character_id=$1 AND data->>'party_id'=$2
				AND data->>'close_reason'='LEADER_CLOSED'`, f.officer.characterID, id.String())
			f.patchParty(t, f.officer, id, `{"hidden":false}`, http.StatusNotFound)
			f.disbandParty(t, f.officer, id, http.StatusNotFound)
		})
	}
}

func TestPartyGuildLifecycle_GuildLeaderClosesAndDisband(t *testing.T) {
	s := newIdentityServer(t)
	owner, host, player := s.member(t, "LCO1", 80), s.member(t, "LCH1", 80), s.member(t, "LCP1", 80)
	path := s.membershipGuild(t, owner, `{"name":"關團公會","join_mode":"OPEN"}`)
	s.joinGuildAs(t, host, path, "{}", "JOINED")
	s.joinGuildAs(t, player, path, "{}", "JOINED")
	room := s.guildParty(t, path, host)
	for _, who := range []partyActor{player, owner} {
		s.apply(t, who, room.ID, "", 201)
	}
	s.patchParty(t, owner, room.ID, `{"hidden":true}`, 200)
	s.disbandParty(t, owner, room.ID, 204)
	s.guildRoomReason(t, room.ID, "LEADER_CLOSED")
	for _, who := range []partyActor{host, player} {
		require.Len(t, filter(s.notificationTypes(t, who), "party.closed"), 1)
	}
	require.NotContains(t, s.notificationTypes(t, owner), "party.closed")
	s.requireGuildCount(t, 2, `SELECT count(*) FROM messaging.notifications WHERE type='party.closed' AND actor_character_id=$1`, owner.characterID)
	s.patchParty(t, owner, room.ID, `{"hidden":false}`, 404)
	s.disbandParty(t, host, room.ID, 404)
	again := s.guildParty(t, path, host)
	s.apply(t, player, again.ID, "", 201)
	s.membershipRequest(t, owner, http.MethodDelete, path, "", 204)
	s.guildRoomReason(t, again.ID, "GUILD_DISBANDED")
	s.guildRoomReason(t, room.ID, "LEADER_CLOSED")
	for _, who := range []partyActor{host, player} {
		require.Len(t, filter(s.notificationTypes(t, who), "party.closed"), 2)
		require.Equal(t, 1, s.partyRevocations(t, again.ID, who))
		s.membershipRequest(t, who, http.MethodGet, "/parties/"+again.ID.String(), "", 404)
	}
}

func TestPartyGuildLifecycle_TransferRetainsOwnSeat(t *testing.T) {
	s := newIdentityServer(t)
	owner, host := s.member(t, "GTOWNER", 80), s.member(t, "GTHOST", 80)
	path := s.membershipGuild(t, owner, `{"name":"轉讓","join_mode":"OPEN"}`)
	s.joinGuildAs(t, host, path, "{}", "JOINED")
	seated := s.guildParty(t, path, host)
	s.apply(t, owner, seated.ID, "", 201)
	managed := s.guildParty(t, path, host, fmt.Sprintf(`"scheduled_at":%q`, s.clk.Now().Add(30*time.Minute).Format(time.RFC3339)))
	s.patchParty(t, owner, managed.ID, `{"hidden":true}`, 200)
	require.True(t, s.partyDetail(t, owner, managed.ID).Viewer.IsManager)
	direct := s.watchGuildRevocations(t, owner)
	s.membershipRequest(t, owner, http.MethodPost, path+"/leadership-transfers", transferGuildBody(s.membershipAccount(t, host)), 204)
	direct("guild:"+strings.TrimPrefix(path, "/guilds/")+":officers", realtime.PartyRoom(managed.ID))
	s.membershipRequest(t, owner, http.MethodGet, "/parties/"+managed.ID.String(), "", 404)
	s.patchParty(t, owner, managed.ID, `{"hidden":false}`, 404)
	remaining := s.partyDetail(t, owner, seated.ID)
	require.True(t, remaining.Viewer.IsMember)
	require.False(t, remaining.Viewer.IsManager)
	ws := dialTestWS(t, s.srv, owner.token)
	require.Equal(t, "ack", sendChat(t, ws, realtime.PartyChatRoom(seated.ID), uuid.NewString(), "仍可隊聊").Op)
	s.disbandParty(t, owner, seated.ID, 403)
}

func TestPartyGuildLifecycle_KickClearsApplicationsOnlyInTargetGuild(t *testing.T) {
	s := newIdentityServer(t)
	owner, player := s.member(t, "GKOWNER", 80), s.member(t, "GKPLAY", 80)
	alt := s.leaveAlt(t, player, "GKALT")
	target := s.membershipGuild(t, owner, `{"name":"甲公會","join_mode":"OPEN"}`)
	other := s.membershipGuild(t, owner, `{"name":"乙公會","join_mode":"OPEN"}`)
	playerID := s.membershipAccount(t, player)
	var rooms, pwdRooms []partyBody
	var requests []uuid.UUID
	for _, path := range []string{target, other} {
		s.joinGuildAs(t, player, path, "{}", "JOINED")
		room := s.guildParty(t, path, owner, fmt.Sprintf(`"scheduled_at":%q`, s.clk.Now().Add(2*time.Hour).Format(time.RFC3339)),
			`"requires_approval":true`)
		rooms = append(rooms, room)
		pwdRoom := s.guildParty(t, path, owner, fmt.Sprintf(`"scheduled_at":%q`, s.clk.Now().Add(3*time.Hour).Format(time.RFC3339)),
			`"requires_password":true`, `"password":"7788"`)
		pwdRooms = append(pwdRooms, pwdRoom)
		s.membershipRequest(t, player, http.MethodPost, "/parties/"+pwdRoom.ID.String()+"/password-checks", `{"password":"7788"}`, 204)
		for _, who := range []partyActor{player, alt} {
			app, _ := s.apply(t, who, room.ID, "", 201)
			require.Equal(t, "PENDING", app.Status)
			requests = append(requests, app.ID)
		}
	}
	active := s.guildParty(t, target, owner)
	s.apply(t, player, active.ID, "", 201)
	s.membershipRequest(t, owner, http.MethodDelete, target+"/members/"+playerID.String(), "", 204)
	for _, id := range requests[:2] {
		status, reason := s.applicationStatus(t, id)
		require.Equal(t, "CANCELLED", status)
		require.NotNil(t, reason)
		require.Equal(t, "GUILD_LEFT", *reason)
	}
	for _, id := range requests[2:] {
		status, reason := s.applicationStatus(t, id)
		require.Equal(t, "PENDING", status)
		require.Nil(t, reason)
	}
	s.requireGuildCount(t, 0, `SELECT count(*) FROM party.party_password_grants WHERE account_id=$1 AND party_id=$2`, playerID, pwdRooms[0].ID)
	s.requireGuildCount(t, 1, `SELECT count(*) FROM party.party_password_grants WHERE account_id=$1 AND party_id=$2`, playerID, pwdRooms[1].ID)
	s.requireGuildCount(t, 1, `SELECT count(*) FROM party.party_members WHERE party_id=$1 AND character_id=$2 AND leave_reason='GUILD_LEFT'`, active.ID, player.characterID)
	require.Contains(t, s.notificationTypes(t, owner), "party.member_left")
	require.Len(t, filter(s.notificationTypes(t, player), "party.application_auto_cancelled"), 2)
	require.Zero(t, s.partyHistory(t, player, "").Total)
	r := s.membershipRequest(t, player, http.MethodGet, "/me/applications", "", 200)
	require.Contains(t, string(r.body), rooms[1].ID.String())
	require.NotContains(t, string(r.body), rooms[0].ID.String())
	s.joinGuildAs(t, player, target, "{}", "JOINED")
	s.membershipRequest(t, player, http.MethodGet, "/parties/"+pwdRooms[0].ID.String(), "", 403)
}

func TestPartyGuildLifecycle_LeaveRollback(t *testing.T) {
	s := newIdentityServer(t)
	host, player := s.member(t, "GRB1", 80), s.member(t, "GRB2", 80)
	path := s.membershipGuild(t, host, `{"name":"回滾","join_mode":"OPEN"}`)
	s.joinGuildAs(t, player, path, "{}", "JOINED")
	room := s.guildParty(t, path, host)
	s.apply(t, player, room.ID, "", 201)
	before := s.partyDetail(t, player, room.ID)
	direct := s.watchGuildRevocations(t, player)
	_, err := s.pool.Exec(t.Context(), `CREATE FUNCTION party.reject_guild_leave() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION '拒絕離會提交'; END $$`)
	require.NoError(t, err)
	_, err = s.pool.Exec(t.Context(), `CREATE CONSTRAINT TRIGGER reject_guild_leave AFTER UPDATE ON party.party_members
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.leave_reason='GUILD_LEFT') EXECUTE FUNCTION party.reject_guild_leave()`)
	require.NoError(t, err)
	r := s.membershipRequest(t, player, http.MethodDelete, path+"/members/me", "", 500)
	require.Equal(t, "SYSTEM_INTERNAL_ERROR", problem(t, r).Code)
	direct()
	require.Equal(t, before, s.partyDetail(t, player, room.ID))
	require.Zero(t, s.partyRevocations(t, room.ID, player))
	require.NotContains(t, s.notificationTypes(t, host), "party.member_left")
	s.requireGuildCount(t, 0, `SELECT count(*) FROM platform.outbox_events WHERE type='guild.member_left'`)
}

func TestPartyGuildLifecycle_IdleAndLastMember(t *testing.T) {
	s := newIdentityServer(t)
	host := s.member(t, "GLAST", 80)
	path := s.membershipGuild(t, host, `{"name":"公會閒置","join_mode":"OPEN"}`)
	room := s.guildParty(t, path, host)
	s.sweepAfter(t, time.Hour)
	s.checkLifecycle(t, room.ID, "HIDDEN", "IDLE", "WARNED", s.clk.Now().Add(-time.Hour))
	s.confirmParty(t, host, room.ID, 204)
	s.checkLifecycle(t, room.ID, "RECRUITING", "", "", s.clk.Now())
	s.sweepAfter(t, time.Hour)
	s.sweepAfter(t, 55*time.Minute)
	s.sweepAfter(t, 5*time.Minute)
	s.guildRoomReason(t, room.ID, "IDLE_TIMEOUT")
	s.requireGuildCount(t, 5, `SELECT count(*) FROM platform.outbox_events WHERE type='parties.changed' AND room=$1 AND data->>'party_id'=$2`,
		"guild:"+strings.TrimPrefix(path, "/guilds/"), room.ID.String())
	newRoom := s.guildParty(t, path, host)
	s.membershipRequest(t, host, http.MethodDelete, path+"/members/me", "", 204)
	s.guildRoomReason(t, newRoom.ID, "GUILD_DISBANDED")
	s.guildRoomReason(t, room.ID, "IDLE_TIMEOUT")
}

func TestPartyGuildLifecycle_IdleCloseWaitsForRoleChange(t *testing.T) {
	s := newIdentityServer(t)
	host := s.member(t, "GIDLHOST", 80)
	officer := s.member(t, "GIDLOFFI", 80)
	path := s.membershipGuild(t, host, `{"name":"公會閒置幹部","join_mode":"OPEN"}`)
	s.joinGuildAs(t, officer, path, "{}", "JOINED")
	guildID := uuid.MustParse(strings.TrimPrefix(path, "/guilds/"))
	room := s.guildParty(t, path, host)
	s.sweepAfter(t, 115*time.Minute)
	s.checkLifecycle(t, room.ID, "HIDDEN", "IDLE", "FINAL_WARNED", time.Time{})
	s.clk.Advance(5 * time.Minute)

	// 模擬升任幹部的交易已鎖住公會但尚未提交；閒置關團須等它提交，撤銷名單才會包含新幹部。
	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM guild.guilds WHERE id=$1 FOR UPDATE`, guildID).Scan(&blocker))
	_, err = tx.Exec(ctx, `UPDATE guild.guild_members SET role='OFFICER' WHERE guild_id=$1 AND account_id=$2`,
		guildID, s.membershipAccount(t, officer))
	require.NoError(t, err)
	sweep := s.lifecycleJob(t)
	done := make(chan error, 1)
	go func() { done <- sweep(ctx, s.clk.Now()) }()
	s.waitForPartyQueryLock(t, blocker, "guild.guilds")
	require.NoError(t, tx.Commit(ctx))
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(6 * time.Second):
		t.Fatal("等待閒置掃描逾時")
	}
	s.guildRoomReason(t, room.ID, "IDLE_TIMEOUT")
	var revoked int
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT count(*) FROM platform.outbox_events
		WHERE type='subscription.revoked' AND room=$1 AND data::text LIKE '%' || $2 || '%'`,
		realtime.AccountRoom(s.membershipAccount(t, officer)), realtime.PartyRoom(room.ID)).Scan(&revoked))
	require.Equal(t, 1, revoked, "關團時應撤銷新任幹部的隊伍訂閱")
}
