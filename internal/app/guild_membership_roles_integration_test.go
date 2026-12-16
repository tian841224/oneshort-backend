//go:build integration

// 用途：透過真實 HTTP 與 WebSocket 驗證職務授權、會長交接、離會及撤銷訂閱。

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

func transferGuildBody(id uuid.UUID) string {
	return `{"account_id":"` + id.String() + `"}`
}

func TestAccountMerge_GuildRolesAndPreferences(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	source := s.member(t, "MGLEAD", 80)
	target := s.member(t, "MGMEMBER", 80)
	sourceID, targetID := s.membershipAccount(t, source), s.membershipAccount(t, target)
	joined := s.clk.Now()
	path := s.membershipGuild(t, source, `{"name":"合併公會","join_mode":"OPEN","capacity":3}`)
	guildID := strings.TrimPrefix(path, "/guilds/")
	announcement := s.createAnnouncement(t, source, path+"/announcements", `{"title":"集合","body_html":"集合地點"}`)
	s.clk.Advance(time.Second)
	s.joinGuildAs(t, target, path, "{}", "JOINED")
	leader := s.member(t, "MGOTHER", 90)
	s.joinGuildAs(t, leader, path, "{}", "JOINED")
	room := s.guildParty(t, path, leader)
	boss := s.raidTargetIDsByKind(t, "BOSS")[0]
	match := matchingFixture{identityServer: s, leader: source, guild: path, boss: boss}
	match.config(t, 2, true, false)
	alt := s.createSecondCharacter(t, source, "MGALT", "分身", 80)
	pref := func(id uuid.UUID, slot int) string {
		return fmt.Sprintf(`{"character_id":%q,"boss_ids":[%q],"time_slots":[1,%d],"confirmed_this_week":true}`, id, boss, slot)
	}
	s.membershipRequest(t, source, http.MethodPut, path+"/me/preferences", `{"items":[`+pref(source.characterID, 2)+","+pref(alt, 3)+"]}", http.StatusOK)
	s.membershipRequest(t, target, http.MethodPut, path+"/me/preferences", `{"items":[`+pref(target.characterID, 4)+"]}", http.StatusOK)
	s.membershipRequest(t, source, http.MethodDelete, "/me/characters/"+alt.String(), "", http.StatusNoContent)
	s.requireGuildCount(t, 3, "SELECT count(*) FROM guild.guild_weekly_participations")

	run := match.draft(t)
	systemID := uuid.New()
	_, err := s.pool.Exec(t.Context(), `INSERT INTO moderation.announcements (id, content, created_by, created_at)
		VALUES ($1, '系統公告', $2, $3)`, systemID, sourceID, s.clk.Now())
	require.NoError(t, err)
	// 連同停用角色的完整偏好和配對草案一起比對，避免只核對總數卻漏掉資料被改寫。
	snapshot := func() string {
		t.Helper()
		var data string
		require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT jsonb_build_object(
			'preferences', (SELECT jsonb_agg(p ORDER BY character_id) FROM guild.guild_member_preferences p WHERE guild_id=$1),
			'match', (SELECT to_jsonb(r) FROM guild.guild_match_runs r WHERE guild_id=$1 AND id=$2)
		)::text`, guildID, run.ID).Scan(&data))
		return data
	}
	before := snapshot()

	// 來源已離會或公會已解散時，歷史公告也要移轉署名。
	former := s.membershipGuild(t, leader, `{"name":"前公會","join_mode":"OPEN"}`)
	s.joinGuildAs(t, source, former, "{}", "JOINED")
	s.joinGuildAs(t, target, former, "{}", "JOINED")
	s.membershipRequest(t, leader, http.MethodPatch, former+"/members/"+sourceID.String(), `{"role":"OFFICER"}`, http.StatusNoContent)
	old := s.createAnnouncement(t, source, former+"/announcements", `{"title":"舊公告","body_html":"原文"}`)
	s.membershipRequest(t, source, http.MethodDelete, former+"/members/me", "", http.StatusNoContent)
	closed := s.membershipGuild(t, source, `{"name":"已解散","join_mode":"OPEN"}`)
	archive := s.createAnnouncement(t, source, closed+"/announcements", `{"title":"存檔","body_html":"原文"}`)
	s.membershipRequest(t, source, http.MethodDelete, closed, "", http.StatusNoContent)

	token := s.accountMergeToken(t, dc, source, target)
	target.token = s.confirmAccountMerge(t, target, token)

	s.requireGuildCount(t, 2, "SELECT count(*) FROM guild.guild_members WHERE guild_id=$1", guildID)
	s.requireGuildCount(t, 1, `SELECT count(*) FROM guild.guild_members WHERE guild_id=$1 AND account_id=$2 AND role='LEADER' AND joined_at=$3`, guildID, targetID, joined)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guilds WHERE id=$1 AND created_by=$2", guildID, sourceID)
	s.requireGuildCount(t, 3, "SELECT count(*) FROM guild.guild_member_preferences")
	require.JSONEq(t, before, snapshot())
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_match_runs WHERE guild_id=$1 AND id=$2 AND created_by=$3", guildID, run.ID, sourceID)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.announcements WHERE id=$1 AND created_by=$2", systemID, sourceID)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_weekly_participations WHERE character_id IN ($1,$2)", source.characterID, alt)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_weekly_participations WHERE character_id=$1", target.characterID)
	s.requireGuildCount(t, 1, `SELECT count(*) FROM platform.outbox_events WHERE type='subscription.revoked' AND room=$1
		AND data->'rooms' @> to_jsonb(ARRAY[$2::text,$3::text])`, "account:"+sourceID.String(), "guild:"+guildID, "guild:"+guildID+":officers")
	s.requireGuildCount(t, 1, `SELECT count(*) FROM platform.outbox_events WHERE type='subscription.revoked'
		AND room=$1 AND data->>'room'=$2`, realtime.AccountRoom(sourceID), realtime.PartyRoom(room.ID))
	s.requireGuildCount(t, 1, `SELECT count(*) FROM platform.outbox_events WHERE type='guild.announcement.updated'
		AND room=$1 AND data->>'announcement_id'=$2`, "guild:"+guildID, announcement.ID.String())
	announcement.AuthorAccountID = &targetID
	require.Equal(t, []guildAnnouncement{announcement}, s.announcements(t, target, path+"/announcements"))
	s.requireGuildCount(t, 2, "SELECT count(*) FROM guild.guild_announcements WHERE id IN ($1,$2) AND author_account_id=$3", old.ID, archive.ID, targetID)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE type='guild.announcement.updated' AND room=$1", "guild:"+archive.GuildID.String())
	url := former + "/announcements/" + old.ID.String()
	s.membershipRequest(t, target, http.MethodPatch, url, `{"title":"改標題"}`, http.StatusForbidden)
	s.membershipRequest(t, leader, http.MethodPatch, former+"/members/"+targetID.String(), `{"role":"OFFICER"}`, http.StatusNoContent)
	s.membershipRequest(t, target, http.MethodPatch, url, `{"title":"改標題"}`, http.StatusOK)
}

func TestGuildMembership_LeadershipRequiresMemberAccount(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GMVLD", 90)
	member := s.member(t, "GMVMB", 80)
	leaderID := s.membershipAccount(t, leader)
	memberID := s.membershipAccount(t, member)
	guestID := s.membershipAccount(t, s.guestActor(t))
	newGuild := func(t *testing.T) (string, string) {
		t.Helper()
		path := s.membershipGuild(t, leader, `{"name":"會長交接","join_mode":"OPEN"}`)
		guildID := strings.TrimPrefix(path, "/guilds/")
		// 訪客即使誤有幹部紀錄，也不能比正式會員優先接任。
		_, err := s.pool.Exec(t.Context(), `INSERT INTO guild.guild_members (guild_id, account_id, role, joined_at)
			VALUES ($1, $2, 'OFFICER', $3)`, guildID, guestID, s.clk.Now())
		require.NoError(t, err)
		s.clk.Advance(time.Second)
		s.joinGuildAs(t, member, path, "{}", "JOINED")
		return path, guildID
	}

	t.Run("拒絕指定訪客並交接給正式會員", func(t *testing.T) {
		path, guildID := newGuild(t)
		r := s.membershipRequest(t, leader, http.MethodPost, path+"/leadership-transfers", transferGuildBody(guestID), http.StatusNotFound)
		require.Equal(t, "GUILD_MEMBER_NOT_FOUND", problem(t, r).Code)
		r = s.membershipRequest(t, leader, http.MethodPatch, path+"/members/"+guestID.String(), `{"role":"MEMBER"}`, http.StatusNotFound)
		require.Equal(t, "GUILD_MEMBER_NOT_FOUND", problem(t, r).Code)
		s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_members WHERE guild_id = $1 AND account_id = $2 AND role = 'LEADER'", guildID, leaderID)
		s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE type = 'guild.member_role_changed' AND data->>'guild_id' = $1", guildID)
		s.membershipRequest(t, leader, http.MethodDelete, path+"/members/me", "", http.StatusNoContent)
		s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.active_members_v WHERE guild_id = $1 AND account_id = $2 AND role = 'LEADER'", guildID, memberID)
		s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_members WHERE guild_id = $1 AND account_id = $2 AND role = 'OFFICER'", guildID, guestID)
	})

	t.Run("只有訪客幹部時最後一位會員離會仍解散", func(t *testing.T) {
		path, guildID := newGuild(t)
		s.membershipRequest(t, member, http.MethodDelete, path+"/members/me", "", http.StatusNoContent)
		s.membershipRequest(t, leader, http.MethodDelete, path+"/members/me", "", http.StatusNoContent)
		s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guilds WHERE id = $1 AND NOT is_active", guildID)
		s.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_members WHERE guild_id = $1", guildID)
	})

	t.Run("只有訪客掛名會長時回滾成員異動", func(t *testing.T) {
		path, guildID := newGuild(t)
		_, err := s.pool.Exec(t.Context(), "UPDATE guild.guild_members SET role = 'MEMBER' WHERE guild_id = $1 AND account_id = $2", guildID, leaderID)
		require.NoError(t, err)
		_, err = s.pool.Exec(t.Context(), "UPDATE guild.guild_members SET role = 'LEADER' WHERE guild_id = $1 AND account_id = $2", guildID, guestID)
		require.NoError(t, err)
		r := s.membershipRequest(t, member, http.MethodDelete, path+"/members/me", "", http.StatusInternalServerError)
		require.Equal(t, "SYSTEM_INTERNAL_ERROR", problem(t, r).Code)
		s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_members WHERE guild_id = $1 AND account_id = $2 AND role = 'MEMBER'", guildID, memberID)
		s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE type = 'guild.member_left' AND data->>'guild_id' = $1", guildID)
	})
}

func TestGuildMembership_RolesAndRevocations(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GMRL", 90)
	officer := s.member(t, "GMRO", 60)
	member := s.member(t, "GMRM", 60)
	outsider := s.member(t, "GMRN", 70)
	leaderID := s.membershipAccount(t, leader)
	officerID := s.membershipAccount(t, officer)
	memberID := s.membershipAccount(t, member)
	path := s.membershipGuild(t, leader, `{"name":"成員管理","join_mode":"OPEN"}`)
	guildID := strings.TrimPrefix(path, "/guilds/")
	officerURL := path + "/members/" + officerID.String()
	memberURL := path + "/members/" + memberID.String()
	leaderURL := path + "/members/" + leaderID.String()
	transfer := path + "/leadership-transfers"
	s.joinGuildAs(t, officer, path, "{}", "JOINED")
	s.joinGuildAs(t, member, path, "{}", "JOINED")
	for _, role := range []string{"LEADER", "UNSUPPORTED", ""} {
		s.membershipRequest(t, leader, http.MethodPatch, officerURL, `{"role":"`+role+`"}`, http.StatusBadRequest)
	}
	s.membershipRequest(t, leader, http.MethodPost, transfer, `{"account_id":"bad"}`, http.StatusBadRequest)
	s.membershipRequest(t, leader, http.MethodPost, transfer, transferGuildBody(s.membershipAccount(t, outsider)), http.StatusNotFound)
	s.membershipRequest(t, leader, http.MethodPatch, officerURL, `{"role":"OFFICER"}`, http.StatusNoContent)
	for _, tc := range []struct {
		actor                partyActor
		method, target, body string
	}{
		{leader, http.MethodPatch, leaderURL, `{"role":"MEMBER"}`},
		{leader, http.MethodPost, transfer, transferGuildBody(leaderID)},
		{leader, http.MethodDelete, leaderURL, ""},
		{officer, http.MethodPatch, memberURL, `{"role":"OFFICER"}`},
		{officer, http.MethodPost, transfer, transferGuildBody(memberID)},
		{officer, http.MethodDelete, leaderURL, ""},
		{officer, http.MethodDelete, officerURL, ""},
		{member, http.MethodDelete, officerURL, ""},
	} {
		r := s.membershipRequest(t, tc.actor, tc.method, tc.target, tc.body, http.StatusForbidden)
		require.Equal(t, "GUILD_FORBIDDEN", problem(t, r).Code)
	}
	s.membershipRequest(t, outsider, http.MethodDelete, memberURL, "", http.StatusNotFound)
	s.membershipRequest(t, leader, http.MethodPatch, memberURL, `{"role":"OFFICER"}`, http.StatusNoContent)
	s.membershipRequest(t, officer, http.MethodDelete, memberURL, "", http.StatusForbidden)
	s.membershipRequest(t, leader, http.MethodPatch, memberURL, `{"role":"MEMBER"}`, http.StatusNoContent)
	s.membershipRequest(t, officer, http.MethodDelete, memberURL, "", http.StatusNoContent)
	s.membershipRequest(t, member, http.MethodGet, path+"/members", "", http.StatusNotFound)
	s.requireGuildCount(t, 2, "SELECT count(*) FROM platform.outbox_events WHERE type = 'guild.member_left' AND data->>'account_id' = $1 AND room IN ($2, $3)", memberID.String(), "guild:"+guildID, "account:"+memberID.String())
	s.requireGuildCount(t, 1, `SELECT count(*) FROM platform.outbox_events WHERE type = 'subscription.revoked' AND room = $1 AND data->'rooms' @> to_jsonb(ARRAY[$2::text,$3::text])`, "account:"+memberID.String(), "guild:"+guildID, "guild:"+guildID+":officers")

	ws := dialTestWS(t, s.srv, officer.token)
	startGatewayAndOutbox(t, s.container, false)
	readWSUntil(t, ws, func(e realtime.WireEvent) bool { return e.Type == realtime.EventSystemResync })
	subscribe := func(room string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		return lobbyWSCall(t, ctx, ws, map[string]string{"op": "subscribe", "ref": "sub", "room": room}).Op
	}
	guildRoom := "guild:" + guildID
	officersRoom := guildRoom + ":officers"
	require.Equal(t, "ack", subscribe(guildRoom))
	require.Equal(t, "ack", subscribe(officersRoom))
	s.membershipRequest(t, leader, http.MethodPatch, officerURL, `{"role":"MEMBER"}`, http.StatusNoContent)
	ev := readWSUntil(t, ws, func(e realtime.WireEvent) bool { return e.Type == realtime.EventSubscriptionRevoked })
	var revoked realtime.SubscriptionRevoked
	require.NoError(t, json.Unmarshal(ev.Data, &revoked))
	require.True(t, revoked.Matches(officersRoom))
	require.False(t, revoked.Matches(guildRoom))
	require.Equal(t, "ack", subscribe(guildRoom))
	require.NotEqual(t, "ack", subscribe(officersRoom))
	s.membershipRequest(t, officer, http.MethodGet, path+"/join-requests", "", http.StatusForbidden)
	s.membershipRequest(t, leader, http.MethodPost, transfer, transferGuildBody(officerID), http.StatusNoContent)
	s.membershipRequest(t, leader, http.MethodDelete, path, "", http.StatusForbidden)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_members WHERE role = 'LEADER' AND account_id = $1", officerID)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_members WHERE role = 'MEMBER' AND account_id = $1", leaderID)
	s.requireGuildCount(t, 1, `SELECT count(*) FROM platform.outbox_events WHERE type = 'subscription.revoked' AND room = $1 AND data->>'room' = $2`, "account:"+leaderID.String(), officersRoom)
	s.requireGuildCount(t, 2, `SELECT count(*) FROM platform.outbox_events WHERE type = 'guild.member_role_changed' AND data->>'account_id' = $1
		AND data->>'role' = 'LEADER' AND room IN ($2, $3)`, officerID.String(), guildRoom, "account:"+officerID.String())
	require.Equal(t, "ack", subscribe(officersRoom))
	s.membershipRequest(t, officer, http.MethodDelete, path+"/members/me", "", http.StatusNoContent)
	ev = readWSUntil(t, ws, func(e realtime.WireEvent) bool { return e.Type == realtime.EventSubscriptionRevoked })
	var removed realtime.SubscriptionRevoked
	require.NoError(t, json.Unmarshal(ev.Data, &removed))
	require.True(t, removed.Matches(guildRoom))
	require.True(t, removed.Matches(officersRoom))
	require.NotEqual(t, "ack", subscribe(guildRoom))
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_members WHERE role = 'LEADER' AND account_id = $1", leaderID)
	s.membershipRequest(t, leader, http.MethodDelete, path+"/members/me", "", http.StatusNoContent)
	s.membershipRequest(t, member, http.MethodPost, path+"/join-requests", "{}", http.StatusNotFound)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_members")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guilds WHERE is_active")
	s.requireGuildCount(t, 2, "SELECT count(*) FROM platform.outbox_events WHERE type = 'guild.disbanded'")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE room IN ('lobby','parties:public','broadcast')")
}

func TestGuildMembership_SuccessionAndConcurrentTransfers(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GMSL", 90)
	oldest := s.member(t, "GMSA", 90)
	officer := s.member(t, "GMSB", 90)
	newest := s.member(t, "GMSC", 90)
	path := s.membershipGuild(t, leader, `{"name":"交接","join_mode":"OPEN"}`)
	for _, actor := range []partyActor{oldest, officer, newest} {
		s.clk.Advance(time.Second)
		s.joinGuildAs(t, actor, path, "{}", "JOINED")
	}
	for _, actor := range []partyActor{newest, officer} {
		s.membershipRequest(t, leader, http.MethodPatch, path+"/members/"+s.membershipAccount(t, actor).String(), `{"role":"OFFICER"}`, http.StatusNoContent)
	}
	s.membershipRequest(t, leader, http.MethodDelete, path+"/members/me", "", http.StatusNoContent)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_members WHERE role = 'LEADER' AND account_id = $1", s.membershipAccount(t, officer))
	targets := []uuid.UUID{s.membershipAccount(t, oldest), s.membershipAccount(t, newest)}
	var replies [2]result
	testkit.RunConcurrently(2, func(i int) error {
		replies[i], _ = s.send(t, http.MethodPost, path+"/leadership-transfers", randomIP(), officer.token, transferGuildBody(targets[i]))
		return nil
	})
	require.ElementsMatch(t, []int{http.StatusNoContent, http.StatusForbidden}, []int{replies[0].status, replies[1].status})
	for i, reply := range replies {
		if reply.status == http.StatusNoContent {
			s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_members WHERE role = 'LEADER' AND account_id = $1", targets[i])
		}
	}
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_members WHERE role = 'LEADER'")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_members WHERE role = 'MEMBER' AND account_id = $1", s.membershipAccount(t, officer))
}
