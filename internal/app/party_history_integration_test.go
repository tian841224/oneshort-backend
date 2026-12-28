//go:build integration

// 用途：經由 HTTP 驗證個人參與歷史的帳號歸屬、離隊人數、保留期限與分頁。

package app_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

type partyHistoryItem struct {
	PartyID     uuid.UUID `json:"party_id"`
	Title       string    `json:"title"`
	Kind        string    `json:"kind"`
	Type        string    `json:"type"`
	JoinedAt    time.Time `json:"joined_at"`
	Role        string    `json:"role"`
	Status      string    `json:"status"`
	MemberCount int       `json:"member_count"`
}

type partyHistoryPage struct {
	Items      []partyHistoryItem `json:"items"`
	NextCursor *string            `json:"next_cursor"`
	Total      int                `json:"total"`
}

func (s identityServer) partyHistory(t *testing.T, actor partyActor, query string) partyHistoryPage {
	t.Helper()
	r, _ := s.send(t, http.MethodGet, "/me/party-history"+query, randomIP(), actor.token, "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.Equal(t, "no-store", r.header.Get("Cache-Control"))
	var page partyHistoryPage
	r.decode(t, &page)
	require.NotNil(t, page.Items)
	return page
}

func TestPartyHistory_SessionAndGuest(t *testing.T) {
	s := newIdentityServer(t)
	r, _ := s.send(t, http.MethodGet, "/me/party-history", randomIP(), "", "")
	require.Equal(t, http.StatusUnauthorized, r.status)
	require.Equal(t, "ACCESS_SESSION_REQUIRED", problem(t, r).Code)

	guest := s.guestActor(t)
	for _, query := range []string{"?limit=0", "?limit=101", "?cursor=bogus", "?cursor=e30"} {
		r, _ = s.send(t, http.MethodGet, "/me/party-history"+query, randomIP(), guest.token, "")
		require.Equal(t, http.StatusBadRequest, r.status, query)
		require.Equal(t, "REQUEST_VALIDATION_FAILED", problem(t, r).Code)
	}
	room, _ := s.createParty(t, guest, createBody(guest.characterID, s.firstRaidTargetID(t),
		`"kind":"QUICK"`, `"requires_password":true`, `"password":"7531"`, `"channel":"17"`), 201)
	r, _ = s.send(t, http.MethodGet, "/me/party-history", randomIP(), guest.token, "")
	require.Equal(t, http.StatusOK, r.status)
	require.JSONEq(t, fmt.Sprintf(`{"items":[{"party_id":%q,"kind":"QUICK","type":"BOSS",
		"title":"週末練王","joined_at":%q,"role":"LEADER","status":"JOINED","member_count":1}],"next_cursor":null,"total":1}`,
		room.ID, s.clk.Now().Format(time.RFC3339)), string(r.body))

	viewer := s.member(t, "HISVIEW", 60)
	s.enterQuick(t, viewer, room.ID, "7531", 204)
	r, _ = s.send(t, http.MethodGet, "/me/party-history", randomIP(), viewer.token, "")
	require.Equal(t, http.StatusOK, r.status)
	require.JSONEq(t, `{"items":[],"next_cursor":null,"total":0}`, string(r.body))
}

func TestPartyHistory_MultipleCharactersAndRejoining(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "HISLEAD", 80)
	player := s.member(t, "HISMAIN", 60)
	alt := s.leaveAlt(t, player)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{},{},{}]`), 201)
	s.clk.Advance(time.Minute)
	first := s.clk.Now()
	s.apply(t, player, room.ID, "", 201)
	s.clk.Advance(time.Minute)
	s.apply(t, alt, room.ID, "", 201)
	slotPath := fmt.Sprintf("/parties/%s/slots/%s", room.ID, room.Slots[3].ID)
	s.editSlot(t, leader, http.MethodPatch, slotPath, `{"placeholder_label":"預留"}`, 200)
	want := partyHistoryItem{PartyID: room.ID, Kind: "STANDARD", Type: "BOSS", Title: "週末練王", JoinedAt: first, Role: "MEMBER", Status: "JOINED", MemberCount: 4}
	check := func() {
		t.Helper()
		require.Equal(t, partyHistoryPage{Items: []partyHistoryItem{want}, Total: 1}, s.partyHistory(t, player, ""))
	}
	check()
	s.removePartyMember(t, room.ID, player, "me?character_id="+player.characterID.String(), 204)
	want.MemberCount = 3
	check()
	s.clk.Advance(time.Minute)
	s.apply(t, player, room.ID, "", 201)
	s.removePartyMember(t, room.ID, player, "me?all=true", 204)
	s.editSlot(t, leader, http.MethodPatch, slotPath, `{"placeholder_label":null}`, 200)
	s.patchParty(t, leader, room.ID, `{"title":"改練等","type":"TRAINING","target_raid_id":null,"target_map_id":1001}`, 200)
	want.MemberCount, want.Title, want.Type, want.Status = 4, "改練等", "TRAINING", "LEFT"
	check()

	s.clk.Advance(time.Minute)
	s.apply(t, alt, room.ID, "", 201)
	want.MemberCount, want.Status = 2, "JOINED"
	check()
	member := s.partyDetail(t, leader, room.ID).Slots[1].Member
	require.NotNil(t, member)
	s.removePartyMember(t, room.ID, leader, member.MemberID.String(), 204)
	// 同一時間另一位玩家補位，不能改變被踢者離隊時的人數。
	s.apply(t, s.member(t, "HISNEXT", 60), room.ID, "", 201)
	want.Status = "LEFT"
	check()
}

func TestPartyHistory_LastDepartureAtSameTime(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "HISTIME", 80)
	player := s.member(t, "HISFIRST", 60)
	alt := s.leaveAlt(t, player)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{},{}]`), 201)
	s.apply(t, player, room.ID, "", 201)
	s.clk.Advance(time.Minute)
	s.apply(t, alt, room.ID, "", 201)
	// 後加入的角色先走。兩筆操作的時間相同，只有最後一筆離隊人數符合帳號歷史。
	s.removePartyMember(t, room.ID, alt, "me?character_id="+alt.characterID.String(), 204)
	s.removePartyMember(t, room.ID, player, "me?all=true", 204)
	got := s.partyHistory(t, player, "")
	require.Len(t, got.Items, 1)
	require.Equal(t, 2, got.Items[0].MemberCount)
}

func TestPartyHistory_LastDepartureWithClockSkew(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "HISCLOCK", 80)
	player := s.member(t, "HISMAIN", 60)
	alt := s.leaveAlt(t, player)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{},{}]`), 201)
	s.apply(t, player, room.ID, "", 201)
	s.apply(t, alt, room.ID, "", 201)
	s.clk.Advance(time.Minute)
	s.removePartyMember(t, room.ID, player, "me?character_id="+player.characterID.String(), 204)
	active := s.partyHistory(t, player, "")
	require.Len(t, active.Items, 1)
	require.Equal(t, 2, active.Items[0].MemberCount)

	// 最後一個角色在時鐘稍慢的執行個體離隊，應保留這批離隊前的兩人。
	s.clk.Advance(-time.Millisecond)
	s.removePartyMember(t, room.ID, player, "me?all=true", 204)
	active.Items[0].Status = "LEFT"
	require.Equal(t, active, s.partyHistory(t, player, ""))
}

func TestPartyHistory_ClosedRosterWithoutSnapshot(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "HISLDR", 80)
	player := s.member(t, "HISMAIN", 60)
	alt := s.leaveAlt(t, player)
	other := s.member(t, "HISOTHER", 60)
	path := s.membershipGuild(t, leader, `{"name":"關團紀錄","join_mode":"OPEN"}`)
	s.joinGuildAs(t, player, path, "{}", "JOINED")
	s.joinGuildAs(t, other, path, "{}", "JOINED")
	room := s.guildParty(t, path, leader, `"slots":[{},{},{},{},{}]`)
	for _, actor := range []partyActor{player, alt, other} {
		s.apply(t, actor, room.ID, "", http.StatusCreated)
	}
	slot := fmt.Sprintf("/parties/%s/slots/%s", room.ID, room.Slots[4].ID)
	s.editSlot(t, leader, http.MethodPatch, slot, `{"placeholder_label":"預留"}`, http.StatusOK)
	s.clk.Advance(time.Minute)
	s.removePartyMember(t, room.ID, player, "me?character_id="+alt.characterID.String(), http.StatusNoContent)
	s.clk.Advance(time.Minute)
	s.removePartyMember(t, room.ID, other, "me?all=true", http.StatusNoContent)
	// 另一台主機的時鐘稍慢。關團前已離隊的人，離隊時間反而晚於關團時間。
	s.clk.Advance(-time.Millisecond)
	s.disbandParty(t, leader, room.ID, http.StatusNoContent)
	// 還原未記錄關團時間與人數的舊席位，保留較早離隊的快照與手動佔位。
	tag, err := s.pool.Exec(t.Context(), `UPDATE party.party_members
		SET left_at=NULL, leave_reason=NULL, left_revision=NULL, member_count_at_leave=NULL
		WHERE party_id=$1 AND character_id IS NOT NULL AND leave_reason='PARTY_CLOSED'`, room.ID)
	require.NoError(t, err)
	require.EqualValues(t, 2, tag.RowsAffected())
	check := func(t *testing.T, actor partyActor, status string, count int) {
		t.Helper()
		history := s.partyHistory(t, actor, "")
		require.Equal(t, 1, history.Total)
		require.Len(t, history.Items, 1)
		require.Equal(t, room.ID, history.Items[0].PartyID)
		require.Equal(t, status, history.Items[0].Status)
		require.Equal(t, count, history.Items[0].MemberCount)
	}
	t.Run("舊席位不沿用分身先離隊的快照", func(t *testing.T) { check(t, player, "CLOSED", 3) })
	t.Run("關團名單排除已離隊者", func(t *testing.T) { check(t, leader, "CLOSED", 3) })
	t.Run("已離隊者沿用本人快照", func(t *testing.T) { check(t, other, "LEFT", 4) })
	t.Run("缺少離隊快照時只算當時已加入的有效席位", func(t *testing.T) {
		tag, err := s.pool.Exec(t.Context(), `UPDATE party.party_members
			SET left_revision=NULL, member_count_at_leave=NULL WHERE party_id=$1 AND character_id=$2`,
			room.ID, other.characterID)
		require.NoError(t, err)
		require.EqualValues(t, 1, tag.RowsAffected())
		check(t, other, "LEFT", 4)
		// 這筆未結束的舊席位晚於關團才加入，時間卻早於上一台主機記錄的離隊時間。
		_, err = s.pool.Exec(t.Context(), `INSERT INTO party.party_members
			(id, party_id, slot_id, role, exclusive, placeholder_label, joined_at)
			VALUES (gen_random_uuid(), $1, $2, 'MEMBER', false, '關團後', $3)`,
			room.ID, room.Slots[2].ID, s.clk.Now().Add(time.Microsecond))
		require.NoError(t, err)
		check(t, other, "LEFT", 4)
	})
	s.clk.Advance(4 * 24 * time.Hour)
	require.Equal(t, 1, s.partyHistory(t, player, "").Total)
	s.clk.Advance(3*24*time.Hour - time.Microsecond)
	t.Run("保留期間從關團時起算", func(t *testing.T) { check(t, player, "CLOSED", 3) })
	s.clk.Advance(time.Microsecond)
	require.Zero(t, s.partyHistory(t, player, "").Total)
}

func TestPartyHistory_ReplacementCountsWholeRoster(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "HISHEAD", 80)
	a, b := s.member(t, "HISONE", 60), s.member(t, "HISTWO", 60)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{},{},{},{}]`), 201)
	s.editSlot(t, leader, http.MethodPatch, fmt.Sprintf("/parties/%s/slots/%s", room.ID, room.Slots[1].ID), `{"placeholder_label":"預留"}`, 200)
	s.apply(t, a, room.ID, "", 201)
	s.apply(t, b, room.ID, "", 201)
	edit := editRoster(s.partyDetail(t, leader, room.ID))
	for _, slot := range edit.Slots[1:4] {
		slot["member_id"] = nil
	}
	edit.Slots[4]["placeholder_label"] = "新預留"
	s.putRoster(t, leader, room.ID, edit, 200)
	for _, player := range []partyActor{a, b} {
		got := s.partyHistory(t, player, "")
		require.Len(t, got.Items, 1)
		require.Equal(t, 4, got.Items[0].MemberCount)
		require.Equal(t, 1, s.partyRevocations(t, room.ID, player))
		require.Len(t, filter(s.notificationTypes(t, player), "party.member_removed"), 1)
	}
	require.Equal(t, 2, s.partyHistory(t, leader, "").Items[0].MemberCount)
}

func TestPartyHistory_GuestClosureStaysSeparate(t *testing.T) {
	s := newIdentityServer(t)
	member := s.quickLoginMember(t, "HISUSER", 60)
	raid := s.firstRaidTargetID(t)
	original, _ := s.createParty(t, member, createBody(member.characterID, raid), 201)
	s.logoutBeforeGuest(t, member)
	s.clk.Advance(time.Minute)
	guest := s.guestActor(t)
	room, _ := s.createParty(t, guest, createBody(guest.characterID, raid, `"kind":"QUICK"`), 201)
	s.editSlot(t, guest, http.MethodPatch, fmt.Sprintf("/parties/%s/slots/%s", room.ID, room.Slots[1].ID), `{"placeholder_label":"預留"}`, 200)
	r, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token, `{"intent":"login","account_name":"HISUSER","pin":"1234"}`)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.NotEmpty(t, cookies)
	member.token = cookies[0].Value
	got := s.partyHistory(t, member, "")
	require.Equal(t, 1, got.Total)
	require.Len(t, got.Items, 1)
	require.Equal(t, original.ID, got.Items[0].PartyID)
	require.Equal(t, "LEADER", got.Items[0].Role)
	require.Equal(t, 1, got.Items[0].MemberCount)
	var count int
	var leftRevision, closedRevision int64
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT m.member_count_at_leave, m.left_revision, p.revision
		FROM party.party_members m JOIN party.parties p ON p.id=m.party_id
		WHERE m.party_id=$1 AND m.character_id=$2 AND p.status='CLOSED' AND p.close_reason='LEADER_EXPIRED' AND m.leave_reason='PARTY_CLOSED'`, room.ID, guest.characterID).Scan(&count, &leftRevision, &closedRevision))
	require.Equal(t, 2, count)
	require.Equal(t, closedRevision, leftRevision)
}

func TestPartyHistory_InactiveCharacterAndRetention(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "HISLDR", 80)
	player := s.member(t, "HISOWN", 60)
	alt := s.leaveAlt(t, player)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	s.apply(t, alt, room.ID, "", 201)
	deleted, _ := s.send(t, http.MethodDelete, "/me/characters/"+alt.characterID.String(), randomIP(), player.token, "")
	require.Equal(t, http.StatusNoContent, deleted.status)
	const day = 24 * time.Hour
	now := s.clk.Now()
	oldest := now.Add(-90 * day)
	_, err := s.pool.Exec(t.Context(), `INSERT INTO party.party_members
		(id,party_id,character_id,role,exclusive,joined_at,left_at,leave_reason)
		VALUES (gen_random_uuid(),$1,$2,'LEADER',false,$3,$4,'MERGE_CONFLICT')`,
		room.ID, alt.characterID, oldest, now.Add(-60*day))
	require.NoError(t, err)
	_, err = s.pool.Exec(t.Context(), `UPDATE party.party_members SET joined_at=$2 WHERE party_id=$1 AND left_at IS NULL`,
		room.ID, now.Add(-40*day))
	require.NoError(t, err)
	before := s.partyHistory(t, player, "")
	require.Len(t, before.Items, 1)
	require.Equal(t, oldest, before.Items[0].JoinedAt)
	require.Equal(t, "LEADER", before.Items[0].Role)
	require.Equal(t, 2, before.Items[0].MemberCount)
	require.Equal(t, "JOINED", before.Items[0].Status)

	// 沒有人數快照的舊成員紀錄，依當時的在隊區間計算。
	_, err = s.pool.Exec(t.Context(), `UPDATE party.party_members SET left_at=$2, leave_reason='LEFT'
		WHERE party_id=$1 AND character_id=$3 AND left_at IS NULL`, room.ID, now.Add(-7*day+time.Microsecond), alt.characterID)
	require.NoError(t, err)
	before.Items[0].Status = "LEFT"
	require.Equal(t, before, s.partyHistory(t, player, ""))
	s.apply(t, s.member(t, "HISNEW", 60), room.ID, "", 201)
	require.Equal(t, before, s.partyHistory(t, player, ""))
	// 後加入的角色留到關團，仍不計入先前的離隊人數。
	s.disbandParty(t, leader, room.ID, http.StatusNoContent)
	require.Equal(t, before, s.partyHistory(t, player, ""))
	s.clk.Advance(time.Microsecond)
	require.Equal(t, partyHistoryPage{Items: []partyHistoryItem{}}, s.partyHistory(t, player, ""))
}

func TestPartyHistory_KeysetAndTotal(t *testing.T) {
	s := newIdentityServer(t)
	owner := s.member(t, "HISPAGE", 60)
	// 最新的一隊 ID 最小，其餘二十隊同時加入，以 ID 決定跨頁順序。
	_, err := s.pool.Exec(t.Context(), `WITH rooms AS (
		INSERT INTO party.parties (id,kind,scope,timing,type,target_custom_name,title,note,requires_password,
			requires_approval,allow_unlinked,show_channel_on_card,status,close_reason,closed_at,last_activity_at,active_until,revision,created_at,updated_at)
		SELECT ('00000000-0000-4000-8000-' || lpad(n::text,12,'0'))::uuid,'STANDARD','PUBLIC','IMMEDIATE',
			'BOSS','目標',n::text,'',false,false,true,false,'CLOSED','LEADER_CLOSED',$2,$2,$2,1,$2,$2
		FROM generate_series(0,20) AS n RETURNING id,title
	)
	INSERT INTO party.party_members (id,party_id,character_id,role,exclusive,joined_at,left_at,leave_reason)
	SELECT gen_random_uuid(),id,$1,'MEMBER',false,
		CASE WHEN title='0' THEN $2::timestamptz ELSE $2::timestamptz - interval '1 day' END,$2,'LEFT' FROM rooms`,
		owner.characterID, s.clk.Now())
	require.NoError(t, err)
	first := s.partyHistory(t, owner, "")
	require.Equal(t, 21, first.Total)
	require.Len(t, first.Items, 20)
	require.Equal(t, "0", first.Items[0].Title)
	require.Equal(t, "20", first.Items[1].Title)
	require.Equal(t, "2", first.Items[19].Title)
	require.NotNil(t, first.NextCursor)
	query := "?cursor=" + *first.NextCursor
	last := s.partyHistory(t, owner, query)
	require.Equal(t, 21, last.Total)
	require.Len(t, last.Items, 1)
	require.Equal(t, "1", last.Items[0].Title)
	require.Nil(t, last.NextCursor)
	require.Len(t, s.partyHistory(t, owner, "?limit=100").Items, 21)
	_, err = s.pool.Exec(t.Context(), "DELETE FROM party.parties WHERE id=$1", last.Items[0].PartyID)
	require.NoError(t, err)
	require.Equal(t, partyHistoryPage{Items: []partyHistoryItem{}, Total: 20}, s.partyHistory(t, owner, query))
}

func TestPartyHistory_LeaveCountConstraint(t *testing.T) {
	s := newIdentityServer(t)
	owner := s.member(t, "HISCK", 60)
	room, _ := s.createParty(t, owner, createBody(owner.characterID, s.firstRaidTargetID(t)), 201)
	for _, n := range []int{0, 1, 7} {
		_, err := s.pool.Exec(t.Context(), `UPDATE party.party_members SET member_count_at_leave=$2, left_revision=2,
			left_at=CASE WHEN $2::smallint<>1 THEN joined_at END,
			leave_reason=CASE WHEN $2::smallint<>1 THEN 'PARTY_CLOSED' END WHERE party_id=$1`, room.ID, n)
		require.True(t, db.IsCheckViolation(err, "party_members_member_count_at_leave_ck"), "n=%d, err=%v", n, err)
	}
	for _, revision := range []any{nil, int64(0)} {
		_, err := s.pool.Exec(t.Context(), `UPDATE party.party_members SET member_count_at_leave=1, left_revision=$2,
			left_at=joined_at, leave_reason='PARTY_CLOSED' WHERE party_id=$1`, room.ID, revision)
		require.True(t, db.IsCheckViolation(err, "party_members_left_revision_ck"), "revision=%v, err=%v", revision, err)
	}
}
