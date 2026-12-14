//go:build integration

// 用途：驗證公會職務變動、跨公會的離會清理、交易回滾和閒置關團。

package app_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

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
	var rooms []partyBody
	var requests []uuid.UUID
	for _, path := range []string{target, other} {
		s.joinGuildAs(t, player, path, "{}", "JOINED")
		room := s.guildParty(t, path, owner, fmt.Sprintf(`"scheduled_at":%q`, s.clk.Now().Add(2*time.Hour).Format(time.RFC3339)),
			`"requires_approval":true`, `"requires_password":true`, `"password":"7788"`)
		rooms = append(rooms, room)
		s.membershipRequest(t, player, http.MethodPost, "/parties/"+room.ID.String()+"/password-checks", `{"password":"7788"}`, 204)
		for _, who := range []partyActor{player, alt} {
			app, _ := s.apply(t, who, room.ID, `,"password":"7788"`, 201)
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
	s.requireGuildCount(t, 0, `SELECT count(*) FROM party.party_password_grants WHERE account_id=$1 AND party_id=$2`, playerID, rooms[0].ID)
	s.requireGuildCount(t, 1, `SELECT count(*) FROM party.party_password_grants WHERE account_id=$1 AND party_id=$2`, playerID, rooms[1].ID)
	s.requireGuildCount(t, 1, `SELECT count(*) FROM party.party_members WHERE party_id=$1 AND character_id=$2 AND leave_reason='GUILD_LEFT'`, active.ID, player.characterID)
	require.Contains(t, s.notificationTypes(t, owner), "party.member_left")
	require.Len(t, filter(s.notificationTypes(t, player), "party.application_auto_cancelled"), 2)
	require.Zero(t, s.partyHistory(t, player, "").Total)
	r := s.membershipRequest(t, player, http.MethodGet, "/me/applications", "", 200)
	require.Contains(t, string(r.body), rooms[1].ID.String())
	require.NotContains(t, string(r.body), rooms[0].ID.String())
	s.joinGuildAs(t, player, target, "{}", "JOINED")
	s.membershipRequest(t, player, http.MethodGet, "/parties/"+rooms[0].ID.String(), "", 403)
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
