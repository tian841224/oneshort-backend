//go:build integration

// 用途：驗證站內通知帶有發生當下的隊伍或公會名稱：各類隊伍通知與入會審核的完整 data、
// 之後改名不影響舊通知、同一次操作影響多隊時各帶自己的名稱，以及沒有名稱的舊通知仍可讀取。

package app_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const (
	noticeTitle   = "週末練王"
	noticeRenamed = "平日練王"
)

type noticeItem struct {
	ID   uuid.UUID       `json:"id"`
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

func (s identityServer) notices(t *testing.T, actor partyActor, typ string) []noticeItem {
	t.Helper()
	r, _ := s.send(t, http.MethodGet, "/me/notifications?limit=100", randomIP(), actor.token, "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var page struct {
		Items []noticeItem `json:"items"`
	}
	r.decode(t, &page)
	var out []noticeItem
	for _, item := range page.Items {
		if item.Type == typ {
			out = append(out, item)
		}
	}
	return out
}

func decodedJSON(t *testing.T, raw []byte) any {
	t.Helper()
	var v any
	require.NoError(t, json.Unmarshal(raw, &v), string(raw))
	return v
}

// requireNotices 以完整 data 比對本人這個類型的全部通知，通知列表與即時事件的內容必須相同。
func (s identityServer) requireNotices(t *testing.T, actor partyActor, typ string, want ...string) {
	t.Helper()
	expected := make([]any, 0, len(want))
	for _, w := range want {
		expected = append(expected, decodedJSON(t, []byte(w)))
	}
	listed := make([]any, 0, len(want))
	for _, item := range s.notices(t, actor, typ) {
		listed = append(listed, decodedJSON(t, item.Data))
	}
	require.ElementsMatch(t, expected, listed, "%s 的通知列表", typ)

	rows, err := s.pool.Query(t.Context(), `SELECT data->'data' FROM platform.outbox_events
		WHERE type='notification.created' AND room=$1 AND data->>'type'=$2`, "account:"+s.membershipAccount(t, actor).String(), typ)
	require.NoError(t, err)
	defer rows.Close()
	sent := make([]any, 0, len(want))
	for rows.Next() {
		var raw []byte
		require.NoError(t, rows.Scan(&raw))
		sent = append(sent, decodedJSON(t, raw))
	}
	require.NoError(t, rows.Err())
	require.ElementsMatch(t, expected, sent, "%s 的即時事件", typ)
}

func applicationNotice(party, application uuid.UUID, title string) string {
	return fmt.Sprintf(`{"party_id":%q,"application_id":%q,"party_title":%q}`, party, application, title)
}

func cancelledNotice(party, application uuid.UUID, reason, title string) string {
	return fmt.Sprintf(`{"party_id":%q,"application_id":%q,"reason":%q,"party_title":%q}`, party, application, reason, title)
}

func TestNotificationNames_ApplicationNoticesKeepTitleAfterRename(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "NNLEAD", 80)
	accepted, rejected := s.member(t, "NNACC", 60), s.member(t, "NNREJ", 60)
	party := s.approvalParty(t, leader, s.firstRaidTargetID(t), `"slots":[{},{},{}]`)
	first, _ := s.apply(t, accepted, party.ID, "", http.StatusCreated)
	second, _ := s.apply(t, rejected, party.ID, "", http.StatusCreated)
	s.review(t, leader, party.ID, first.ID, "accept", http.StatusOK)
	s.review(t, leader, party.ID, second.ID, "reject", http.StatusOK)

	s.patchParty(t, leader, party.ID, `{"title":"`+noticeRenamed+`"}`, http.StatusOK)

	s.requireNotices(t, leader, "party.application_created",
		applicationNotice(party.ID, first.ID, noticeTitle), applicationNotice(party.ID, second.ID, noticeTitle))
	s.requireNotices(t, accepted, "party.application_accepted", applicationNotice(party.ID, first.ID, noticeTitle))
	s.requireNotices(t, rejected, "party.application_rejected", applicationNotice(party.ID, second.ID, noticeTitle))

	notice := s.notices(t, accepted, "party.application_accepted")[0]
	read, _ := s.send(t, http.MethodPatch, "/me/notifications/"+notice.ID.String(), randomIP(), accepted.token, `{"read":true}`)
	require.Equal(t, http.StatusOK, read.status, string(read.body))
	var updated noticeItem
	read.decode(t, &updated)
	require.JSONEq(t, applicationNotice(party.ID, first.ID, noticeTitle), string(updated.Data))

	// 改名後才發生的通知使用新名稱。
	seat := s.partyDetail(t, leader, party.ID).Slots[1].Member
	require.Equal(t, accepted.characterID, seat.Character.ID)
	s.removePartyMember(t, party.ID, leader, seat.MemberID.String(), http.StatusNoContent)
	s.requireNotices(t, accepted, "party.member_kicked",
		fmt.Sprintf(`{"party_id":%q,"character_id":%q,"party_title":%q}`, party.ID, accepted.characterID, noticeRenamed))
}

func TestNotificationNames_MemberAndLifecycleNotices(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "NNHOST", 80)
	leaver, removed, stayer := s.member(t, "NNGONE", 60), s.member(t, "NNOUT", 60), s.member(t, "NNSTAY", 60)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{},{},{}]`), http.StatusCreated)
	var joined []string
	for _, player := range []partyActor{leaver, removed, stayer} {
		s.apply(t, player, party.ID, "", http.StatusCreated)
		joined = append(joined, fmt.Sprintf(`{"party_id":%q,"character_id":%q,"party_title":%q}`, party.ID, player.characterID, noticeTitle))
	}
	s.requireNotices(t, leader, "party.member_joined", joined...)

	s.removePartyMember(t, party.ID, leaver, "me?all=true", http.StatusNoContent)
	s.requireNotices(t, leader, "party.member_left", fmt.Sprintf(`{"party_id":%q,"character_ids":[%q],"reason":"LEFT","party_title":%q}`,
		party.ID, leaver.characterID, noticeTitle))

	before := s.partyDetail(t, leader, party.ID)
	edit := editRoster(before)
	for i, slot := range before.Slots {
		if slot.Member == nil {
			continue
		}
		edit.Slots[i]["member_id"] = slot.Member.MemberID
		if slot.Member.Character.ID == removed.characterID {
			edit.Slots[i]["member_id"] = nil
			edit.Removed = []uuid.UUID{slot.Member.MemberID}
		}
	}
	s.putRoster(t, leader, party.ID, edit, http.StatusOK)
	s.requireNotices(t, removed, "party.member_removed", fmt.Sprintf(`{"party_id":%q,"character_ids":[%q],"reason":"REMOVED_BY_EDIT","party_title":%q}`,
		party.ID, removed.characterID, noticeTitle))

	s.sweepAfter(t, time.Hour)
	s.requireNotices(t, stayer, "party.idle_warning", fmt.Sprintf(`{"party_id":%q,"stage":"WARNED","party_title":%q}`, party.ID, noticeTitle))

	s.disbandParty(t, leader, party.ID, http.StatusNoContent)
	s.requireNotices(t, stayer, "party.closed", fmt.Sprintf(`{"party_id":%q,"close_reason":"LEADER_CLOSED","party_title":%q}`, party.ID, noticeTitle))
	// 房間事件維持原本內容，名稱只放在個人通知。
	s.requireGuildCount(t, 0, `SELECT count(*) FROM platform.outbox_events WHERE type LIKE 'party.%' AND data ? 'party_title'`)
}

func TestNotificationNames_CancelledElsewhereUsesEachPartyTitle(t *testing.T) {
	s := newIdentityServer(t)
	player := s.member(t, "NNMULTI", 60)
	raid := s.firstRaidTargetID(t)
	var want []string
	for i, title := range []string{"乙隊", "丙隊"} {
		host := s.member(t, fmt.Sprintf("NNWAIT%d", i), 80)
		party := s.approvalParty(t, host, raid, `"title":"`+title+`"`)
		app, _ := s.apply(t, player, party.ID, "", http.StatusCreated)
		want = append(want, cancelledNotice(party.ID, app.ID, "ACCEPTED_ELSEWHERE", title))
	}
	host := s.member(t, "NNOPEN", 80)
	open, _ := s.createParty(t, host, createBody(host.characterID, raid, `"title":"甲隊"`), http.StatusCreated)
	s.apply(t, player, open.ID, "", http.StatusCreated)
	s.requireNotices(t, player, "party.application_auto_cancelled", want...)
}

func TestNotificationNames_RenameTogetherWithCancellationKeepsPreviousTitle(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)

	leader, applicant := s.member(t, "NNSETL", 80), s.member(t, "NNSETP", 60)
	party := s.approvalParty(t, leader, raid)
	app, _ := s.apply(t, applicant, party.ID, "", http.StatusCreated)
	s.patchParty(t, leader, party.ID, `{"title":"`+noticeRenamed+`","requires_approval":false,"requires_password":true,"password":"3814"}`, http.StatusOK)
	s.requireNotices(t, applicant, "party.application_auto_cancelled", cancelledNotice(party.ID, app.ID, "SETTINGS_CHANGED", noticeTitle))

	// 預約隊伍轉為即時時，已在其他即時隊伍的申請人也會被取消。
	host, busy, other := s.member(t, "NNTIMEL", 80), s.member(t, "NNTIMEP", 60), s.member(t, "NNTIMEO", 80)
	scheduled := s.approvalParty(t, host, raid, `"scheduled_at":"2099-01-01T00:00:00Z"`)
	pending, _ := s.apply(t, busy, scheduled.ID, "", http.StatusCreated)
	live, _ := s.createParty(t, other, createBody(other.characterID, raid), http.StatusCreated)
	s.apply(t, busy, live.ID, "", http.StatusCreated)
	s.patchParty(t, host, scheduled.ID, `{"title":"`+noticeRenamed+`","scheduled_at":null}`, http.StatusOK)
	s.requireNotices(t, busy, "party.application_auto_cancelled", cancelledNotice(scheduled.ID, pending.ID, "ACCEPTED_ELSEWHERE", noticeTitle))
}

func TestNotificationNames_GuildDepartureAndDisbandKeepPartyTitle(t *testing.T) {
	s := newIdentityServer(t)
	owner, player, member := s.member(t, "NNGOWN", 80), s.member(t, "NNGOUT", 60), s.member(t, "NNGMEM", 60)
	path := s.membershipGuild(t, owner, `{"name":"楓之谷","join_mode":"OPEN"}`)
	s.joinGuildAs(t, player, path, "{}", "JOINED")
	s.joinGuildAs(t, member, path, "{}", "JOINED")
	waiting := s.guildParty(t, path, owner, `"title":"公會遠征"`, `"requires_approval":true`, `"scheduled_at":"2099-01-01T00:00:00Z"`)
	app, _ := s.apply(t, player, waiting.ID, "", http.StatusCreated)
	active := s.guildParty(t, path, owner, `"title":"公會練王"`)
	s.apply(t, player, active.ID, "", http.StatusCreated)
	s.apply(t, member, active.ID, "", http.StatusCreated)

	s.membershipRequest(t, owner, http.MethodDelete, path+"/members/"+s.membershipAccount(t, player).String(), "", http.StatusNoContent)
	s.requireNotices(t, player, "party.application_auto_cancelled", cancelledNotice(waiting.ID, app.ID, "GUILD_LEFT", "公會遠征"))
	s.requireNotices(t, owner, "party.member_left", fmt.Sprintf(`{"party_id":%q,"character_ids":[%q],"reason":"GUILD_LEFT","party_title":"公會練王"}`,
		active.ID, player.characterID))

	s.membershipRequest(t, owner, http.MethodDelete, path, "", http.StatusNoContent)
	s.requireNotices(t, member, "party.closed", fmt.Sprintf(`{"party_id":%q,"close_reason":"GUILD_DISBANDED","party_title":"公會練王"}`, active.ID))
}

func TestNotificationNames_GuildReviewKeepsGuildNameAfterRename(t *testing.T) {
	s := newIdentityServer(t)
	leader, rejected, accepted := s.member(t, "NNGLEAD", 80), s.member(t, "NNGREJ", 60), s.member(t, "NNGACC", 60)
	path := s.membershipGuild(t, leader, `{"name":"楓之谷","join_mode":"APPROVAL"}`)
	guildID := strings.TrimPrefix(path, "/guilds/")
	review := func(actor partyActor, body string) uuid.UUID {
		t.Helper()
		s.joinGuildAs(t, actor, path, "{}", "PENDING")
		pending := s.pendingGuildPage(t, leader, path, "")
		require.Len(t, pending.Items, 1)
		id := pending.Items[0].ID
		s.membershipRequest(t, leader, http.MethodPatch, path+"/join-requests/"+id.String(), body, http.StatusNoContent)
		return id
	}
	rejectedID := review(rejected, `{"action":"reject"}`)
	acceptedID := review(accepted, `{"action":"accept"}`)
	s.membershipRequest(t, leader, http.MethodPatch, path, `{"name":"新楓之谷"}`, http.StatusOK)

	s.requireNotices(t, rejected, "guild.join_request_reviewed",
		fmt.Sprintf(`{"guild_id":%q,"request_id":%q,"status":"REJECTED","reason":null,"guild_name":"楓之谷"}`, guildID, rejectedID))
	s.requireNotices(t, accepted, "guild.join_request_reviewed",
		fmt.Sprintf(`{"guild_id":%q,"request_id":%q,"status":"ACCEPTED","reason":null,"guild_name":"楓之谷"}`, guildID, acceptedID))

	var event string
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT data::text FROM platform.outbox_events
		WHERE type='guild.join_request.reviewed' AND data->>'request_id'=$1`, rejectedID.String()).Scan(&event))
	require.JSONEq(t, fmt.Sprintf(`{"guild_id":%q,"request_id":%q,"status":"REJECTED","reason":null}`, guildID, rejectedID), event)
}

// 等待鎖定期間提交的改名已經生效，通知要使用新名稱。
func TestNotificationNames_ReadAfterLock(t *testing.T) {
	s := newIdentityServer(t)
	leader, applicant := s.member(t, "NNLOCKL", 80), s.member(t, "NNLOCKP", 60)
	party := s.approvalParty(t, leader, s.firstRaidTargetID(t))
	app, _ := s.apply(t, applicant, party.ID, "", http.StatusCreated)
	path := s.membershipGuild(t, leader, `{"name":"楓之谷","join_mode":"APPROVAL"}`)
	s.joinGuildAs(t, applicant, path, "{}", "PENDING")
	request := s.pendingGuildPage(t, leader, path, "").Items[0].ID
	guildID := strings.TrimPrefix(path, "/guilds/")

	for _, tc := range []struct {
		table, rename, id, path, body string
		status                        int
	}{
		{
			"party.parties", `UPDATE party.parties SET title=$1 WHERE id=$2 RETURNING pg_backend_pid()`, party.ID.String(),
			fmt.Sprintf("/parties/%s/applications/%s", party.ID, app.ID), `{"action":"accept"}`, http.StatusOK,
		},
		{
			"guild.guilds", `UPDATE guild.guilds SET name=$1 WHERE id=$2 RETURNING pg_backend_pid()`, guildID,
			path + "/join-requests/" + request.String(), `{"action":"reject"}`, http.StatusNoContent,
		},
	} {
		tx, err := s.pool.Begin(t.Context())
		require.NoError(t, err)
		defer func() { _ = testkit.Rollback(tx) }()
		var blocker int
		require.NoError(t, tx.QueryRow(t.Context(), tc.rename, noticeRenamed, tc.id).Scan(&blocker))
		finished := make(chan result, 1)
		go func() {
			r, _ := s.send(t, http.MethodPatch, tc.path, randomIP(), leader.token, tc.body)
			finished <- r
		}()
		s.waitForPartyQueryLock(t, blocker, tc.table)
		require.NoError(t, tx.Commit(t.Context()))
		select {
		case r := <-finished:
			require.Equal(t, tc.status, r.status, string(r.body))
		case <-time.After(6 * time.Second):
			t.Fatal("等待審核逾時")
		}
	}
	s.requireNotices(t, applicant, "party.application_accepted", applicationNotice(party.ID, app.ID, noticeRenamed))
	s.requireNotices(t, applicant, "guild.join_request_reviewed",
		fmt.Sprintf(`{"guild_id":%q,"request_id":%q,"status":"REJECTED","reason":null,"guild_name":%q}`, guildID, request, noticeRenamed))
}

// 欄位加入前寫入的通知沒有名稱，讀取時維持沒有這個鍵。
func TestNotificationNames_ExistingNoticesStayWithoutName(t *testing.T) {
	s := newIdentityServer(t)
	reader := s.member(t, "NNOLD", 60)
	account := s.membershipAccount(t, reader)
	id, other := uuid.NewString(), uuid.NewString()
	for typ, data := range map[string]string{
		"party.application_accepted":       fmt.Sprintf(`{"party_id":%q,"application_id":%q}`, id, other),
		"party.application_auto_cancelled": fmt.Sprintf(`{"party_id":%q,"application_id":%q,"reason":"PARTY_CLOSED"}`, id, other),
		"party.member_joined":              fmt.Sprintf(`{"party_id":%q,"character_id":%q}`, id, other),
		"party.member_left":                fmt.Sprintf(`{"party_id":%q,"character_ids":[%q],"reason":"KICKED"}`, id, other),
		"party.member_removed":             fmt.Sprintf(`{"party_id":%q,"character_ids":[%q],"reason":"REMOVED_BY_EDIT"}`, id, other),
		"party.closed":                     fmt.Sprintf(`{"party_id":%q,"close_reason":"EMPTY"}`, id),
		"party.idle_warning":               fmt.Sprintf(`{"party_id":%q,"stage":"FINAL_WARNED"}`, id),
		"guild.join_request_reviewed":      fmt.Sprintf(`{"guild_id":%q,"request_id":%q,"status":"ACCEPTED","reason":null}`, id, other),
	} {
		_, err := s.pool.Exec(t.Context(), `INSERT INTO messaging.notifications (id,account_id,type,data,created_at)
			VALUES (gen_random_uuid(),$1,$2,$3,$4)`, account, typ, data, s.clk.Now())
		require.NoError(t, err)
		items := s.notices(t, reader, typ)
		require.Len(t, items, 1, typ)
		require.JSONEq(t, data, string(items[0].Data), typ)
	}
}
