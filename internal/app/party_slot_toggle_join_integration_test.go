//go:build integration

// 用途：驗證單一席位招募開關、移除一般房必要位置優先權，以及開放與密碼房指定席位直接加入。
package app_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestPartySlotToggle_OfficerMayKeepOrChangeOpen(t *testing.T) {
	s := newIdentityServer(t)
	owner := s.member(t, "SGOWNER", 80)
	leader := s.member(t, "SGLEAD", 80)
	officer := s.member(t, "SGOFF", 80)
	guildID := s.partyReadGuild(t, owner)
	s.addPartyReadMember(t, guildID, leader, "MEMBER")
	s.addPartyReadMember(t, guildID, officer, "OFFICER")
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t),
		`"scope":"GUILD"`, fmt.Sprintf(`"guild_id":%q`, guildID), `"slots":[{},{},{"is_open":false}]`), http.StatusCreated)
	path := "/parties/" + pb.ID.String() + "/slots"
	open := path + "/" + pb.Slots[1].ID.String()
	closed := path + "/" + pb.Slots[2].ID.String()
	s.editSlot(t, officer, http.MethodPatch, path+"/"+pb.Slots[0].ID.String(), `{"is_open":true}`, http.StatusConflict)
	s.editSlot(t, officer, http.MethodPatch, open, `{"is_open":true,"note":"招募中"}`, http.StatusOK)
	s.editSlot(t, officer, http.MethodPatch, closed, `{"is_open":false,"note":"已關閉"}`, http.StatusOK)
	s.editSlot(t, officer, http.MethodPatch, open, `{"is_open":false}`, http.StatusOK)
	s.editSlot(t, officer, http.MethodPatch, closed, `{"is_open":true}`, http.StatusOK)
	s.editSlot(t, officer, http.MethodPost, path, `{"is_open":false}`, http.StatusCreated)
	s.editSlot(t, officer, http.MethodPost, path, `{"is_open":true}`, http.StatusCreated)
	after := s.partyDetail(t, officer, pb.ID)
	require.Len(t, after.Slots, 5)
	require.Equal(t, "招募中", after.Slots[1].Note)
	require.False(t, after.Slots[1].IsOpen)
	require.Equal(t, "已關閉", after.Slots[2].Note)
	require.True(t, after.Slots[2].IsOpen)
	require.False(t, after.Slots[3].IsOpen)
	require.True(t, after.Slots[4].IsOpen)
}

func TestPartySlotToggle_ManagersOnlyAndPreservesConditions(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	owner := s.member(t, "STOWN01", 80)
	leader := s.member(t, "STLDR01", 80)
	member := s.member(t, "STMEM01", 80)
	visitor := s.member(t, "STVIS01", 80)
	guildID := s.partyReadGuild(t, owner)
	s.addPartyReadMember(t, guildID, leader, "MEMBER")
	s.addPartyReadMember(t, guildID, member, "MEMBER")

	// 公會房的會長可以修改招募開關，普通會員不行。
	guildParty, _ := s.createParty(t, leader, createBody(leader.characterID, raid,
		`"scope":"GUILD"`, fmt.Sprintf(`"guild_id":%q`, guildID),
		`"slots":[{},{"job_class_ids":[100],"min_level":50,"max_level":120,"note":"保留條件"}]`), http.StatusCreated)
	guildSlotPath := "/parties/" + guildParty.ID.String() + "/slots/" + guildParty.Slots[1].ID.String()
	s.editSlot(t, member, http.MethodPatch, guildSlotPath, `{"is_open":false}`, http.StatusForbidden)
	s.editSlot(t, member, http.MethodPatch, guildSlotPath, `{"is_open":true,"note":"越權"}`, http.StatusForbidden)
	s.editSlot(t, owner, http.MethodPatch, guildSlotPath, `{"is_open":false}`, http.StatusOK)
	closed := s.partyDetail(t, leader, guildParty.ID)
	require.False(t, closed.Slots[1].IsOpen)
	edit := editRoster(closed)
	edit.Slots[1]["is_open"] = true
	putRes := s.putRoster(t, member, guildParty.ID, edit, http.StatusForbidden)
	require.Equal(t, "ACCESS_FORBIDDEN", problem(t, putRes).Code)
	require.Equal(t, closed, s.partyDetail(t, leader, guildParty.ID))
	s.putRoster(t, owner, guildParty.ID, edit, http.StatusOK)
	require.True(t, s.partyDetail(t, leader, guildParty.ID).Slots[1].IsOpen)
	// 房主不可關閉已佔用席位（第一席）。
	s.editSlot(t, leader, http.MethodPatch, "/parties/"+guildParty.ID.String()+"/slots/"+guildParty.Slots[0].ID.String(), `{"is_open":false}`, http.StatusConflict)

	// 公開一般房（3 格，第 2 格限 100 職 140+，第 3 格限 100 職 50–100）：測試開關、預覽、篩選、全關不解散與待審相容性。
	pubParty, _ := s.createParty(t, member, createBody(member.characterID, raid,
		`"requires_approval":true`,
		`"slots":[{},{"job_class_ids":[100],"min_level":140,"note":"高標"},{"job_class_ids":[100],"min_level":50,"max_level":100,"note":"中標"}]`), http.StatusCreated)
	pubPath := "/parties/" + pubParty.ID.String()
	slot2Path := pubPath + "/slots/" + pubParty.Slots[1].ID.String()
	slot3Path := pubPath + "/slots/" + pubParty.Slots[2].ID.String()

	// 同公會的會長對公開隊伍沒有管理權。
	s.editSlot(t, owner, http.MethodPatch, slot3Path, `{"is_open":false}`, http.StatusForbidden)
	edit = editRoster(pubParty)
	edit.Slots[2]["is_open"] = false
	denied := s.putRoster(t, owner, pubParty.ID, edit, http.StatusForbidden)
	require.Equal(t, "ACCESS_FORBIDDEN", problem(t, denied).Code)

	// 看房者不得切換開關。
	enter, _ := s.send(t, http.MethodPut, pubPath+"/visitors/me", randomIP(), visitor.token, fmt.Sprintf(`{"character_id":%q}`, visitor.characterID))
	require.Equal(t, http.StatusNoContent, enter.status)
	s.editSlot(t, visitor, http.MethodPatch, slot3Path, `{"is_open":false}`, http.StatusForbidden)

	// 80 級玩家送出待審申請（僅符合第 3 格）。
	app, _ := s.apply(t, visitor, pubParty.ID, "", http.StatusCreated)
	require.Equal(t, "PENDING", app.Status)

	// 房主關閉第 3 格：保留條件與順序，待審申請因無相容開放席位被取消，公開篩選與預覽不再計入第 3 格。
	s.editSlot(t, member, http.MethodPatch, slot3Path, `{"is_open":false}`, http.StatusOK)
	detail := s.partyDetail(t, member, pubParty.ID)
	require.Equal(t, int64(2), detail.Revision)
	require.Equal(t, "RECRUITING", detail.Status)
	require.Equal(t, 3, detail.Slots[2].SlotOrder)
	require.Equal(t, "中標", detail.Slots[2].Note)
	require.Equal(t, []int{100}, detail.Slots[2].JobClassIDs)
	st, reason := s.applicationStatus(t, app.ID)
	require.Equal(t, "CANCELLED", st)
	require.NotNil(t, reason)
	require.Equal(t, "NO_COMPATIBLE_SLOT", *reason)

	// 以 80 級篩選公開列表，應查不到（因第 3 格已關、第 2 格限 140+）。
	listRes, _ := s.send(t, http.MethodGet, "/parties?job_class_id=100&level=80", randomIP(), "", "")
	require.Equal(t, http.StatusOK, listRes.status)
	require.NotContains(t, string(listRes.body), pubParty.ID.String())

	// 房主把第 2 格也關閉（全部空位關閉）：不解散，狀態變為 ACTIVE，公開預覽空位為 0。
	s.editSlot(t, member, http.MethodPatch, slot2Path, `{"is_open":false}`, http.StatusOK)
	allClosed := s.partyDetail(t, member, pubParty.ID)
	require.Equal(t, "ACTIVE", allClosed.Status)
	require.Equal(t, int64(3), allClosed.Revision)
	var publicPage struct {
		Items []struct {
			ID      uuid.UUID `json:"id"`
			Preview struct {
				VacancyCount int `json:"vacancy_count"`
			} `json:"preview"`
		} `json:"items"`
	}
	listAll, _ := s.send(t, http.MethodGet, "/parties", randomIP(), "", "")
	require.Equal(t, http.StatusOK, listAll.status)
	listAll.decode(t, &publicPage)
	found := false
	for _, it := range publicPage.Items {
		if it.ID == pubParty.ID {
			found = true
			require.Zero(t, it.Preview.VacancyCount)
		}
	}
	require.True(t, found)

	// 重新開啟第 3 格：回到 RECRUITING 且 80 級篩選重新命中。
	s.editSlot(t, member, http.MethodPatch, slot3Path, `{"is_open":true}`, http.StatusOK)
	reopened := s.partyDetail(t, member, pubParty.ID)
	require.Equal(t, "RECRUITING", reopened.Status)
	listRes, _ = s.send(t, http.MethodGet, "/parties?job_class_id=100&level=80", randomIP(), "", "")
	require.Equal(t, http.StatusOK, listRes.status)
	require.Contains(t, string(listRes.body), pubParty.ID.String())
}

func TestPartySlotDirectJoin_IgnoresIsRequiredAndTargetsExactSlot(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "DJLDR01", 150)
	p1 := s.member(t, "DJPLR01", 150)
	p2 := s.member(t, "DJPLR02", 150)
	low := s.member(t, "DJLOW01", 100)

	// 一般開放房：第 2 席關閉，第 3、4 席皆限職業 100 且 140 級以上。
	room, _ := s.createParty(t, leader, createBody(leader.characterID, raid,
		`"slots":[{},{"is_open":false},{"job_class_ids":[100],"min_level":140},{"job_class_ids":[100],"min_level":140,"is_required":true}]`), http.StatusCreated)
	// 模擬舊資料第 4 席 is_required = true。
	_, err := s.pool.Exec(t.Context(), `UPDATE party.party_slots SET is_required = true WHERE id = $1`, room.Slots[3].ID)
	require.NoError(t, err)

	joinPath := "/parties/" + room.ID.String() + "/members"

	// 1. 系統自動分配（不指定 slot_id）：忽略 is_required，依席次優先入第 3 席。
	res, _ := s.send(t, http.MethodPost, joinPath, randomIP(), p1.token, fmt.Sprintf(`{"character_id":%q}`, p1.characterID))
	require.Equal(t, http.StatusNoContent, res.status, string(res.body))
	d := s.partyDetail(t, leader, room.ID)
	require.NotNil(t, d.Slots[2].Member)
	require.Equal(t, p1.characterID, d.Slots[2].Member.Character.ID)
	require.Nil(t, d.Slots[3].Member)
	revAfterP1 := d.Revision

	// 1.2 已在隊角色指定不同席位（第 4 席）直接加入：回 409 PARTY_ALREADY_MEMBER，不變動席位與版本。
	res, _ = s.send(t, http.MethodPost, joinPath, randomIP(), p1.token,
		fmt.Sprintf(`{"character_id":%q,"slot_id":%q}`, p1.characterID, room.Slots[3].ID))
	require.Equal(t, http.StatusConflict, res.status, string(res.body))
	require.Equal(t, "PARTY_ALREADY_MEMBER", problem(t, res).Code)
	d = s.partyDetail(t, leader, room.ID)
	require.Equal(t, revAfterP1, d.Revision)
	require.NotNil(t, d.Slots[2].Member)
	require.Equal(t, p1.characterID, d.Slots[2].Member.Character.ID)
	require.Nil(t, d.Slots[3].Member)

	// 1.5 空字串 slot_id 必須回 400 驗證錯誤，不可觸發 panic。
	res, _ = s.send(t, http.MethodPost, joinPath, randomIP(), p2.token,
		fmt.Sprintf(`{"character_id":%q,"slot_id":""}`, p2.characterID))
	require.Equal(t, http.StatusBadRequest, res.status, string(res.body))
	require.Equal(t, "REQUEST_VALIDATION_FAILED", problem(t, res).Code)

	// 2. 條件不符（100 級）指定第 4 席：拒絕且不入隊。
	res, _ = s.send(t, http.MethodPost, joinPath, randomIP(), low.token,
		fmt.Sprintf(`{"character_id":%q,"slot_id":%q}`, low.characterID, room.Slots[3].ID))
	require.Equal(t, http.StatusConflict, res.status)
	require.Equal(t, "PARTY_NO_COMPATIBLE_SLOT", problem(t, res).Code)

	// 3. 指定已關閉的第 2 席：回 409 PARTY_SLOT_CLOSED，絕不私自改配第 4 席。
	res, _ = s.send(t, http.MethodPost, joinPath, randomIP(), p2.token,
		fmt.Sprintf(`{"character_id":%q,"slot_id":%q}`, p2.characterID, room.Slots[1].ID))
	require.Equal(t, http.StatusConflict, res.status)
	require.Equal(t, "PARTY_SLOT_CLOSED", problem(t, res).Code)
	require.Nil(t, s.partyDetail(t, leader, room.ID).Slots[3].Member)

	// 4. 指定已佔用的第 3 席：回 409 PARTY_SLOT_OCCUPIED，絕不改配第 4 席。
	res, _ = s.send(t, http.MethodPost, joinPath, randomIP(), p2.token,
		fmt.Sprintf(`{"character_id":%q,"slot_id":%q}`, p2.characterID, room.Slots[2].ID))
	require.Equal(t, http.StatusConflict, res.status)
	require.Equal(t, "PARTY_SLOT_OCCUPIED", problem(t, res).Code)

	// 5. 指定開放且合格的第 4 席：直接入第 4 席。
	res, _ = s.send(t, http.MethodPost, joinPath, randomIP(), p2.token,
		fmt.Sprintf(`{"character_id":%q,"slot_id":%q}`, p2.characterID, room.Slots[3].ID))
	require.Equal(t, http.StatusNoContent, res.status, string(res.body))
	d = s.partyDetail(t, leader, room.ID)
	require.NotNil(t, d.Slots[3].Member)
	require.Equal(t, p2.characterID, d.Slots[3].Member.Character.ID)
	require.Equal(t, "ACTIVE", d.Status)
}

func TestPartySlotDirectJoin_StandardPasswordRoomGrantAndRevocation(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "PJLDR01", 80)
	p1 := s.member(t, "PJPLR01", 80)
	p2 := s.member(t, "PJPLR02", 80)

	room, _ := s.createParty(t, leader, createBody(leader.characterID, raid,
		`"requires_password":true`, `"password":"roompw"`,
		`"slots":[{},{},{}]`), http.StatusCreated)
	base := "/parties/" + room.ID.String()

	// 未驗密碼直接加入指定席位被拒。
	res, _ := s.send(t, http.MethodPost, base+"/members", randomIP(), p1.token,
		fmt.Sprintf(`{"character_id":%q,"slot_id":%q}`, p1.characterID, room.Slots[2].ID))
	require.Equal(t, http.StatusForbidden, res.status)
	require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, res).Code)

	// 透過 password-checks 取得伺服器端授權後，不需重輸密碼即可直接加入指定第 3 席。
	chk, _ := s.send(t, http.MethodPost, base+"/password-checks", randomIP(), p1.token, `{"password":"roompw"}`)
	require.Equal(t, http.StatusNoContent, chk.status)
	chk2, _ := s.send(t, http.MethodPost, base+"/password-checks", randomIP(), p2.token, `{"password":"roompw"}`)
	require.Equal(t, http.StatusNoContent, chk2.status)

	res, _ = s.send(t, http.MethodPost, base+"/members", randomIP(), p1.token,
		fmt.Sprintf(`{"character_id":%q,"slot_id":%q}`, p1.characterID, room.Slots[2].ID))
	require.Equal(t, http.StatusNoContent, res.status, string(res.body))
	d := s.partyDetail(t, leader, room.ID)
	require.NotNil(t, d.Slots[2].Member)
	require.Equal(t, p1.characterID, d.Slots[2].Member.Character.ID)

	// 房主更換密碼後，既有密碼授權失效，p2 不帶密碼直接加入必須失敗。
	s.patchParty(t, leader, room.ID, `{"password":"newpw"}`, http.StatusOK)
	res, _ = s.send(t, http.MethodPost, base+"/members", randomIP(), p2.token,
		fmt.Sprintf(`{"character_id":%q,"slot_id":%q}`, p2.characterID, room.Slots[1].ID))
	require.Equal(t, http.StatusForbidden, res.status)
	require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, res).Code)

	// 審核房不允許直接加入。
	approval := s.approvalParty(t, s.member(t, "PJLDR02", 80), raid)
	res, _ = s.send(t, http.MethodPost, "/parties/"+approval.ID.String()+"/members", randomIP(), p2.token,
		fmt.Sprintf(`{"character_id":%q,"slot_id":%q}`, p2.characterID, approval.Slots[1].ID))
	require.Equal(t, http.StatusConflict, res.status)
	require.Equal(t, "PARTY_JOIN_METHOD_INVALID", problem(t, res).Code)
}
