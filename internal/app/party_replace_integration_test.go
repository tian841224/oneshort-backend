//go:build integration

// 用途：經由 HTTP 驗證整隊編輯的換格、版本衝突、離隊清理與通知。

package app_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type rosterEdit struct {
	Revision int64            `json:"revision"`
	Base     []map[string]any `json:"base_slots"`
	Slots    []map[string]any `json:"slots"`
	Removed  []uuid.UUID      `json:"removed_member_ids,omitempty"`
}

func editRoster(before partyBody) rosterEdit {
	edit := rosterEdit{Revision: before.Revision}
	for _, slot := range before.Slots {
		var memberID any
		if slot.Member != nil {
			memberID = slot.Member.MemberID
		}
		edit.Base = append(edit.Base, map[string]any{"id": slot.ID, "member_id": memberID})
		edit.Slots = append(edit.Slots, map[string]any{"id": slot.ID})
	}
	return edit
}

func (e rosterEdit) body(t *testing.T) string {
	t.Helper()
	b, err := json.Marshal(e)
	require.NoError(t, err)
	return string(b)
}

func (s identityServer) putRoster(t *testing.T, actor partyActor, id uuid.UUID, edit rosterEdit, want int) result {
	t.Helper()
	r, _ := s.send(t, http.MethodPut, "/parties/"+id.String(), randomIP(), actor.token, edit.body(t))
	require.Equal(t, want, r.status, string(r.body))
	return r
}

func TestPartyReplace_SwapPreservesMembership(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "REPHEAD", 80)
	player := s.member(t, "REPMOVE", 60)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t),
		`"slots":[{},{}]`, `"requires_password":true`, `"password":"3814"`), 201)
	s.apply(t, player, pb.ID, `,"password":"3814"`, 201)
	before := s.partyDetail(t, leader, pb.ID)
	head, member := before.Slots[0].Member, before.Slots[1].Member
	s.clk.Advance(time.Minute)
	edit := editRoster(before)
	edit.Slots[0]["member_id"] = member.MemberID
	edit.Slots[0]["min_level"] = 80
	edit.Slots[1]["member_id"] = head.MemberID
	edit.Slots[1]["min_level"] = 100

	s.putRoster(t, partyActor{}, pb.ID, edit, 401)
	s.putRoster(t, player, pb.ID, edit, 403)
	s.putRoster(t, leader, pb.ID, edit, 400)
	require.Equal(t, before, s.partyDetail(t, leader, pb.ID))

	edit.Slots[0]["min_level"] = 60
	var after partyBody
	s.putRoster(t, leader, pb.ID, edit, 200).decode(t, &after)
	require.Equal(t, before.Revision+1, after.Revision)
	require.Equal(t, "ACTIVE", after.Status)
	require.Nil(t, after.Password)
	require.Equal(t, member, after.Slots[0].Member)
	require.Equal(t, head, after.Slots[1].Member)
	require.Equal(t, 100, *after.Slots[1].MinLevel)
	require.Equal(t, "3814", *s.partyDetail(t, leader, pb.ID).Password)
	require.Zero(t, s.outboxCount(t, "party.member_left", pb.ID))
	require.Zero(t, s.partyRevocations(t, pb.ID, player))
	var exclusive []uuid.UUID
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT array_agg(character_id)
		FROM party.party_members WHERE party_id=$1 AND left_at IS NULL AND exclusive`, pb.ID).Scan(&exclusive))
	require.ElementsMatch(t, []uuid.UUID{leader.characterID, player.characterID}, exclusive)
}

func TestPartyReplace_RemovedAccount(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "REPLEAD", 80)
	player := s.member(t, "REPMAIN", 60)
	alt := s.leaveAlt(t, player, "REPALT")
	raid := s.firstRaidTargetID(t)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"slots":[{},{},{}]`), 201)
	s.apply(t, player, pb.ID, "", 201)
	s.apply(t, alt, pb.ID, "", 201)
	disableLegacyNotifications(t, s.pool, s.membershipAccount(t, player), s.clk.Now())
	disableLegacyNotifications(t, s.pool, s.membershipAccount(t, leader), s.clk.Now())
	before := s.partyDetail(t, leader, pb.ID)
	edit := editRoster(before)
	edit.Slots = edit.Slots[:2]
	edit.Slots[1]["member_id"] = nil
	s.putRoster(t, leader, pb.ID, edit, 400)
	require.Equal(t, before, s.partyDetail(t, leader, pb.ID))
	require.Zero(t, s.partyRevocations(t, pb.ID, player))

	checkDirect := s.watchPartyRevocations(t, pb.ID, player)
	edit.Removed = []uuid.UUID{before.Slots[2].Member.MemberID}
	var got partyBody
	s.putRoster(t, leader, pb.ID, edit, 200).decode(t, &got)
	checkDirect(1)
	require.Len(t, got.Slots, 2)
	require.Nil(t, got.Slots[1].Member)
	require.Equal(t, "RECRUITING", got.Status)
	require.Equal(t, before.Revision+1, got.Revision)
	require.Equal(t, 1, s.partyRevocations(t, pb.ID, player))
	require.Equal(t, 1, s.outboxCount(t, "party.member_left", pb.ID))
	var leftCount int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM messaging.notifications
		WHERE account_id=$1 AND type='party.member_left' AND data->>'party_id'=$2`, s.membershipAccount(t, leader), pb.ID.String()).Scan(&leftCount))
	require.Equal(t, 1, leftCount)
	require.NotContains(t, s.notificationTypes(t, player), "party.member_kicked")
	var data []byte
	var count int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) OVER (),n.data
		FROM messaging.notifications n JOIN identity.characters c ON c.account_id = n.account_id
		WHERE c.id = $1 AND n.type = 'party.member_removed' AND n.actor_character_id = $2`,
		player.characterID, leader.characterID).Scan(&count, &data))
	require.Equal(t, 1, count)
	require.JSONEq(t, fmt.Sprintf(`{"party_id":%q,"character_ids":[%q,%q],"reason":"REMOVED_BY_EDIT"}`,
		pb.ID, player.characterID, alt.characterID), string(data))
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.party_members
		WHERE party_id=$1 AND left_at IS NOT NULL AND leave_reason='REMOVED_BY_EDIT'`, pb.ID).Scan(&count))
	require.Equal(t, 2, count)
	next, _ := s.createParty(t, player, createBody(player.characterID, raid), 201)
	joined, _ := s.apply(t, alt, next.ID, "", 201)
	require.Equal(t, "ACCEPTED", joined.Status)
	require.Equal(t, "ACTIVE", s.partyDetail(t, player, next.ID).Status)
}

func TestPartyReplace_Conflicts(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "REPCON", 80)
	player := s.member(t, "REPLATE", 60)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{},{}]`), 201)
	s.apply(t, player, pb.ID, "", 201)
	stale := editRoster(pb)
	stale.Slots[2]["note"] = "別格"
	r := s.putRoster(t, leader, pb.ID, stale, 409)
	require.Equal(t, "PARTY_REVISION_CONFLICT", problem(t, r).Code)
	stale.Slots[1]["member_id"] = nil
	r = s.putRoster(t, leader, pb.ID, stale, 409)
	require.Equal(t, "PARTY_SLOT_CONFLICT", problem(t, r).Code)
	delete(stale.Slots[1], "member_id")
	stale.Slots[1]["note"] = "同一格"
	r = s.putRoster(t, leader, pb.ID, stale, 409)
	require.Equal(t, "PARTY_SLOT_CONFLICT", problem(t, r).Code)
	stale.Slots = stale.Slots[:1]
	r = s.putRoster(t, leader, pb.ID, stale, 409)
	require.Equal(t, "PARTY_SLOT_CONFLICT", problem(t, r).Code)
	latest := s.partyDetail(t, leader, pb.ID)
	require.Equal(t, pb.Revision+1, latest.Revision)
	edit := editRoster(latest)
	edit.Slots[2]["member_id"] = uuid.New()
	r = s.putRoster(t, leader, pb.ID, edit, 409)
	require.Equal(t, "PARTY_REPLACE_NEW_MEMBER", problem(t, r).Code)
	delete(edit.Slots[2], "member_id")
	edit.Slots[0]["member_id"] = nil
	r = s.putRoster(t, leader, pb.ID, edit, 409)
	require.Equal(t, "PARTY_LEADER_CANNOT_LEAVE", problem(t, r).Code)
	require.Equal(t, latest, s.partyDetail(t, leader, pb.ID))
	edit = editRoster(latest)
	edit.Slots[1]["member_id"] = nil
	s.removePartyMember(t, pb.ID, player, "me?all=true", 204)
	r = s.putRoster(t, leader, pb.ID, edit, 409)
	require.Equal(t, "PARTY_REVISION_CONFLICT", problem(t, r).Code)
}

func TestPartyReplace_PlaceholdersAndReorder(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "REPHOLD", 80)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"kind":"QUICK"`, `"slots":[{},{}]`), 201)
	edit := editRoster(pb)
	edit.Slots[0], edit.Slots[1] = edit.Slots[1], edit.Slots[0]
	edit.Slots[0]["placeholder_label"] = "預留"
	edit.Slots[0]["min_level"] = 100
	edit.Slots = append(edit.Slots, map[string]any{"note": "新增"})
	var first partyBody
	s.putRoster(t, leader, pb.ID, edit, 200).decode(t, &first)
	require.Len(t, first.Slots, 3)
	require.Equal(t, pb.Slots[1].ID, first.Slots[0].ID)
	require.Equal(t, "預留", *first.Slots[0].Member.PlaceholderLabel)
	require.Equal(t, uuid.Nil, first.Slots[0].Member.Character.ID)
	require.Nil(t, first.Slots[0].MinLevel)
	require.Equal(t, pb.Slots[0].Member, first.Slots[1].Member)
	require.Equal(t, "新增", first.Slots[2].Note)
	edit = editRoster(first)
	edit.Slots[2]["member_id"] = first.Slots[0].Member.MemberID
	edit.Slots[2]["placeholder_label"] = "預留一"
	edit.Slots = edit.Slots[1:]
	var second partyBody
	s.putRoster(t, leader, pb.ID, edit, 200).decode(t, &second)
	require.Len(t, second.Slots, 2)
	require.Equal(t, "ACTIVE", second.Status)
	require.Equal(t, first.Slots[0].Member.MemberID, second.Slots[1].Member.MemberID)
	require.Equal(t, "預留一", *second.Slots[1].Member.PlaceholderLabel)
	edit = editRoster(second)
	edit.Slots[1]["member_id"] = nil
	s.putRoster(t, leader, pb.ID, edit, 200)
	require.Nil(t, s.partyDetail(t, leader, pb.ID).Slots[1].Member)
	require.Zero(t, s.outboxCount(t, "party.member_left", pb.ID))
	require.Empty(t, s.notificationTypes(t, leader))
}

func TestPartyReplace_ClearPlaceholderAndMoveMember(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "REPRES", 80)
	player := s.member(t, "REPSIT", 60)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{},{}]`), 201)
	s.apply(t, player, pb.ID, "", 201)
	s.editSlot(t, leader, http.MethodPatch, fmt.Sprintf("/parties/%s/slots/%s", pb.ID, pb.Slots[2].ID),
		`{"placeholder_label":"預留"}`, 200)
	before := s.partyDetail(t, leader, pb.ID)
	edit := editRoster(before)
	edit.Slots[1]["member_id"] = nil
	edit.Slots[2]["member_id"] = before.Slots[1].Member.MemberID
	// 沒有交代舊佔位去向時不能直接覆蓋。
	s.putRoster(t, leader, pb.ID, edit, 400)
	edit.Slots[2]["placeholder_label"] = nil
	var after partyBody
	s.putRoster(t, leader, pb.ID, edit, 200).decode(t, &after)
	require.Nil(t, after.Slots[1].Member)
	require.Equal(t, before.Slots[1].Member, after.Slots[2].Member)
	require.Equal(t, before.Revision+1, after.Revision)
	require.Zero(t, s.outboxCount(t, "party.member_left", pb.ID))
	require.Zero(t, s.partyRevocations(t, pb.ID, player))
}

func TestPartyReplace_DifferentAccounts(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "REPALL", 80)
	a := s.member(t, "REPAONE", 70)
	b := s.member(t, "REPBONE", 60)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{},{}]`), 201)
	s.apply(t, a, pb.ID, "", 201)
	s.apply(t, b, pb.ID, "", 201)
	before := s.partyDetail(t, leader, pb.ID)
	wantLeader := append(s.notificationTypes(t, leader), "party.member_left", "party.member_left")
	wantA := append(s.notificationTypes(t, a), "party.member_removed")
	wantB := append(s.notificationTypes(t, b), "party.member_removed")
	edit := editRoster(before)
	edit.Slots[1]["member_id"] = nil
	edit.Slots[2]["member_id"] = nil
	s.putRoster(t, leader, pb.ID, edit, 200)
	require.Equal(t, 2, s.outboxCount(t, "party.member_left", pb.ID))
	require.Equal(t, 1, s.partyRevocations(t, pb.ID, a))
	require.Equal(t, 1, s.partyRevocations(t, pb.ID, b))
	require.ElementsMatch(t, wantLeader, s.notificationTypes(t, leader))
	require.ElementsMatch(t, wantA, s.notificationTypes(t, a))
	require.ElementsMatch(t, wantB, s.notificationTypes(t, b))
}

func TestPartyReplace_PendingApplications(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "REPPEND", 80)
	player := s.member(t, "REPWAIT", 60)
	pb := s.approvalParty(t, leader, s.firstRaidTargetID(t), `"slots":[{},{},{}]`)
	app, _ := s.apply(t, player, pb.ID, fmt.Sprintf(`,"preferred_slot_id":%q`, pb.Slots[2].ID), 201)
	edit := editRoster(s.partyDetail(t, leader, pb.ID))
	edit.Slots = edit.Slots[:2]
	var first partyBody
	s.putRoster(t, leader, pb.ID, edit, 200).decode(t, &first)
	var preferred uuid.UUID
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT preferred_slot_id FROM party.party_applications
		WHERE party_id=$1 AND id=$2 AND status='PENDING'`, pb.ID, app.ID).Scan(&preferred))
	require.Equal(t, pb.Slots[1].ID, preferred)
	edit = editRoster(first)
	edit.Slots[1]["min_level"] = 90
	s.putRoster(t, leader, pb.ID, edit, 200)
	status, reason := s.applicationStatus(t, app.ID)
	require.Equal(t, "CANCELLED", status)
	require.Equal(t, "NO_COMPATIBLE_SLOT", *reason)
}

func TestPartyReplace_ConcurrentWriters(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "REPRACE", 80)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), 201)
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make([]result, 2)
	for i := range results {
		edit := editRoster(pb)
		edit.Slots[1]["note"] = fmt.Sprintf("編輯 %d", i)
		body := edit.body(t)
		wg.Go(func() {
			<-start
			results[i], _ = s.send(t, http.MethodPut, "/parties/"+pb.ID.String(), randomIP(), leader.token, body)
		})
	}
	close(start)
	wg.Wait()
	require.ElementsMatch(t, []int{200, 409}, []int{results[0].status, results[1].status})
	after := s.partyDetail(t, leader, pb.ID)
	require.Equal(t, pb.Revision+1, after.Revision)
	for i, r := range results {
		if r.status == 200 {
			require.Equal(t, fmt.Sprintf("編輯 %d", i), after.Slots[1].Note)
		} else {
			require.Equal(t, "PARTY_REVISION_CONFLICT", problem(t, r).Code)
		}
	}
}

func TestPartyReplace_ShortenAndKeepOtherCharacters(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "REPBOSS", 90)
	player := s.member(t, "REPPART", 80)
	alt := s.leaveAlt(t, player, "REPPALT")
	own := s.leaveAlt(t, leader, "REPSELF")
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t),
		`"slots":[{},{},{},{},{},{}]`), 201)
	s.apply(t, player, pb.ID, "", 201)
	s.apply(t, alt, pb.ID, "", 201)
	s.editSlot(t, leader, http.MethodPatch, fmt.Sprintf("/parties/%s/slots/%s", pb.ID, pb.Slots[5].ID),
		fmt.Sprintf(`{"character_id":%q}`, own.characterID), 200)
	before := s.partyDetail(t, leader, pb.ID)
	edit := editRoster(before)
	edit.Slots = edit.Slots[:5]
	edit.Slots[3]["member_id"] = before.Slots[5].Member.MemberID
	edit.Slots[3]["min_level"] = 80
	s.putRoster(t, leader, pb.ID, edit, 400)
	edit.Slots[3]["min_level"] = 60
	edit.Slots[2]["member_id"] = nil
	checkDirect := s.watchPartyRevocations(t, pb.ID, player)
	var after partyBody
	s.putRoster(t, leader, pb.ID, edit, 200).decode(t, &after)
	checkDirect(0)
	require.Len(t, after.Slots, 5)
	require.Equal(t, before.Slots[5].Member, after.Slots[3].Member)
	require.Equal(t, before.Slots[1].Member, after.Slots[1].Member)
	require.Nil(t, after.Slots[2].Member)
	require.Zero(t, s.partyRevocations(t, pb.ID, player))
	require.Contains(t, s.notificationTypes(t, player), "party.member_removed")
	leaderNotes := s.notificationTypes(t, leader)
	edit = editRoster(after)
	edit.Slots[3]["member_id"] = nil
	s.putRoster(t, leader, pb.ID, edit, 200)
	require.Equal(t, leaderNotes, s.notificationTypes(t, leader))
	require.Zero(t, s.partyRevocations(t, pb.ID, leader))
}

func TestPartyReplace_Rollback(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "REPROLL", 90)
	player := s.member(t, "REPRET", 80)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{}]`), 201)
	s.apply(t, player, pb.ID, "", 201)
	before := s.partyDetail(t, leader, pb.ID)
	events := s.outboxCount(t, "party.updated", pb.ID)
	notes := s.notificationTypes(t, player)
	checkDirect := s.watchPartyRevocations(t, pb.ID, player)
	edit := editRoster(before)
	edit.Slots[0]["note"] = "不能留下"
	edit.Slots[1]["member_id"] = nil
	edit.Slots[1]["job_class_ids"] = []int16{-1}
	s.putRoster(t, leader, pb.ID, edit, 400)
	checkDirect(0)
	require.Equal(t, before, s.partyDetail(t, leader, pb.ID))
	require.Equal(t, events, s.outboxCount(t, "party.updated", pb.ID))
	require.Zero(t, s.outboxCount(t, "party.member_left", pb.ID))
	require.Zero(t, s.partyRevocations(t, pb.ID, player))
	require.Equal(t, notes, s.notificationTypes(t, player))
}

func TestPartyReplace_SeparateRoomSettings(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "REPROOM", 80)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{}]`), 201)
	edit := editRoster(pb)
	edit.Slots[1] = nil
	s.putRoster(t, leader, pb.ID, edit, 400)
	edit = editRoster(pb)
	edit.Slots[1]["note"] = "第二格"
	s.patchParty(t, leader, pb.ID, `{"channel":"18"}`, 200)
	r := s.putRoster(t, leader, pb.ID, edit, 409)
	require.Equal(t, "PARTY_REVISION_CONFLICT", problem(t, r).Code)
	current := s.partyDetail(t, leader, pb.ID)
	require.Empty(t, current.Slots[1].Note)
	edit.Revision = current.Revision
	var after partyBody
	s.putRoster(t, leader, pb.ID, edit, 200).decode(t, &after)
	require.Equal(t, "18", *after.Channel)
	require.Equal(t, "第二格", after.Slots[1].Note)
	require.Equal(t, pb.Revision+2, after.Revision)
}

func TestPartyReplace_ClosedPartyIsReadOnly(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "REPCLOSE", 80)
	late := s.member(t, "REPLATE", 80)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), http.StatusCreated)
	s.apply(t, late, pb.ID, "", http.StatusCreated)
	// 保留隊長席位，另一席位的加入時間晚於關團，不得列入關團名單或取得檢視權。
	_, err := s.pool.Exec(t.Context(),
		`UPDATE party.party_members SET joined_at=$3 WHERE party_id=$1 AND character_id=$2`,
		pb.ID, late.characterID, s.clk.Now().Add(time.Microsecond))
	require.NoError(t, err)
	_, err = s.pool.Exec(t.Context(),
		`UPDATE party.parties SET status='CLOSED', close_reason='LEADER_CLOSED', closed_at=$2 WHERE id=$1`, pb.ID, s.clk.Now())
	require.NoError(t, err)
	before := s.partyDetail(t, leader, pb.ID)
	require.Equal(t, "CLOSED", before.Status)
	require.False(t, before.Viewer.IsManager)
	require.False(t, before.Viewer.IsMember)
	require.NotNil(t, before.Slots[0].Member)
	require.Equal(t, leader.characterID, before.Slots[0].Member.Character.ID)
	require.Nil(t, before.Slots[1].Member)
	path := "/parties/" + pb.ID.String()
	s.readPartyAs(t, late, path, http.StatusNotFound)
	s.readPartyAs(t, leader, path+"/messages", http.StatusNotFound)
	edit := editRoster(before)
	edit.Slots[1]["note"] = "新的席位備註"
	r := s.putRoster(t, leader, pb.ID, edit, http.StatusNotFound)
	require.Equal(t, "PARTY_NOT_FOUND", problem(t, r).Code)
	require.Equal(t, before, s.partyDetail(t, leader, pb.ID))
	s.clk.Advance(72 * time.Hour)
	s.readPartyAs(t, leader, path, http.StatusNotFound)
}

func TestPartyReplace_HiddenPartyCleanup(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "REPHIDE", 80)
	player := s.member(t, "REPGONE", 60)
	other := s.member(t, "REPNONE", 60)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{}]`), 201)
	s.apply(t, player, pb.ID, "", 201)
	_, err := s.pool.Exec(t.Context(), `UPDATE party.parties SET status='HIDDEN', hidden_reason='MANUAL' WHERE id=$1`, pb.ID)
	require.NoError(t, err)
	// 模擬移出角色仍有待審紀錄。即使移出後再次出現相容空位，該筆申請也要結束。
	pending := uuid.New()
	_, err = s.pool.Exec(t.Context(), `INSERT INTO party.party_applications (id, party_id, character_id, status, created_at)
		VALUES ($1, $2, $3, 'PENDING', $4)`, pending, pb.ID, player.characterID, s.clk.Now())
	require.NoError(t, err)
	before := s.partyDetail(t, leader, pb.ID)
	publicChanges := s.outboxCount(t, "parties.changed", pb.ID)
	edit := editRoster(before)
	edit.Slots[1]["member_id"] = nil
	s.putRoster(t, other, pb.ID, edit, 404)
	require.Equal(t, before, s.partyDetail(t, leader, pb.ID))
	var after partyBody
	s.putRoster(t, leader, pb.ID, edit, 200).decode(t, &after)
	require.Equal(t, "HIDDEN", after.Status)
	require.Nil(t, after.Slots[1].Member)
	require.Equal(t, publicChanges, s.outboxCount(t, "parties.changed", pb.ID))
	status, reason := s.applicationStatus(t, pending)
	require.Equal(t, "CANCELLED", status)
	require.Equal(t, "REMOVED_BY_EDIT", *reason)
}

func TestPartyReplace_OfficerManagesSlotOpen(t *testing.T) {
	s := newIdentityServer(t)
	owner := s.member(t, "REPGOWN", 80)
	leader := s.member(t, "REPGLDR", 80)
	officer := s.member(t, "REPGOFF", 80)
	guildID := s.partyReadGuild(t, owner)
	s.addPartyReadMember(t, guildID, leader, "MEMBER")
	s.addPartyReadMember(t, guildID, officer, "OFFICER")
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t),
		`"scope":"GUILD"`, fmt.Sprintf(`"guild_id":%q`, guildID), `"slots":[{},{},{}]`), http.StatusCreated)

	// 幹部送出與目前相同的招募開關不算切換，可以照常編輯其他欄位，也能新增開放招募的席位。
	edit := editRoster(pb)
	edit.Slots[0]["is_open"] = true
	edit.Slots[1]["is_open"] = true
	edit.Slots[1]["note"] = "幹部編輯"
	edit.Slots = append(edit.Slots, map[string]any{"is_open": true})
	r := s.putRoster(t, officer, pb.ID, edit, http.StatusOK)
	var after partyBody
	r.decode(t, &after)
	require.Len(t, after.Slots, 4)
	require.Equal(t, "幹部編輯", after.Slots[1].Note)

	// 幹部能在整隊編輯中關閉既有席位，並新增關閉招募的席位。
	edit = editRoster(after)
	edit.Slots = append(edit.Slots, map[string]any{"is_open": false})
	edit.Slots[2]["is_open"] = false
	s.putRoster(t, officer, pb.ID, edit, http.StatusOK)
	changed := s.partyDetail(t, officer, pb.ID)
	require.Len(t, changed.Slots, 5)
	require.False(t, changed.Slots[2].IsOpen)
	require.False(t, changed.Slots[4].IsOpen)
	require.True(t, changed.Slots[3].IsOpen)

	path := "/parties/" + pb.ID.String() + "/slots/"
	s.editSlot(t, officer, http.MethodPatch, path+changed.Slots[2].ID.String(), `{"is_open":true}`, http.StatusOK)
	require.True(t, s.partyDetail(t, leader, pb.ID).Slots[2].IsOpen)
	s.editSlot(t, officer, http.MethodPatch, path+changed.Slots[0].ID.String(), `{"is_open":false}`, http.StatusConflict)
}
