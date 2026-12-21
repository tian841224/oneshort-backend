//go:build integration

// 用途：從 HTTP 驗證席位條件、佔位、隊長放入自己的角色、待審申請與活動排他。
package app_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func (s identityServer) editSlot(t *testing.T, a partyActor, method, path, body string, want int) result {
	t.Helper()
	r, _ := s.send(t, method, path, randomIP(), a.token, body)
	require.Equal(t, want, r.status, string(r.body))
	return r
}

func TestPartySlot_Manage(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "SLOTLEAD", 80)
	other := s.member(t, "SLOTUSER", 60)
	pb := s.approvalParty(t, leader, s.firstRaidTargetID(t))
	path := "/parties/" + pb.ID.String() + "/slots"
	ids := s.slotIDs(t, pb.ID)
	occupied := path + "/" + ids[0].String()
	open := path + "/" + ids[1].String()
	s.editSlot(t, other, http.MethodPost, path, "{}", 403)
	s.editSlot(t, other, http.MethodPatch, open, `{"note":"不可更改"}`, 403)
	s.editSlot(t, other, http.MethodDelete, open, "", 403)
	s.editSlot(t, leader, http.MethodPatch, path+"/"+uuid.NewString(), `{"note":"別隊"}`, 404)
	s.editSlot(t, leader, http.MethodDelete, occupied, "", 409)
	s.editSlot(t, leader, http.MethodPatch, occupied, `{"placeholder_label":"取代隊長"}`, 409)
	s.editSlot(t, leader, http.MethodPatch, open, `{"min_level":101}`, 400)
	s.editSlot(t, leader, http.MethodPatch, open, `{"job_class_ids":[-1]}`, 400)
	s.editSlot(t, leader, http.MethodPatch, open, `{"placeholder_label":""}`, 400)
	app, _ := s.apply(t, other, pb.ID, "", 201)
	s.editSlot(t, leader, http.MethodPatch, open, `{"min_level":70}`, 200)
	status, reason := s.applicationStatus(t, app.ID)
	require.Equal(t, "CANCELLED", status)
	require.Equal(t, "NO_COMPATIBLE_SLOT", *reason)
	r := s.editSlot(t, leader, http.MethodPatch, open, `{"placeholder_label":"預留","min_level":null}`, 200)
	var slot struct {
		ID       uuid.UUID `json:"id"`
		MinLevel *int      `json:"min_level"`
		MaxLevel *int      `json:"max_level"`
		Member   struct {
			Label string `json:"placeholder_label"`
		} `json:"member"`
	}
	r.decode(t, &slot)
	require.Equal(t, ids[1], slot.ID)
	require.Equal(t, "預留", slot.Member.Label)
	require.Nil(t, slot.MinLevel)
	require.Equal(t, 100, *slot.MaxLevel)
	require.Equal(t, "ACTIVE", s.partyDetail(t, leader, pb.ID).Status)
	s.editSlot(t, leader, http.MethodDelete, open, "", 409)
	s.editSlot(t, leader, http.MethodPatch, open, `{"placeholder_label":"改名"}`, 200)
	s.editSlot(t, leader, http.MethodPatch, open, `{"placeholder_label":null}`, 200)
	require.Equal(t, "RECRUITING", s.partyDetail(t, leader, pb.ID).Status)
	s.editSlot(t, leader, http.MethodPost, path, `{"note":"新增"}`, 201)
	app, _ = s.apply(t, other, pb.ID, fmt.Sprintf(`,"preferred_slot_id":%q`, ids[1]), 201)
	s.editSlot(t, leader, http.MethodDelete, open, "", 204)
	after := s.partyDetail(t, leader, pb.ID)
	require.Len(t, after.Slots, 2)
	require.Equal(t, 2, after.Slots[1].SlotOrder)
	require.Equal(t, pb.Revision+6, after.Revision)
	var preferred uuid.UUID
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT preferred_slot_id FROM party.party_applications WHERE id=$1 AND status='PENDING'`, app.ID).Scan(&preferred))
	require.Equal(t, s.slotIDs(t, pb.ID)[1], preferred)
	for range 4 {
		s.editSlot(t, leader, http.MethodPost, path, "{}", 201)
	}
	s.editSlot(t, leader, http.MethodPost, path, "{}", 409)
	require.Len(t, s.partyDetail(t, leader, pb.ID).Slots, 6)
}

// 移除手動佔位的主機時鐘稍慢於建立它的主機時，離開時間不得早於加入時間。
func TestPartySlot_EndPlaceholderWithClockSkew(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "SLOTSKEW", 80)
	pb := s.approvalParty(t, leader, s.firstRaidTargetID(t))
	open := "/parties/" + pb.ID.String() + "/slots/" + s.slotIDs(t, pb.ID)[1].String()
	s.editSlot(t, leader, http.MethodPatch, open, `{"placeholder_label":"預留"}`, http.StatusOK)

	s.clk.Advance(-time.Millisecond)
	s.editSlot(t, leader, http.MethodPatch, open, `{"placeholder_label":null}`, http.StatusOK)

	var ended int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.party_members
		WHERE party_id=$1 AND character_id IS NULL AND left_at = joined_at AND leave_reason='REMOVED_BY_EDIT'`, pb.ID).Scan(&ended))
	require.Equal(t, 1, ended)
}

func TestPartySlot_LeaderPlacement(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "PLACEAAA", 80)
	other := s.member(t, "PLACEXXX", 60)
	raid := s.firstRaidTargetID(t)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"allow_unlinked":false`, `"requires_password":true`, `"password":"1234"`), http.StatusCreated)
	path := "/parties/" + pb.ID.String() + "/slots"
	r, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), leader.token, `{"player_code":"TEST0070","code":"PLACEBBB","name":"分身","job_class_id":0,"level":1}`)
	require.Equal(t, 201, r.status, string(r.body))
	var alt struct {
		ID uuid.UUID `json:"id"`
	}
	r.decode(t, &alt)
	r, _ = s.send(t, http.MethodGet, "/parties/"+pb.ID.String(), randomIP(), leader.token, "")
	var detail struct {
		Slots []struct {
			ID uuid.UUID `json:"id"`
		} `json:"slots"`
	}
	r.decode(t, &detail)
	open := path + "/" + detail.Slots[1].ID.String()
	s.editSlot(t, leader, http.MethodPatch, open, fmt.Sprintf(`{"character_id":%q}`, other.characterID), 404)
	place := fmt.Sprintf(`{"character_id":%q}`, alt.ID)
	s.editSlot(t, leader, http.MethodPatch, open, place, 200)
	after := s.partyDetail(t, leader, pb.ID)
	require.Equal(t, "ACTIVE", after.Status)
	require.Equal(t, alt.ID, after.Slots[1].Member.Character.ID)
	s.editSlot(t, leader, http.MethodPatch, open, `{"min_level":90}`, 200)
	s.editSlot(t, leader, http.MethodPatch, open, `{"character_id":null}`, 400)
	s.editSlot(t, leader, http.MethodPost, path, place, 409)
	require.Len(t, s.partyDetail(t, leader, pb.ID).Slots, 2)
	third := s.leaveAlt(t, leader, "PLACECCC")
	_, denied := s.createParty(t, leader, createBody(third.characterID, raid), 409)
	require.Equal(t, "PARTY_ACTIVITY_CONFLICT", problem(t, denied).Code)
	s.editSlot(t, leader, http.MethodPost, path, fmt.Sprintf(`{"character_id":%q}`, third.characterID), 201)
	after = s.partyDetail(t, leader, pb.ID)
	require.Len(t, after.Slots, 3)
	require.NotNil(t, after.Slots[2].Member)
	require.Equal(t, third.characterID, after.Slots[2].Member.Character.ID)
	conflict := s.approvalParty(t, other, raid)
	rivalPath := "/parties/" + conflict.ID.String() + "/slots"
	_, errResp := s.createParty(t, leader, createBody(alt.ID, raid), 409)
	require.Equal(t, "PARTY_ACTIVITY_CONFLICT", problem(t, errResp).Code)
	s.editSlot(t, leader, http.MethodPost, rivalPath, place, 403)
}

func TestPartyHiddenManagement(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "HIDLEAD", 80)
	other := s.member(t, "HIDOTHER", 60)
	pb := s.approvalParty(t, leader, s.firstRaidTargetID(t))
	_, err := s.pool.Exec(t.Context(), `UPDATE party.parties SET status='HIDDEN',hidden_reason='MANUAL' WHERE id=$1`, pb.ID)
	require.NoError(t, err)
	path := "/parties/" + pb.ID.String()
	s.editSlot(t, other, http.MethodPost, path+"/slots", "{}", 404)
	s.patchParty(t, other, pb.ID, `{"title":"看不到"}`, 404)
	s.editSlot(t, leader, http.MethodPost, path+"/slots", "{}", 201)
	require.Equal(t, "HIDDEN", s.partyDetail(t, leader, pb.ID).Status)
}

// 同帳號已有即時席位時，新送的其他即時申請會當場取消。直接放入舊的待審資料，才能驗證放入分身的處理。
func (s identityServer) seedPlacementPending(t *testing.T, partyID uuid.UUID, actor partyActor) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := s.pool.Exec(t.Context(), `INSERT INTO party.party_applications
		(id, party_id, character_id, status, created_at) VALUES ($1, $2, $3, 'PENDING', $4)`,
		id, partyID, actor.characterID, s.clk.Now())
	require.NoError(t, err)
	status, reason := s.applicationStatus(t, id)
	require.Equal(t, "PENDING", status)
	require.Nil(t, reason)
	return id
}

func TestPartyLeaderPlacementResolvesApplications(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "PLACELDR", 80)
	alt := s.leaveAlt(t, leader, "PLACEALT")
	another := s.leaveAlt(t, leader, "PLACETWO")
	other := s.member(t, "PLACEOTH", 80)
	raid := s.firstRaidTargetID(t)
	p := s.approvalParty(t, leader, raid)
	live := s.approvalParty(t, other, raid)
	scheduled := s.approvalParty(t, other, raid, `"scheduled_at":"2099-01-01T00:00:00Z"`)
	own, _ := s.apply(t, alt, p.ID, "", 201)
	future, _ := s.apply(t, alt, scheduled.ID, "", 201)
	competing := s.seedPlacementPending(t, live.ID, another)
	require.NotContains(t, s.notificationTypes(t, leader), "party.application_auto_cancelled")
	path := "/parties/" + p.ID.String() + "/slots/" + s.slotIDs(t, p.ID)[1].String()
	s.editSlot(t, leader, http.MethodPatch, path, fmt.Sprintf(`{"character_id":%q}`, alt.characterID), 200)
	status, _ := s.applicationStatus(t, own.ID)
	require.Equal(t, "ACCEPTED", status)
	status, reason := s.applicationStatus(t, competing)
	require.Equal(t, "CANCELLED", status)
	require.NotNil(t, reason)
	require.Equal(t, "ACCEPTED_ELSEWHERE", *reason)
	require.Len(t, filter(s.notificationTypes(t, leader), "party.application_auto_cancelled"), 1)
	var data string
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT n.data::text FROM messaging.notifications n
		JOIN identity.character_profiles_v c ON c.account_id = n.account_id
		WHERE c.id = $1 AND n.type = 'party.application_auto_cancelled'`, another.characterID).Scan(&data))
	require.JSONEq(t, fmt.Sprintf(`{"application_id":%q,"party_id":%q,"reason":"ACCEPTED_ELSEWHERE"}`, competing, live.ID), data)
	status, _ = s.applicationStatus(t, future.ID)
	require.Equal(t, "PENDING", status)
}

func TestPartyLeaderPlacementRejectsExistingAccountConflict(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "OCCLEADR", 80)
	busy := s.leaveAlt(t, leader, "OCCBUSY")
	alt := s.leaveAlt(t, leader, "OCCFREE")
	other := s.member(t, "OCCOTHER", 80)
	raid := s.firstRaidTargetID(t)
	own := s.approvalParty(t, leader, raid)
	live := s.approvalParty(t, other, raid, `"slots":[{},{},{}]`)
	app, _ := s.apply(t, alt, own.ID, "", http.StatusCreated)
	require.Equal(t, "PENDING", app.Status)

	// 帳號既有兩支即時隊伍的席位，兩邊都要保留，但不能再放入第三個角色。
	_, err := s.pool.Exec(t.Context(), `INSERT INTO party.party_members
		(id, party_id, slot_id, character_id, role, exclusive, joined_at)
		VALUES ($1, $2, $3, $4, 'MEMBER', true, $5)`,
		uuid.New(), live.ID, live.Slots[1].ID, busy.characterID, s.clk.Now())
	require.NoError(t, err)
	competing := s.seedPlacementPending(t, live.ID, alt)
	beforeOwn := s.partyDetail(t, leader, own.ID)
	beforeLive := s.partyDetail(t, other, live.ID)
	beforeNotes := s.notificationTypes(t, leader)
	var beforeEvents int
	require.NoError(t, s.pool.QueryRow(t.Context(), "SELECT count(*) FROM platform.outbox_events").Scan(&beforeEvents))

	path := fmt.Sprintf("/parties/%s/slots/%s", own.ID, own.Slots[1].ID)
	denied := s.editSlot(t, leader, http.MethodPatch, path, fmt.Sprintf(`{"character_id":%q,"note":"不可生效"}`, alt.characterID), http.StatusConflict)
	require.Equal(t, "PARTY_ACTIVITY_CONFLICT", problem(t, denied).Code)
	require.Equal(t, beforeOwn, s.partyDetail(t, leader, own.ID))
	require.Equal(t, beforeLive, s.partyDetail(t, other, live.ID))
	for _, id := range []uuid.UUID{app.ID, competing} {
		status, reason := s.applicationStatus(t, id)
		require.Equal(t, "PENDING", status)
		require.Nil(t, reason)
	}
	require.Equal(t, beforeNotes, s.notificationTypes(t, leader))
	var afterEvents int
	require.NoError(t, s.pool.QueryRow(t.Context(), "SELECT count(*) FROM platform.outbox_events").Scan(&afterEvents))
	require.Equal(t, beforeEvents, afterEvents)
}

func TestPartySlot_RecheckScopedToParty(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "SCOPEA", 80)
	a := s.approvalParty(t, leader, raid)
	b := s.approvalParty(t, s.member(t, "SCOPEB", 80), raid)
	player := s.member(t, "SCOPEC", 60)
	appA, _ := s.apply(t, player, a.ID, "", 201)
	pref := s.slotIDs(t, b.ID)[1]
	appB, _ := s.apply(t, player, b.ID, fmt.Sprintf(`,"preferred_slot_id":%q`, pref), 201)
	s.editSlot(t, leader, http.MethodPatch, "/parties/"+a.ID.String()+"/slots/"+s.slotIDs(t, a.ID)[1].String(), `{"min_level":80}`, 200)
	status, _ := s.applicationStatus(t, appA.ID)
	require.Equal(t, "CANCELLED", status)
	var actual uuid.UUID
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT preferred_slot_id FROM party.party_applications WHERE party_id=$1 AND id=$2 AND status='PENDING'`, b.ID, appB.ID).Scan(&actual))
	require.Equal(t, pref, actual)
}
