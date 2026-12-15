//go:build integration

// 用途：從管理路由驗證全站隊伍的篩選及可見欄位，以及強制關團的交易、通知與訂閱。

package app_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestAdminParties_ListAllStatusesAndFilter(t *testing.T) {
	s := newAdminServer(t)
	admin, leader := s.contentAdmin(t, "PALIST"), s.member(t, "PALEAD", 80)
	raid := s.firstRaidTargetID(t)
	closed, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"kind":"QUICK"`, `"requires_password":true`, `"password":"pass"`), 201)
	createdAt := s.clk.Now().Format(time.RFC3339Nano)
	s.clk.Advance(time.Minute)
	s.disbandParty(t, leader, closed.ID, 204)
	closedAt := s.clk.Now().Format(time.RFC3339Nano)
	s.clk.Advance(73 * time.Hour)
	owner := s.member(t, "PAOWNER", 80)
	path := s.membershipGuild(t, owner, `{"name":"管理清單","join_mode":"OPEN"}`)
	guildID := strings.TrimPrefix(path, "/guilds/")
	hidden := s.guildParty(t, path, owner)
	s.patchParty(t, owner, hidden.ID, `{"hidden":true}`, 200)
	hiddenAt := s.clk.Now().Format(time.RFC3339Nano)
	full, _ := s.createParty(t, leader, createBody(leader.characterID, raid), 201)
	s.apply(t, s.member(t, "PAMEMBER", 60), full.ID, "", 201)
	s.clk.Advance(time.Minute)
	open := s.guildParty(t, path, owner, fmt.Sprintf(`"scheduled_at":%q`, s.clk.Now().Add(time.Hour).Format(time.RFC3339)))

	list := func(query string) result {
		t.Helper()
		return s.membershipRequest(t, admin, http.MethodGet, "/admin/parties"+query, "", 200)
	}
	first, second := hidden.ID.String(), full.ID.String()
	if first < second {
		first, second = second, first
	}
	page := func(query string, want ...string) *string {
		t.Helper()
		var body struct {
			Items []map[string]any `json:"items"`
			Next  *string          `json:"next_cursor"`
		}
		list(query).decode(t, &body)
		require.Len(t, body.Items, len(want))
		for i, id := range want {
			require.Equal(t, id, body.Items[i]["id"])
		}
		return body.Next
	}
	cursor := page("?limit=2", open.ID.String(), first)
	require.NotNil(t, cursor)
	require.Nil(t, page("?limit=2&cursor="+url.QueryEscape(*cursor), second, closed.ID.String()))
	require.Nil(t, page("?status=ACTIVE", full.ID.String()))
	require.Nil(t, page("?guild_id="+guildID, open.ID.String(), hidden.ID.String()))
	require.JSONEq(t, fmt.Sprintf(`{"items":[{"id":%q,"title":"週末練王","kind":"STANDARD","type":"BOSS","scope":"GUILD",
		"guild_id":%q,"target_name":%q,"status":"HIDDEN","created_at":%q,"closed_at":null,"close_reason":null}],"next_cursor":null}`,
		hidden.ID, guildID, hidden.Target.Name, hiddenAt), string(list("?status=HIDDEN&guild_id="+guildID).body))
	require.JSONEq(t, fmt.Sprintf(`{"items":[{"id":%q,"title":"週末練王","kind":"QUICK","type":"BOSS","scope":"PUBLIC",
		"guild_id":null,"target_name":%q,"status":"CLOSED","created_at":%q,"closed_at":%q,"close_reason":"LEADER_CLOSED"}],"next_cursor":null}`,
		closed.ID, closed.Target.Name, createdAt, closedAt), string(list("?status=CLOSED").body))
	require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(list("?status=CLOSED&guild_id="+guildID).body))
	for query, code := range map[string]string{
		"?status=closed": "PARTY_INVALID",
		"?guild_id=x":    "REQUEST_VALIDATION_FAILED",
		"?limit=101":     "REQUEST_VALIDATION_FAILED",
		"?cursor=broken": "REQUEST_VALIDATION_FAILED",
	} {
		r := s.membershipRequest(t, admin, http.MethodGet, "/admin/parties"+query, "", 400)
		require.Equal(t, code, problem(t, r).Code, query)
	}
}

func TestAdminParties_ForceCloseHiddenGuildParty(t *testing.T) {
	s := newAdminServer(t)
	admin, owner := s.contentAdmin(t, "PACLOSE"), s.member(t, "PAOWNER", 80)
	member, applicant := s.member(t, "PAMEMBER", 60), s.member(t, "PAWAIT", 60)
	path := s.membershipGuild(t, owner, `{"name":"全站關團","join_mode":"OPEN"}`)
	for _, actor := range []partyActor{member, applicant} {
		s.joinGuildAs(t, actor, path, "{}", "JOINED")
	}
	room := s.guildParty(t, path, owner, `"requires_approval":true`)
	accepted, _ := s.apply(t, member, room.ID, "", 201)
	s.review(t, owner, room.ID, accepted.ID, "accept", 200)
	waiting, _ := s.apply(t, applicant, room.ID, "", 201)
	s.patchParty(t, owner, room.ID, `{"hidden":true}`, 200)
	require.Equal(t, "PARTY_NOT_FOUND", problem(t, s.disbandParty(t, admin, room.ID, 404)).Code)
	before := s.outboxCount(t, "parties.changed", room.ID)
	direct := s.watchPartyRevocations(t, room.ID, member)
	closePath := "/admin/parties/" + room.ID.String()
	s.membershipRequest(t, admin, http.MethodDelete, closePath, "", 204)
	direct(1)
	for _, target := range []string{closePath, "/admin/parties/" + uuid.NewString()} {
		r := s.membershipRequest(t, admin, http.MethodDelete, target, "", 404)
		require.Equal(t, "PARTY_NOT_FOUND", problem(t, r).Code)
	}
	s.guildRoomReason(t, room.ID, "ADMIN")
	s.requireGuildCount(t, 2, `SELECT count(*) FROM party.party_members WHERE party_id=$1 AND left_at IS NOT NULL AND leave_reason='PARTY_CLOSED'`, room.ID)
	status, reason := s.applicationStatus(t, waiting.ID)
	require.Equal(t, "CANCELLED", status)
	require.NotNil(t, reason)
	require.Equal(t, "PARTY_CLOSED", *reason)
	require.Contains(t, s.notificationTypes(t, applicant), "party.application_auto_cancelled")
	for _, actor := range []partyActor{member, owner} {
		require.Equal(t, 1, s.partyRevocations(t, room.ID, actor))
		require.Len(t, filter(s.notificationTypes(t, actor), "party.closed"), 1)
	}
	for _, actor := range []partyActor{admin, applicant} {
		require.NotContains(t, s.notificationTypes(t, actor), "party.closed")
	}
	s.requireGuildCount(t, 2, `SELECT count(*) FROM messaging.notifications WHERE type='party.closed'
		AND actor_character_id IS NULL AND data=$1::jsonb`, fmt.Sprintf(`{"party_id":%q,"close_reason":"ADMIN"}`, room.ID))
	s.requireGuildCount(t, before+1, `SELECT count(*) FROM platform.outbox_events WHERE type='parties.changed'
		AND data->>'party_id'=$1 AND room=$2`, room.ID.String(), "guild:"+strings.TrimPrefix(path, "/guilds/"))
	require.Equal(t, before+1, s.outboxCount(t, "parties.changed", room.ID))
}

func TestAdminParties_ForceCloseWaitsForOfficerPromotion(t *testing.T) {
	s := newAdminServer(t)
	admin, owner := s.contentAdmin(t, "PACLOSE"), s.member(t, "PAOWNER", 80)
	member := s.member(t, "PANEWOFF", 60)
	path := s.membershipGuild(t, owner, `{"name":"升職與關團","join_mode":"OPEN"}`)
	s.joinGuildAs(t, member, path, "{}", "JOINED")
	room := s.guildParty(t, path, owner)
	memberID := s.membershipAccount(t, member)
	direct := s.watchGuildRevocations(t, member)

	// 會長已取得公會鎖，等候目標成員列時，關團仍須等待升職結果才能列出應撤銷訂閱的幹部。
	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM guild.guild_members
		WHERE guild_id=$1 AND account_id=$2 FOR UPDATE`, strings.TrimPrefix(path, "/guilds/"), memberID).Scan(&blocker))
	promoted := make(chan result, 1)
	go func() {
		r, _ := s.send(t, http.MethodPatch, path+"/members/"+memberID.String(), randomIP(), owner.token, `{"role":"OFFICER"}`)
		promoted <- r
	}()
	promotion := s.waitForPartyQueryLock(t, blocker, "guild.guild_members")
	closed := make(chan result, 1)
	go func() {
		r, _ := s.send(t, http.MethodDelete, "/admin/parties/"+room.ID.String(), randomIP(), admin.token, "")
		closed <- r
	}()
	s.waitForPartyQueryLock(t, promotion, "guild.guilds")
	require.NoError(t, tx.Commit(ctx))
	for _, done := range []chan result{promoted, closed} {
		select {
		case r := <-done:
			require.Equal(t, http.StatusNoContent, r.status, string(r.body))
		case <-time.After(6 * time.Second):
			t.Fatal("等待升職與關團完成逾時")
		}
	}
	s.guildRoomReason(t, room.ID, "ADMIN")
	direct("party:" + room.ID.String())
	require.NotContains(t, s.notificationTypes(t, member), "party.closed")
}

func TestAdminParties_ConcurrentCloseNotifiesSeatedAdmin(t *testing.T) {
	s := newAdminServer(t)
	admins := []partyActor{s.contentAdmin(t, "PAHOST"), s.contentAdmin(t, "PASEAT")}
	room, _ := s.createParty(t, admins[0], createBody(admins[0].characterID, s.firstRaidTargetID(t), `"slots":[{},{}]`), 201)
	s.apply(t, admins[1], room.ID, "", 201)
	results := make([]result, len(admins))
	testkit.RunConcurrently(len(results), func(i int) error {
		results[i], _ = s.send(t, http.MethodDelete, "/admin/parties/"+room.ID.String(), randomIP(), admins[i].token, "")
		return nil
	})
	require.ElementsMatch(t, []int{204, 404}, []int{results[0].status, results[1].status})
	s.guildRoomReason(t, room.ID, "ADMIN")
	for i, actor := range admins {
		if results[i].status == http.StatusNotFound {
			require.Equal(t, "PARTY_NOT_FOUND", problem(t, results[i]).Code)
		}
		require.Len(t, filter(s.notificationTypes(t, actor), "party.closed"), 1)
		require.Equal(t, 1, s.partyRevocations(t, room.ID, actor))
	}
}

func TestAdminParties_RollbackKeepsTeamAndSubscriptions(t *testing.T) {
	s := newAdminServer(t)
	admin, leader := s.contentAdmin(t, "PAROLL"), s.member(t, "PALEAD", 80)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	checkDirect := s.watchPartyRevocations(t, room.ID, leader)
	_, err := s.pool.Exec(t.Context(), `CREATE FUNCTION party.reject_admin_close() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION '拒絕關團提交'; END $$;
		CREATE CONSTRAINT TRIGGER reject_admin_close AFTER UPDATE ON party.parties
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.status='CLOSED') EXECUTE FUNCTION party.reject_admin_close()`)
	require.NoError(t, err)
	r := s.membershipRequest(t, admin, http.MethodDelete, "/admin/parties/"+room.ID.String(), "", 500)
	require.Equal(t, "SYSTEM_INTERNAL_ERROR", problem(t, r).Code)
	checkDirect(0)
	require.Equal(t, room, s.partyDetail(t, leader, room.ID))
	require.NotContains(t, s.notificationTypes(t, leader), "party.closed")
	require.Zero(t, s.outboxCount(t, "party.closed", room.ID))
	require.Zero(t, s.partyRevocations(t, room.ID, leader))
}
