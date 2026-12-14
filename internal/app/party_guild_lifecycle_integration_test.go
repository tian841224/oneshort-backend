//go:build integration

// 用途：以實際會員操作驗證離會交接、關團原因、權限撤銷與公會隊伍事件。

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
