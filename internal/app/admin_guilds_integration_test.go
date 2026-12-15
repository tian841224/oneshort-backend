//go:build integration

// 用途：驗證管理端公會歷史分頁、強制解散涉及的資料與通知，以及提交失敗時的回滾。

package app_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestAdminGuilds_List(t *testing.T) {
	s := newAdminServer(t)
	admin := s.contentAdmin(t, "GADLIST")
	leader := s.member(t, "GADHOST", 100)
	player := s.member(t, "GADJOIN", 80)
	type guildPage struct {
		Items      []map[string]any `json:"items"`
		NextCursor *string          `json:"next_cursor"`
	}
	list := func(query string) guildPage {
		t.Helper()
		r := s.membershipRequest(t, admin, http.MethodGet, "/admin/guilds"+query, "", http.StatusOK)
		var page guildPage
		r.decode(t, &page)
		return page
	}
	require.Equal(t, guildPage{Items: []map[string]any{}}, list(""))
	old := s.membershipGuild(t, leader, `{"name":"楓葉_100%","join_mode":"PASSWORD","password":"秘密"}`)
	oldAt := s.clk.Now().UTC().Format(time.RFC3339Nano)
	s.clk.Advance(time.Minute)
	active := s.membershipGuild(t, leader, `{"name":"楓葉X1000","join_mode":"OPEN"}`)
	s.joinGuildAs(t, player, active, "{}", "JOINED")
	other := s.membershipGuild(t, leader, `{"name":"藍寶","join_mode":"OPEN"}`)
	at := s.clk.Now().UTC().Format(time.RFC3339Nano)
	s.clk.Advance(time.Minute)
	s.membershipRequest(t, leader, http.MethodDelete, old, "", http.StatusNoContent)
	disbanded := s.clk.Now().UTC().Format(time.RFC3339Nano)

	one := map[string]any{
		"id": strings.TrimPrefix(active, "/guilds/"), "name": "楓葉X1000", "is_active": true,
		"member_count": float64(2), "created_at": at, "disbanded_at": nil,
	}
	two := map[string]any{
		"id": strings.TrimPrefix(other, "/guilds/"), "name": "藍寶", "is_active": true,
		"member_count": float64(1), "created_at": at, "disbanded_at": nil,
	}
	past := map[string]any{
		"id": strings.TrimPrefix(old, "/guilds/"), "name": "楓葉_100%", "is_active": false,
		"member_count": float64(0), "created_at": oldAt, "disbanded_at": disbanded,
	}
	first, second := one, two
	if active < other {
		first, second = two, one
	}
	front := list("?limit=1")
	require.Equal(t, []map[string]any{first}, front.Items)
	require.NotNil(t, front.NextCursor)
	require.Equal(t, guildPage{Items: []map[string]any{second, past}}, list("?limit=2&cursor="+url.QueryEscape(*front.NextCursor)))
	require.Equal(t, guildPage{Items: []map[string]any{past}}, list("?q="+url.QueryEscape(" _100% ")))
	require.Equal(t, guildPage{Items: []map[string]any{past}}, list("?is_active=false"))
	require.Equal(t, guildPage{Items: []map[string]any{one}}, list("?is_active=true&q="+url.QueryEscape("楓葉")))
	for _, q := range []string{"%00", "a%0Ab", "%FF", strings.Repeat("q", 65)} {
		r := s.membershipRequest(t, admin, http.MethodGet, "/admin/guilds?q="+q, "", http.StatusBadRequest)
		require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, r).Code)
	}
}

func TestAdminGuilds_ForceDisband(t *testing.T) {
	s := newAdminServer(t)
	admin := s.contentAdmin(t, "GADDEL")
	leader, member := s.member(t, "GADOWN", 100), s.member(t, "GADMEM", 80)
	path := s.membershipGuild(t, leader, `{"name":"解散測試","join_mode":"OPEN"}`)
	id := strings.TrimPrefix(path, "/guilds/")
	other := s.membershipGuild(t, leader, `{"name":"另一個公會","join_mode":"OPEN"}`)
	s.joinGuildAs(t, member, path, "{}", "JOINED")
	s.membershipRequest(t, leader, http.MethodPatch, path, `{"join_mode":"APPROVAL"}`, http.StatusOK)
	s.joinGuildAs(t, s.member(t, "GADREQ", 80), path, "{}", "PENDING")
	closed := s.guildParty(t, path, leader)
	s.disbandParty(t, leader, closed.ID, http.StatusNoContent)
	room := s.guildParty(t, path, leader)
	s.apply(t, member, room.ID, "", http.StatusCreated)
	s.patchParty(t, leader, room.ID, `{"hidden":true}`, http.StatusOK)
	s.clk.Advance(time.Minute)
	when := s.clk.Now()
	admins := []partyActor{admin, s.contentAdmin(t, "GADDEL2")}
	results := make([]result, len(admins))
	testkit.RunConcurrently(len(admins), func(i int) error {
		results[i], _ = s.send(t, http.MethodDelete, "/admin"+path, randomIP(), admins[i].token, "")
		return nil
	})
	for _, r := range results {
		require.Equal(t, http.StatusNoContent, r.status, string(r.body))
		require.Empty(t, r.body)
	}
	s.clk.Advance(time.Minute)
	s.membershipRequest(t, admin, http.MethodDelete, "/admin"+path, "", http.StatusNoContent)
	s.membershipRequest(t, admin, http.MethodDelete, "/admin/guilds/"+uuid.NewString(), "", http.StatusNoContent)
	s.membershipRequest(t, leader, http.MethodGet, path, "", http.StatusNotFound)
	s.membershipRequest(t, leader, http.MethodGet, other, "", http.StatusOK)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guilds WHERE id=$1 AND NOT is_active AND updated_at=$2", id, when)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_members WHERE guild_id=$1", id)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_join_requests WHERE guild_id=$1 AND status='CANCELLED' AND decided_by IS NULL", id)
	s.guildRoomReason(t, room.ID, "GUILD_DISBANDED")
	s.guildRoomReason(t, closed.ID, "LEADER_CLOSED")
	s.requireGuildCount(t, 3, "SELECT count(*) FROM platform.outbox_events WHERE type='guild.disbanded' AND data->>'guild_id'=$1", id)
	for _, actor := range []partyActor{leader, member} {
		s.requireGuildCount(t, 1, "SELECT count(*) FROM platform.outbox_events WHERE type='guild.disbanded' AND room=$1", "account:"+s.membershipAccount(t, actor).String())
		require.Equal(t, 1, s.partyRevocations(t, room.ID, actor))
		require.Len(t, filter(s.notificationTypes(t, actor), "party.closed"), 1)
	}
	for _, actor := range admins {
		require.Empty(t, s.notificationTypes(t, actor))
	}
}

func TestAdminGuilds_ForceDisbandRollback(t *testing.T) {
	s := newAdminServer(t)
	admin, leader := s.contentAdmin(t, "GADFAIL"), s.member(t, "GADROLL", 100)
	path := s.membershipGuild(t, leader, `{"name":"保留公會","join_mode":"OPEN"}`)
	room := s.guildParty(t, path, leader)
	before := s.partyDetail(t, leader, room.ID)
	direct := s.watchGuildRevocations(t, leader)
	_, err := s.pool.Exec(t.Context(), `CREATE FUNCTION guild.reject_disband() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION '拒絕解散提交'; END $$`)
	require.NoError(t, err)
	_, err = s.pool.Exec(t.Context(), `CREATE CONSTRAINT TRIGGER reject_disband AFTER UPDATE ON guild.guilds
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NOT NEW.is_active) EXECUTE FUNCTION guild.reject_disband()`)
	require.NoError(t, err)
	r := s.membershipRequest(t, admin, http.MethodDelete, "/admin"+path, "", http.StatusInternalServerError)
	require.Equal(t, "SYSTEM_INTERNAL_ERROR", problem(t, r).Code)
	direct()
	require.Equal(t, before, s.partyDetail(t, leader, room.ID))
	s.membershipRequest(t, leader, http.MethodGet, path+"/members", "", http.StatusOK)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE type IN ('guild.disbanded','party.closed','subscription.revoked')")
	require.NotContains(t, s.notificationTypes(t, leader), "party.closed")
}
