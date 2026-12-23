//go:build integration

// 用途：party 申請、審核、取消的端到端整合測試（需要真的 PostgreSQL 與 Redis）：申請、審核、取消、
// 席位挑選與重新判斷、活動排他、密碼與 Discord 資格，以及通知、事件與並發情境。

package app_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/testkit"
)

type applicationBody struct {
	ID              uuid.UUID  `json:"id"`
	PartyID         uuid.UUID  `json:"party_id"`
	CharacterID     uuid.UUID  `json:"character_id"`
	PreferredSlotID *uuid.UUID `json:"preferred_slot_id"`
	Status          string     `json:"status"`
}

// approvalParty 建立需要審核的隊伍：第一格隊長，第二格限職業 100、等級 50–100。
func (s identityServer) approvalParty(t *testing.T, leader partyActor, raid string, extra ...string) partyBody {
	t.Helper()
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, raid, append([]string{`"requires_approval":true`}, extra...)...), http.StatusCreated)
	return pb
}

func (s identityServer) apply(t *testing.T, a partyActor, partyID uuid.UUID, extraJSON string, want int) (applicationBody, result) {
	t.Helper()
	body := fmt.Sprintf(`{"character_id":%q%s}`, a.characterID, extraJSON)
	r, _ := s.send(t, http.MethodPost, "/parties/"+partyID.String()+"/applications", randomIP(), a.token, body)
	require.Equal(t, want, r.status, string(r.body))
	var ab applicationBody
	if want == http.StatusCreated {
		r.decode(t, &ab)
	}
	return ab, r
}

func (s identityServer) review(t *testing.T, leader partyActor, partyID, appID uuid.UUID, action string, want int) (applicationBody, result) {
	t.Helper()
	r, _ := s.send(t, http.MethodPatch, fmt.Sprintf("/parties/%s/applications/%s", partyID, appID), randomIP(), leader.token, fmt.Sprintf(`{"action":%q}`, action))
	require.Equal(t, want, r.status, string(r.body))
	var ab applicationBody
	if want == http.StatusOK {
		r.decode(t, &ab)
	}
	return ab, r
}

func (s identityServer) partyDetail(t *testing.T, a partyActor, id uuid.UUID) partyBody {
	t.Helper()
	r, _ := s.send(t, http.MethodGet, "/parties/"+id.String(), randomIP(), a.token, "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var pb partyBody
	r.decode(t, &pb)
	return pb
}

func (s identityServer) slotIDs(t *testing.T, partyID uuid.UUID) []uuid.UUID {
	t.Helper()
	r, _ := s.send(t, http.MethodGet, "/parties/"+partyID.String(), randomIP(), "", "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var body struct {
		Slots []struct {
			ID uuid.UUID `json:"id"`
		} `json:"slots"`
	}
	r.decode(t, &body)
	ids := make([]uuid.UUID, len(body.Slots))
	for i, sl := range body.Slots {
		ids[i] = sl.ID
	}
	return ids
}

func (s identityServer) applicationStatus(t *testing.T, id uuid.UUID) (status string, cancelReason *string) {
	t.Helper()
	require.NoError(t, s.pool.QueryRow(t.Context(),
		`SELECT status, cancel_reason FROM party.party_applications WHERE id = $1`, id).Scan(&status, &cancelReason))
	return status, cancelReason
}

func (s identityServer) notificationTypes(t *testing.T, a partyActor) []string {
	t.Helper()
	rows, err := s.pool.Query(t.Context(),
		`SELECT n.type FROM messaging.notifications n JOIN identity.characters c ON c.account_id = n.account_id WHERE c.id = $1 ORDER BY n.created_at, n.id`, a.characterID)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var ty string
		require.NoError(t, rows.Scan(&ty))
		out = append(out, ty)
	}
	require.NoError(t, rows.Err())
	return out
}

func (s identityServer) outboxCount(t *testing.T, eventType string, partyID uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, s.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM platform.outbox_events WHERE type = $1 AND data->>'party_id' = $2`, eventType, partyID.String()).Scan(&n))
	return n
}

func TestPartyApplication_ApplyAndAccept(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "APPLEAD1", 80)
	applicant := s.member(t, "APPLYER1", 60)
	disableLegacyNotifications(t, s.pool, s.membershipAccount(t, leader), s.clk.Now())
	disableLegacyNotifications(t, s.pool, s.membershipAccount(t, applicant), s.clk.Now())
	pb := s.approvalParty(t, leader, raid)

	app, _ := s.apply(t, applicant, pb.ID, "", http.StatusCreated)
	require.Equal(t, "PENDING", app.Status)
	require.Equal(t, applicant.characterID, app.CharacterID)

	// 待審申請只有隊長看得到，且帶申請角色的最新資料。
	r, _ := s.send(t, http.MethodGet, "/parties/"+pb.ID.String()+"/applications", randomIP(), leader.token, "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var list struct {
		Items []struct {
			ID        uuid.UUID `json:"id"`
			Character struct {
				ID    uuid.UUID `json:"id"`
				Level int       `json:"level"`
			} `json:"character"`
		} `json:"items"`
	}
	r.decode(t, &list)
	require.Len(t, list.Items, 1)
	require.Equal(t, app.ID, list.Items[0].ID)
	require.Equal(t, 60, list.Items[0].Character.Level)
	r, _ = s.send(t, http.MethodGet, "/parties/"+pb.ID.String()+"/applications", randomIP(), applicant.token, "")
	require.Equal(t, http.StatusForbidden, r.status)
	r, _ = s.send(t, http.MethodGet, "/parties/"+pb.ID.String()+"/applications", randomIP(), "", "")
	require.Equal(t, http.StatusUnauthorized, r.status)

	require.Contains(t, s.notificationTypes(t, leader), "party.application_created")
	require.Equal(t, 1, s.outboxCount(t, "party.application_created", pb.ID))
	require.True(t, s.partyDetail(t, applicant, pb.ID).Viewer.HasPendingApplication)

	// 非隊長不能審核。
	_, r = s.review(t, applicant, pb.ID, app.ID, "accept", http.StatusForbidden)
	require.Equal(t, "ACCESS_FORBIDDEN", problem(t, r).Code)

	accepted, _ := s.review(t, leader, pb.ID, app.ID, "accept", http.StatusOK)
	require.Equal(t, "ACCEPTED", accepted.Status)

	after := s.partyDetail(t, leader, pb.ID)
	require.Equal(t, "ACTIVE", after.Status, "席位全滿")
	require.EqualValues(t, 2, after.Revision, "接受讓版本加一")
	require.NotNil(t, after.Slots[1].Member)
	require.Equal(t, applicant.characterID, after.Slots[1].Member.Character.ID)
	require.Contains(t, s.notificationTypes(t, applicant), "party.application_accepted")
	require.Contains(t, s.notificationTypes(t, leader), "party.application_created")
	require.NotContains(t, s.notificationTypes(t, leader), "party.member_joined", "隊長自己審核不通知自己")
	require.Equal(t, 1, s.outboxCount(t, "party.member_joined", pb.ID))
	require.Equal(t, 1, s.outboxCount(t, "party.status_changed", pb.ID))
	require.Equal(t, 2, s.outboxCount(t, "parties.changed", pb.ID), "建立與接受各讓公開列表失效一次")

	_, r = s.review(t, leader, pb.ID, app.ID, "accept", http.StatusConflict)
	require.Equal(t, "PARTY_APPLICATION_NOT_PENDING", problem(t, r).Code)
}

func TestPartyApplication_RejectKeepsPartyUnchanged(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "REJLEAD1", 80)
	applicant := s.member(t, "REJAPPL1", 60)
	pb := s.approvalParty(t, leader, raid)
	s.clk.Advance(time.Minute)
	app, _ := s.apply(t, applicant, pb.ID, "", http.StatusCreated)
	appliedAt := s.clk.Now()

	s.clk.Advance(time.Minute)
	rejected, _ := s.review(t, leader, pb.ID, app.ID, "reject", http.StatusOK)
	require.Equal(t, "REJECTED", rejected.Status)
	s.checkLifecycle(t, pb.ID, "RECRUITING", "", "", appliedAt)
	require.Contains(t, s.notificationTypes(t, applicant), "party.application_rejected")
	after := s.partyDetail(t, leader, pb.ID)
	require.EqualValues(t, 1, after.Revision, "拒絕不改變隊伍內容")
	require.Nil(t, after.Slots[1].Member)

	// 被拒絕後可以再申請。
	s.apply(t, applicant, pb.ID, "", http.StatusCreated)

	_, r := s.review(t, leader, pb.ID, app.ID, "maybe", http.StatusBadRequest)
	require.Equal(t, "PARTY_INVALID", problem(t, r).Code)
}

func TestPartyApplication_ApplyValidation(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "VALLEAD1", 80)
	applicant := s.member(t, "VALAPPL1", 60)
	pb := s.approvalParty(t, leader, raid)
	other := s.approvalParty(t, s.member(t, "VALLEAD2", 80), raid)

	// 等級不到、職業不符的角色沒有任何相容空位。
	weak := s.member(t, "VALWEAK1", 20)
	_, r := s.apply(t, weak, pb.ID, "", http.StatusConflict)
	require.Equal(t, "PARTY_NO_COMPATIBLE_SLOT", problem(t, r).Code)
	_, r = s.apply(t, s.guestActor(t), pb.ID, "", http.StatusConflict)
	require.Equal(t, "PARTY_NO_COMPATIBLE_SLOT", problem(t, r).Code)

	// 已在隊上的角色不能申請自己的隊伍。
	_, r = s.apply(t, leader, pb.ID, "", http.StatusConflict)
	require.Equal(t, "PARTY_ALREADY_MEMBER", problem(t, r).Code)

	// 偏好席位必須屬於這支隊伍。
	_, r = s.apply(t, applicant, pb.ID, fmt.Sprintf(`,"preferred_slot_id":%q`, uuid.New()), http.StatusBadRequest)
	require.Equal(t, "PARTY_INVALID", problem(t, r).Code)
	odSlots := s.slotIDs(t, other.ID)
	_, r = s.apply(t, applicant, pb.ID, fmt.Sprintf(`,"preferred_slot_id":%q`, odSlots[1]), http.StatusBadRequest)
	require.Equal(t, "PARTY_INVALID", problem(t, r).Code)

	// 同一角色不能重複申請同一隊。
	s.apply(t, applicant, pb.ID, "", http.StatusCreated)
	_, r = s.apply(t, applicant, pb.ID, "", http.StatusConflict)
	require.Equal(t, "PARTY_APPLICATION_EXISTS", problem(t, r).Code)

	// 別人的角色一律當作不存在。
	r, _ = s.send(t, http.MethodPost, "/parties/"+pb.ID.String()+"/applications", randomIP(), weak.token,
		fmt.Sprintf(`{"character_id":%q}`, applicant.characterID))
	require.Equal(t, http.StatusNotFound, r.status, string(r.body))
	require.Equal(t, "IDENTITY_CHARACTER_NOT_FOUND", problem(t, r).Code)

	// 未登入不能申請；不存在的隊伍回 404。
	r, _ = s.send(t, http.MethodPost, "/parties/"+pb.ID.String()+"/applications", randomIP(), "", `{}`)
	require.Equal(t, http.StatusUnauthorized, r.status)
	_, r = s.apply(t, applicant, uuid.New(), "", http.StatusNotFound)
	require.Equal(t, "PARTY_NOT_FOUND", problem(t, r).Code)
}

func TestPartyApplication_NoApprovalAcceptsImmediately(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "AUTLEAD1", 80)
	applicant := s.member(t, "AUTAPPL1", 60)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, raid), http.StatusCreated)

	app, _ := s.apply(t, applicant, pb.ID, "", http.StatusCreated)
	require.Equal(t, "ACCEPTED", app.Status)
	after := s.partyDetail(t, leader, pb.ID)
	require.Equal(t, "ACTIVE", after.Status)
	require.Equal(t, applicant.characterID, after.Slots[1].Member.Character.ID)
	require.Contains(t, s.notificationTypes(t, leader), "party.member_joined")
	require.Empty(t, s.notificationTypes(t, applicant), "自動接受時申請人當下就看到結果，不另外通知")
	require.Equal(t, 0, s.outboxCount(t, "party.application_created", pb.ID))
	require.Equal(t, 1, s.outboxCount(t, "party.member_joined", pb.ID))

	// 隊伍已滿，沒有空位可以再申請。
	late := s.member(t, "AUTAPPL2", 70)
	_, r := s.apply(t, late, pb.ID, "", http.StatusConflict)
	require.Equal(t, "PARTY_NO_COMPATIBLE_SLOT", problem(t, r).Code)
}

func TestPartyApplication_QuickPartyWithoutApprovalRejectsApplication(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "QCKLEAD1", 80)
	applicant := s.member(t, "QCKAPPL1", 60)
	quick, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"kind":"QUICK"`, `"slots":[{},{}]`), http.StatusCreated)
	_, r := s.apply(t, applicant, quick.ID, "", http.StatusConflict)
	require.Equal(t, "PARTY_JOIN_METHOD_INVALID", problem(t, r).Code)

	// 需要審核的快速隊伍走申請，沒有職業與等級條件。
	leader2 := s.member(t, "QCKLEAD2", 80)
	approval, _ := s.createParty(t, leader2, createBody(leader2.characterID, raid, `"kind":"QUICK"`, `"slots":[{},{}]`, `"requires_approval":true`), http.StatusCreated)
	app, _ := s.apply(t, s.guestActor(t), approval.ID, "", http.StatusCreated)
	s.review(t, leader2, approval.ID, app.ID, "accept", http.StatusOK)
	require.Equal(t, "ACTIVE", s.partyDetail(t, leader2, approval.ID).Status)
}

func TestPartyApplication_CancelByApplicant(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "CANLEAD1", 80)
	applicant := s.member(t, "CANAPPL1", 60)
	stranger := s.member(t, "CANSTRG1", 60)
	pb := s.approvalParty(t, leader, raid)
	s.clk.Advance(time.Minute)
	app, _ := s.apply(t, applicant, pb.ID, "", http.StatusCreated)
	appliedAt := s.clk.Now()
	path := fmt.Sprintf("/parties/%s/applications/%s", pb.ID, app.ID)

	// 別人與隊長都不能用申請人的取消端點。
	s.clk.Advance(time.Minute)
	r, _ := s.send(t, http.MethodDelete, path, randomIP(), stranger.token, "")
	require.Equal(t, http.StatusNotFound, r.status)
	r, _ = s.send(t, http.MethodDelete, path, randomIP(), leader.token, "")
	require.Equal(t, http.StatusNotFound, r.status)
	require.Equal(t, "PARTY_APPLICATION_NOT_FOUND", problem(t, r).Code)

	r, _ = s.send(t, http.MethodDelete, path, randomIP(), applicant.token, "")
	require.Equal(t, http.StatusNoContent, r.status, string(r.body))
	s.checkLifecycle(t, pb.ID, "RECRUITING", "", "", appliedAt)
	status, reason := s.applicationStatus(t, app.ID)
	require.Equal(t, "CANCELLED", status)
	require.NotNil(t, reason)
	require.Equal(t, "APPLICANT", *reason)
	require.Equal(t, 1, s.outboxCount(t, "party.application_cancelled", pb.ID))
	require.EqualValues(t, 1, s.partyDetail(t, leader, pb.ID).Revision)

	r, _ = s.send(t, http.MethodDelete, path, randomIP(), applicant.token, "")
	require.Equal(t, http.StatusConflict, r.status)
	require.Equal(t, "PARTY_APPLICATION_NOT_PENDING", problem(t, r).Code)
	_, r = s.review(t, leader, pb.ID, app.ID, "accept", http.StatusConflict)
	require.Equal(t, "PARTY_APPLICATION_NOT_PENDING", problem(t, r).Code)
}

func TestPartyApplication_BestSlotAndReevaluation(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "BSTLEAD1", 80)
	first := s.member(t, "BSTAPPL1", 60)
	second := s.member(t, "BSTAPPL2", 60)
	third := s.member(t, "BSTAPPL3", 60)
	// 第二格限職業 100，第三格不限，第四格不限：職業 100 的角色優先分到第二格。
	pb := s.approvalParty(t, leader, raid, `"slots":[{},{"job_class_ids":[100]},{},{}]`)
	slotIDs := s.slotIDs(t, pb.ID)

	// 第二位申請人偏好第二格，第三位沒有偏好。
	a1, _ := s.apply(t, first, pb.ID, "", http.StatusCreated)
	a2, _ := s.apply(t, second, pb.ID, fmt.Sprintf(`,"preferred_slot_id":%q`, slotIDs[1]), http.StatusCreated)
	a3, _ := s.apply(t, third, pb.ID, "", http.StatusCreated)

	s.review(t, leader, pb.ID, a1.ID, "accept", http.StatusOK)
	after := s.partyDetail(t, leader, pb.ID)
	require.NotNil(t, after.Slots[1].Member, "有明確職業要求且符合的第二格優先")
	require.Equal(t, first.characterID, after.Slots[1].Member.Character.ID)

	// 第二位的偏好席位被佔走，改指向剩下的最適合空位（第三格）。
	var preferred uuid.UUID
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT preferred_slot_id FROM party.party_applications WHERE id = $1`, a2.ID).Scan(&preferred))
	require.Equal(t, slotIDs[2], preferred)
	status, _ := s.applicationStatus(t, a3.ID)
	require.Equal(t, "PENDING", status)

	// 接受第二位後只剩一個空位，第三位仍待審；再接受後隊伍滿員，沒有新的待審申請被留下。
	s.review(t, leader, pb.ID, a2.ID, "accept", http.StatusOK)
	s.review(t, leader, pb.ID, a3.ID, "accept", http.StatusOK)
	require.Equal(t, "ACTIVE", s.partyDetail(t, leader, pb.ID).Status)
}

func TestPartyApplication_CancelsPendingWithoutCompatibleSlotAfterFull(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "FULLEAD1", 80)
	winner := s.member(t, "FULAPPL1", 60)
	loser := s.member(t, "FULAPPL2", 60)
	pb := s.approvalParty(t, leader, raid, `"slots":[{},{"job_class_ids":[100]}]`)
	winApp, _ := s.apply(t, winner, pb.ID, "", http.StatusCreated)
	loseApp, _ := s.apply(t, loser, pb.ID, "", http.StatusCreated)

	s.review(t, leader, pb.ID, winApp.ID, "accept", http.StatusOK)
	status, reason := s.applicationStatus(t, loseApp.ID)
	require.Equal(t, "CANCELLED", status)
	require.NotNil(t, reason)
	require.Equal(t, "NO_COMPATIBLE_SLOT", *reason)
	require.Contains(t, s.notificationTypes(t, loser), "party.application_auto_cancelled")
	_, r := s.review(t, leader, pb.ID, loseApp.ID, "accept", http.StatusConflict)
	require.Equal(t, "PARTY_APPLICATION_NOT_PENDING", problem(t, r).Code)
}

func TestPartyApplication_ActivityExclusive(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leaderA := s.member(t, "EXCLEAD1", 80)
	leaderB := s.member(t, "EXCLEAD2", 80)
	leaderC := s.member(t, "EXCLEAD3", 80)
	applicant := s.member(t, "EXCAPPL1", 60)
	partyA := s.approvalParty(t, leaderA, raid)
	partyB := s.approvalParty(t, leaderB, raid)
	partyC := s.approvalParty(t, leaderC, raid)

	appA, _ := s.apply(t, applicant, partyA.ID, "", http.StatusCreated)
	appB, _ := s.apply(t, applicant, partyB.ID, "", http.StatusCreated)
	appC, _ := s.apply(t, applicant, partyC.ID, "", http.StatusCreated)

	// 被接受進即時隊伍後，其他即時隊伍的待審申請一併取消。
	s.review(t, leaderA, partyA.ID, appA.ID, "accept", http.StatusOK)
	for _, id := range []uuid.UUID{appB.ID, appC.ID} {
		status, reason := s.applicationStatus(t, id)
		require.Equal(t, "CANCELLED", status)
		require.NotNil(t, reason)
		require.Equal(t, "ACCEPTED_ELSEWHERE", *reason)
	}
	require.Len(t, filter(s.notificationTypes(t, applicant), "party.application_auto_cancelled"), 2)

	// 已在即時隊伍時，後送的審核制申請立即取消，不再通知另一隊的隊長。
	leaderD := s.member(t, "EXCLEAD4", 80)
	partyD := s.approvalParty(t, leaderD, raid)
	alt := s.leaveAlt(t, applicant)
	for _, actor := range []partyActor{applicant, alt} {
		late, r := s.apply(t, actor, partyD.ID, "", http.StatusCreated)
		require.Equal(t, "CANCELLED", late.Status)
		var decision struct {
			DecidedAt *time.Time `json:"decided_at"`
		}
		r.decode(t, &decision)
		require.NotNil(t, decision.DecidedAt)
		status, reason := s.applicationStatus(t, late.ID)
		require.Equal(t, "CANCELLED", status)
		require.NotNil(t, reason)
		require.Equal(t, "ACCEPTED_ELSEWHERE", *reason)
		_, r = s.review(t, leaderD, partyD.ID, late.ID, "accept", http.StatusConflict)
		require.Equal(t, "PARTY_APPLICATION_NOT_PENDING", problem(t, r).Code)
	}
	require.Len(t, filter(s.notificationTypes(t, applicant), "party.application_auto_cancelled"), 4)
	require.NotContains(t, s.notificationTypes(t, leaderD), "party.application_created")
	require.Zero(t, s.outboxCount(t, "party.application_created", partyD.ID))
	require.Nil(t, s.partyDetail(t, leaderD, partyD.ID).Slots[1].Member)

	// 免審核隊伍同樣：自動接受遇到排他衝突時整次失敗，不留下申請。
	leaderE := s.member(t, "EXCLEAD5", 80)
	partyE, _ := s.createParty(t, leaderE, createBody(leaderE.characterID, raid), http.StatusCreated)
	_, r := s.apply(t, alt, partyE.ID, "", http.StatusConflict)
	require.Equal(t, "PARTY_ACTIVITY_CONFLICT", problem(t, r).Code)
	var n int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.party_applications WHERE party_id = $1`, partyE.ID).Scan(&n))
	require.Equal(t, 0, n)
}

func TestPartyApplication_CreateCancelsAccountPendingOnly(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	player := s.member(t, "ACCCRE01", 60)
	alt := s.leaveAlt(t, player)
	other := s.member(t, "ACCCRE03", 80)
	outsider := s.member(t, "ACCCRE04", 60)
	live := s.approvalParty(t, other, raid)
	future := s.approvalParty(t, other, raid, `"scheduled_at":"2099-01-01T00:00:00Z"`)
	mainApp, _ := s.apply(t, player, live.ID, "", 201)
	altApp, _ := s.apply(t, alt, live.ID, "", 201)
	unrelated, _ := s.apply(t, outsider, live.ID, "", 201)
	reservation, _ := s.apply(t, alt, future.ID, "", 201)

	s.createParty(t, player, createBody(player.characterID, raid, `"scheduled_at":"2099-01-02T00:00:00Z"`), 201)
	status, _ := s.applicationStatus(t, altApp.ID)
	require.Equal(t, "PENDING", status)
	s.createParty(t, player, createBody(player.characterID, raid), 201)
	for _, id := range []uuid.UUID{mainApp.ID, altApp.ID} {
		status, reason := s.applicationStatus(t, id)
		require.Equal(t, "CANCELLED", status)
		require.NotNil(t, reason)
		require.Equal(t, "ACCEPTED_ELSEWHERE", *reason)
	}
	require.Len(t, filter(s.notificationTypes(t, player), "party.application_auto_cancelled"), 2)
	for _, id := range []uuid.UUID{unrelated.ID, reservation.ID} {
		status, reason := s.applicationStatus(t, id)
		require.Equal(t, "PENDING", status)
		require.Nil(t, reason)
	}
}

func TestPartyApplication_AcceptExistingAccountConflict(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	player := s.member(t, "OCCMAIN", 60)
	alt := s.leaveAlt(t, player)
	leader := s.member(t, "OCCLEAD", 80)
	current, _ := s.createParty(t, player, createBody(player.characterID, raid), 201)
	other := s.approvalParty(t, leader, raid)

	// 既有資料可能同時有不同角色的即時席位和其他隊伍的待審申請。
	old := uuid.New()
	_, err := s.pool.Exec(t.Context(), `INSERT INTO party.party_applications
		(id, party_id, character_id, status, created_at) VALUES ($1, $2, $3, 'PENDING', $4)`,
		old, other.ID, alt.characterID, s.clk.Now())
	require.NoError(t, err)
	result, _ := s.review(t, leader, other.ID, old, "accept", 200)
	require.Equal(t, "CANCELLED", result.Status)
	status, reason := s.applicationStatus(t, old)
	require.Equal(t, "CANCELLED", status)
	require.NotNil(t, reason)
	require.Equal(t, "ACCEPTED_ELSEWHERE", *reason)
	require.Equal(t, other, s.partyDetail(t, leader, other.ID))
	require.Equal(t, current, s.partyDetail(t, player, current.ID))
	require.Len(t, filter(s.notificationTypes(t, alt), "party.application_auto_cancelled"), 1)
	require.Zero(t, s.outboxCount(t, "party.member_joined", other.ID))
}

func TestPartyApplication_ScheduledPartyDoesNotTakeExclusive(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	future := s.clk.Now().Add(72 * time.Hour).UTC().Format(time.RFC3339)
	leaderSched := s.member(t, "SCHLEAD1", 80)
	leaderLive := s.member(t, "SCHLEAD2", 80)
	applicant := s.member(t, "SCHAPPL1", 60)
	sched := s.approvalParty(t, leaderSched, raid, `"scheduled_at":"`+future+`"`)
	live := s.approvalParty(t, leaderLive, raid)

	appSched, _ := s.apply(t, applicant, sched.ID, "", http.StatusCreated)
	appLive, _ := s.apply(t, applicant, live.ID, "", http.StatusCreated)
	s.review(t, leaderSched, sched.ID, appSched.ID, "accept", http.StatusOK)
	var exclusive bool
	require.NoError(t, s.pool.QueryRow(t.Context(),
		`SELECT exclusive FROM party.party_members WHERE party_id = $1 AND character_id = $2`, sched.ID, applicant.characterID).Scan(&exclusive))
	require.False(t, exclusive)
	status, _ := s.applicationStatus(t, appLive.ID)
	require.Equal(t, "PENDING", status, "被預約隊伍接受不會取消即時隊伍的申請")
	s.review(t, leaderLive, live.ID, appLive.ID, "accept", http.StatusOK)
}

func TestPartyApplication_PasswordAndLinkedRequirements(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "PWDLEAD1", 80)
	applicant := s.member(t, "PWDAPPL1", 60)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"requires_password":true`, `"password":"1234"`), http.StatusCreated)

	_, r := s.apply(t, applicant, pb.ID, "", http.StatusForbidden)
	require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, r).Code)
	_, r = s.apply(t, applicant, pb.ID, fmt.Sprintf(`,"password":%q`, strings.Repeat("a", 21)), http.StatusBadRequest)
	require.Equal(t, "REQUEST_VALIDATION_FAILED", problem(t, r).Code)
	// 20 個中文字通過長度檢查，進入密碼比對。
	_, r = s.apply(t, applicant, pb.ID, fmt.Sprintf(`,"password":%q`, strings.Repeat("字", 20)), http.StatusForbidden)
	require.Equal(t, "PARTY_PASSWORD_INCORRECT", problem(t, r).Code)
	_, r = s.apply(t, applicant, pb.ID, `,"password":"9999"`, http.StatusForbidden)
	require.Equal(t, "PARTY_PASSWORD_INCORRECT", problem(t, r).Code)
	s.apply(t, applicant, pb.ID, `,"password":"1234"`, http.StatusCreated)

	// 不接受未綁 Discord 的隊伍：訪客與只有快速登入的會員都不能申請，綁定後可以。
	leader2 := s.member(t, "LNKLEAD1", 80)
	linked := s.approvalParty(t, leader2, raid, `"allow_unlinked":false`)
	_, r = s.apply(t, s.guestActor(t), linked.ID, "", http.StatusForbidden)
	require.Equal(t, "PARTY_UNLINKED_NOT_ALLOWED", problem(t, r).Code)
	quick := s.quickLoginMember(t, "LNKAPPL1", 60)
	_, r = s.apply(t, quick, linked.ID, "", http.StatusForbidden)
	require.Equal(t, "PARTY_UNLINKED_NOT_ALLOWED", problem(t, r).Code)
	_, err := s.pool.Exec(t.Context(),
		`INSERT INTO identity.auth_identities (id, account_id, provider, subject, created_at)
		 SELECT $1, account_id, 'DISCORD', 'discord-subject-lnk', now() FROM identity.characters WHERE id = $2`, uuid.New(), quick.characterID)
	require.NoError(t, err)
	s.apply(t, quick, linked.ID, "", http.StatusCreated)
}

func TestPartyApplication_ConcurrentAutoAcceptFillsOneSlotOnce(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "CNALEAD1", 80)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, raid), http.StatusCreated)

	const n = 6
	actors := make([]partyActor, n)
	for i := range actors {
		actors[i] = s.member(t, fmt.Sprintf("CNAAPL%02d", i), 60)
	}
	statuses := make([]int, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, _ := s.send(t, http.MethodPost, "/parties/"+pb.ID.String()+"/applications", randomIP(), actors[i].token,
				fmt.Sprintf(`{"character_id":%q}`, actors[i].characterID))
			statuses[i] = r.status
		}()
	}
	wg.Wait()

	created, conflicts := 0, 0
	for _, st := range statuses {
		switch st {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
			conflicts++
		default:
			t.Fatalf("非預期的狀態碼 %d（全部：%v）", st, statuses)
		}
	}
	require.Equal(t, 1, created, "只有一個空位，只有一人被接受")
	require.Equal(t, n-1, conflicts)
	var members int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.party_members WHERE party_id = $1 AND left_at IS NULL`, pb.ID).Scan(&members))
	require.Equal(t, 2, members)
}

func TestPartyApplication_ConcurrentAcceptsOfSameApplicantTakeOnce(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	applicant := s.member(t, "CNBAPPL1", 60)
	const n = 4
	leaders := make([]partyActor, n)
	parties := make([]partyBody, n)
	apps := make([]applicationBody, n)
	for i := range n {
		leaders[i] = s.member(t, fmt.Sprintf("CNBLED%02d", i), 80)
		parties[i] = s.approvalParty(t, leaders[i], raid)
		apps[i], _ = s.apply(t, applicant, parties[i].ID, "", http.StatusCreated)
	}

	statuses := make([]int, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, _ := s.send(t, http.MethodPatch, fmt.Sprintf("/parties/%s/applications/%s", parties[i].ID, apps[i].ID),
				randomIP(), leaders[i].token, `{"action":"accept"}`)
			statuses[i] = r.status
		}()
	}
	wg.Wait()

	ok := 0
	for _, st := range statuses {
		switch st {
		case http.StatusOK:
			ok++
		case http.StatusConflict:
		default:
			t.Fatalf("非預期的狀態碼 %d（全部：%v）", st, statuses)
		}
	}
	require.Equal(t, 1, ok, "同一角色同時只能被一個即時隊伍接受")
	var exclusive int
	require.NoError(t, s.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM party.party_members WHERE character_id = $1 AND left_at IS NULL AND exclusive`, applicant.characterID).Scan(&exclusive))
	require.Equal(t, 1, exclusive)
}

func filter(items []string, want string) []string {
	var out []string
	for _, it := range items {
		if it == want {
			out = append(out, it)
		}
	}
	return out
}

func TestPartyApplication_AcceptKeepsPendingWhenApplicantCharacterDeleted(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "UNALEAD1", 80)
	applicant := s.member(t, "UNAAPPL1", 60)
	pb := s.approvalParty(t, leader, raid)
	app, _ := s.apply(t, applicant, pb.ID, "", http.StatusCreated)

	_, err := s.pool.Exec(t.Context(), `UPDATE identity.characters SET deleted_at = now() WHERE id = $1`, applicant.characterID)
	require.NoError(t, err)

	_, r := s.review(t, leader, pb.ID, app.ID, "accept", http.StatusConflict)
	require.Equal(t, "PARTY_APPLICANT_UNAVAILABLE", problem(t, r).Code)
	status, _ := s.applicationStatus(t, app.ID)
	require.Equal(t, "PENDING", status)
	require.Nil(t, s.partyDetail(t, leader, pb.ID).Slots[1].Member)
	s.review(t, leader, pb.ID, app.ID, "reject", http.StatusOK)
}

func TestPartyApplication_AcceptKeepsPendingWithoutCompatibleSlot(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "NCSLEAD1", 80)
	applicant := s.member(t, "NCSAPPL1", 60)
	pb := s.approvalParty(t, leader, raid)
	app, _ := s.apply(t, applicant, pb.ID, "", http.StatusCreated)

	_, err := s.pool.Exec(t.Context(), `UPDATE identity.characters SET level = 20 WHERE id = $1`, applicant.characterID)
	require.NoError(t, err)

	_, r := s.review(t, leader, pb.ID, app.ID, "accept", http.StatusConflict)
	require.Equal(t, "PARTY_NO_COMPATIBLE_SLOT", problem(t, r).Code)
	status, _ := s.applicationStatus(t, app.ID)
	require.Equal(t, "PENDING", status)
	require.Nil(t, s.partyDetail(t, leader, pb.ID).Slots[1].Member)
}

func TestPartyApplication_HiddenAndClosedPartiesAreNotFound(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	applicant := s.member(t, "HCLAPPL1", 60)
	hiddenParty := s.approvalParty(t, s.member(t, "HCLLED01", 80), raid)
	closedParty := s.approvalParty(t, s.member(t, "HCLLED02", 80), raid)
	_, err := s.pool.Exec(t.Context(), `UPDATE party.parties SET status = 'HIDDEN', hidden_reason = 'MANUAL' WHERE id = $1`, hiddenParty.ID)
	require.NoError(t, err)
	_, err = s.pool.Exec(t.Context(), `UPDATE party.parties SET status = 'CLOSED', close_reason = 'LEADER_CLOSED', closed_at = now() WHERE id = $1`, closedParty.ID)
	require.NoError(t, err)

	for _, id := range []uuid.UUID{hiddenParty.ID, closedParty.ID} {
		_, r := s.apply(t, applicant, id, "", http.StatusNotFound)
		require.Equal(t, "PARTY_NOT_FOUND", problem(t, r).Code)
	}
}

func TestPartyApplication_PendingListPaginatesByApplicationOrder(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "PAGLEAD1", 80)
	pb := s.approvalParty(t, leader, raid, `"slots":[{},{},{},{}]`)
	var want []uuid.UUID
	for i := range 3 {
		app, _ := s.apply(t, s.member(t, fmt.Sprintf("PAGAPL%02d", i), 60), pb.ID, "", http.StatusCreated)
		want = append(want, app.ID)
		s.clk.Advance(time.Second)
	}

	type pageBody struct {
		Items []struct {
			ID uuid.UUID `json:"id"`
		} `json:"items"`
		NextCursor *string `json:"next_cursor"`
	}
	r, _ := s.send(t, http.MethodGet, "/parties/"+pb.ID.String()+"/applications?limit=2", randomIP(), leader.token, "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var first pageBody
	r.decode(t, &first)
	require.Len(t, first.Items, 2)
	require.Equal(t, want[0], first.Items[0].ID)
	require.Equal(t, want[1], first.Items[1].ID)
	require.NotNil(t, first.NextCursor)

	r, _ = s.send(t, http.MethodGet, "/parties/"+pb.ID.String()+"/applications?limit=2&cursor="+*first.NextCursor, randomIP(), leader.token, "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var second pageBody
	r.decode(t, &second)
	require.Len(t, second.Items, 1)
	require.Equal(t, want[2], second.Items[0].ID)
	require.Nil(t, second.NextCursor)
}

func TestPartyApplication_LeaderAccountSkipsPassword(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "LPWLEAD1", 80)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"requires_password":true`, `"password":"1234"`), http.StatusCreated)

	r, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), leader.token,
		`{"player_code":"TEST0064","name":"隊長小號","job_class_id":100,"level":60}`)
	require.Equal(t, http.StatusCreated, r.status, string(r.body))
	var created struct {
		ID uuid.UUID `json:"id"`
	}
	r.decode(t, &created)
	alt := partyActor{token: leader.token, characterID: created.ID}

	app, _ := s.apply(t, alt, pb.ID, `,"password":"wrong"`, http.StatusCreated)
	require.Equal(t, "ACCEPTED", app.Status, "隊長帳號免密碼，帶錯的密碼也不比對")
	require.NotContains(t, s.notificationTypes(t, leader), "party.application_created", "隊長自己申請時不通知自己")
}

func TestPartyApplication_CancelAndAcceptRaceSettlesOnce(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	for i := range 4 {
		leader := s.member(t, fmt.Sprintf("RACLED%02d", i), 80)
		applicant := s.member(t, fmt.Sprintf("RACAPL%02d", i), 60)
		pb := s.approvalParty(t, leader, raid)
		app, _ := s.apply(t, applicant, pb.ID, "", http.StatusCreated)

		var acceptStatus, cancelStatus int
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			r, _ := s.send(t, http.MethodPatch, fmt.Sprintf("/parties/%s/applications/%s", pb.ID, app.ID), randomIP(), leader.token, `{"action":"accept"}`)
			acceptStatus = r.status
		}()
		go func() {
			defer wg.Done()
			r, _ := s.send(t, http.MethodDelete, fmt.Sprintf("/parties/%s/applications/%s", pb.ID, app.ID), randomIP(), applicant.token, "")
			cancelStatus = r.status
		}()
		wg.Wait()

		status, _ := s.applicationStatus(t, app.ID)
		var members int
		require.NoError(t, s.pool.QueryRow(t.Context(),
			`SELECT count(*) FROM party.party_members WHERE party_id = $1 AND character_id = $2 AND left_at IS NULL`, pb.ID, applicant.characterID).Scan(&members))
		switch acceptStatus {
		case http.StatusOK:
			require.Equal(t, http.StatusConflict, cancelStatus)
			require.Equal(t, "ACCEPTED", status)
			require.Equal(t, 1, members)
		default:
			require.Equal(t, http.StatusConflict, acceptStatus)
			require.Equal(t, http.StatusNoContent, cancelStatus)
			require.Equal(t, "CANCELLED", status)
			require.Equal(t, 0, members)
		}
	}
}

func TestPartyApplication_ClosedPartyCannotAcceptAndGuestsCannotApplyToScheduled(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "CGSLEAD1", 80)
	applicant := s.member(t, "CGSAPPL1", 60)
	pb := s.approvalParty(t, leader, raid)
	app, _ := s.apply(t, applicant, pb.ID, "", http.StatusCreated)
	_, err := s.pool.Exec(t.Context(), `UPDATE party.parties SET status = 'CLOSED', close_reason = 'LEADER_CLOSED', closed_at = now() WHERE id = $1`, pb.ID)
	require.NoError(t, err)
	_, r := s.review(t, leader, pb.ID, app.ID, "accept", http.StatusNotFound)
	require.Equal(t, "PARTY_NOT_FOUND", problem(t, r).Code)
	var members int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.party_members WHERE party_id = $1 AND left_at IS NULL`, pb.ID).Scan(&members))
	require.Equal(t, 1, members)

	future := s.clk.Now().Add(72 * time.Hour).UTC().Format(time.RFC3339)
	sched := s.approvalParty(t, s.member(t, "CGSLEAD2", 80), raid, `"scheduled_at":"`+future+`"`)
	_, r = s.apply(t, s.guestActor(t), sched.ID, "", http.StatusForbidden)
	require.Equal(t, "PARTY_GUEST_NOT_ALLOWED", problem(t, r).Code)
}

func TestPartyApplication_NoApprovalAcceptCancelsOtherPendingImmediateApplications(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	applicant := s.member(t, "AUTCAPL1", 60)
	partyA := s.approvalParty(t, s.member(t, "AUTCLED1", 80), raid)
	partyB := s.approvalParty(t, s.member(t, "AUTCLED2", 80), raid)
	appA, _ := s.apply(t, applicant, partyA.ID, "", http.StatusCreated)
	appB, _ := s.apply(t, applicant, partyB.ID, "", http.StatusCreated)
	leaderC := s.member(t, "AUTCLED3", 80)
	partyC, _ := s.createParty(t, leaderC, createBody(leaderC.characterID, raid), http.StatusCreated)

	got, _ := s.apply(t, applicant, partyC.ID, "", http.StatusCreated)
	require.Equal(t, "ACCEPTED", got.Status)
	for _, id := range []uuid.UUID{appA.ID, appB.ID} {
		status, reason := s.applicationStatus(t, id)
		require.Equal(t, "CANCELLED", status)
		require.NotNil(t, reason)
		require.Equal(t, "ACCEPTED_ELSEWHERE", *reason)
	}
	require.Len(t, filter(s.notificationTypes(t, applicant), "party.application_auto_cancelled"), 2)
}

func TestPartyApplication_PasswordRateLimitCountsOnlyWrongGuesses(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "PRLLEAD1", 80)
	guesser := s.member(t, "PRLAPPL1", 60)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"requires_password":true`, `"password":"right"`), http.StatusCreated)
	path := "/parties/" + pb.ID.String() + "/applications"
	body := fmt.Sprintf(`{"character_id":%q,"password":%%q}`, guesser.characterID)
	ip := randomIP()
	send := func(pw string) result {
		r, _ := s.send(t, http.MethodPost, path, ip, guesser.token, fmt.Sprintf(body, pw))
		return r
	}

	// 密碼正確（含之後因已在隊而失敗）不消耗額度：連續 8 次都不會被限流。
	require.Equal(t, http.StatusCreated, send("right").status)
	for range 7 {
		r := send("right")
		require.Equal(t, http.StatusConflict, r.status, string(r.body))
		require.Equal(t, "PARTY_ALREADY_MEMBER", problem(t, r).Code)
	}
	// 密碼錯誤只能 5 次，第 6 次被限流，之後連正確密碼也要等。
	for range 5 {
		require.Equal(t, http.StatusForbidden, send("wrong").status)
	}
	r := send("wrong")
	require.Equal(t, http.StatusTooManyRequests, r.status, string(r.body))
	require.NotEmpty(t, r.header.Get("Retry-After"))
	require.Equal(t, http.StatusTooManyRequests, send("right").status, "額度用完時不比對密碼")
}

// raceOnAccountLock 重現「無鎖讀取之後、上鎖之前資料被改」的競態：測試先鎖住申請人的帳號列，
// 讓申請在交易開頭卡住，待它確實在等鎖後才執行 during 改資料，再放開鎖，回傳申請的回應。
func (s identityServer) raceOnAccountLock(t *testing.T, a partyActor, send func() result, during func()) result {
	t.Helper()
	return s.raceOnAccountLockTx(t, a, send, func(pgx.Tx) { during() })
}

// endAccountWhileWaiting 讓 send 等在 a 的帳號鎖上，再於持鎖的交易內把帳號標成已合併，模擬等待期間帳號結束。
func (s identityServer) endAccountWhileWaiting(t *testing.T, a partyActor, send func() result) result {
	t.Helper()
	return s.raceOnAccountLockTx(t, a, send, func(tx pgx.Tx) {
		endMemberAccount(t, tx, a.characterID, s.clk.Now())
	})
}

func endMemberAccount(t *testing.T, tx pgx.Tx, characterID uuid.UUID, now time.Time) {
	t.Helper()
	tag, err := tx.Exec(t.Context(), `WITH target AS (
			INSERT INTO identity.accounts (id, kind, created_at) VALUES ($2, 'MEMBER', $3) RETURNING id)
		UPDATE identity.accounts SET merged_into = $2
		WHERE id = (SELECT account_id FROM identity.characters WHERE id = $1)`, characterID, uuid.New(), now)
	require.NoError(t, err)
	require.Equal(t, int64(1), tag.RowsAffected())
}

func (s identityServer) raceOnAccountLockTx(t *testing.T, a partyActor, send func() result, during func(pgx.Tx)) result {
	t.Helper()
	tx, err := s.pool.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	_, err = tx.Exec(t.Context(),
		`SELECT 1 FROM identity.accounts WHERE id = (SELECT account_id FROM identity.characters WHERE id = $1) FOR UPDATE`, a.characterID)
	require.NoError(t, err)

	done := make(chan result, 1)
	go func() { done <- send() }()
	require.Eventually(t, func() bool {
		// 只看卡在帳號鎖上的其他連線，不受其他等鎖的連線影響；查詢失敗當作還沒等到，下一輪再試。
		var waiting int
		err := s.pool.QueryRow(t.Context(),
			`SELECT count(*) FROM pg_stat_activity
			 WHERE datname = current_database() AND pid <> pg_backend_pid()
			   AND wait_event_type = 'Lock' AND query LIKE '%identity.accounts%'`).Scan(&waiting)
		return err == nil && waiting > 0
	}, 10*time.Second, 50*time.Millisecond, "申請應該卡在帳號鎖上")

	during(tx)
	require.NoError(t, tx.Commit(t.Context()))
	select {
	case r := <-done:
		return r
	case <-time.After(15 * time.Second):
		t.Fatal("申請沒有在放開鎖後完成")
		return result{}
	}
}

func TestPartyApplication_AffectedSetGrowsAfterReadReturnsConcurrentChange(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	applicant := s.member(t, "CCGAPPL1", 60)
	alt := s.leaveAlt(t, applicant)
	leaderA := s.member(t, "CCGLEAD1", 80)
	partyA, _ := s.createParty(t, leaderA, createBody(leaderA.characterID, raid), http.StatusCreated) // 免審核，申請當下自動接受
	partyB := s.approvalParty(t, s.member(t, "CCGLEAD2", 80), raid)

	r := s.raceOnAccountLock(t, applicant,
		func() result {
			r, _ := s.send(t, http.MethodPost, "/parties/"+partyA.ID.String()+"/applications", randomIP(), applicant.token,
				fmt.Sprintf(`{"character_id":%q}`, applicant.characterID))
			return r
		},
		func() {
			// 無鎖讀取後，同帳號的另一個角色才在其他即時隊伍留下待審申請。
			_, err := s.pool.Exec(t.Context(),
				`INSERT INTO party.party_applications (id, party_id, character_id, preferred_slot_id, status, created_at)
				 VALUES ($1, $2, $3, NULL, 'PENDING', now())`, uuid.New(), partyB.ID, alt.characterID)
			require.NoError(t, err)
		})

	require.Equal(t, http.StatusConflict, r.status, string(r.body))
	require.Equal(t, "PARTY_CONCURRENT_CHANGE", problem(t, r).Code)
	var members, apps int
	require.NoError(t, s.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM party.party_members WHERE party_id = $1 AND left_at IS NULL`, partyA.ID).Scan(&members))
	require.NoError(t, s.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM party.party_applications WHERE party_id = $1`, partyA.ID).Scan(&apps))
	require.Equal(t, 1, members, "整筆不變：申請人沒有被接受")
	require.Equal(t, 0, apps)
	var statusB string
	require.NoError(t, s.pool.QueryRow(t.Context(),
		`SELECT status FROM party.party_applications WHERE party_id = $1`, partyB.ID).Scan(&statusB))
	require.Equal(t, "PENDING", statusB, "另一支隊伍的待審申請不受影響")

	// 客戶端重送一次：這次集合已包含另一支隊伍，申請成功並取消那筆申請。
	app, _ := s.apply(t, applicant, partyA.ID, "", http.StatusCreated)
	require.Equal(t, "ACCEPTED", app.Status)
	require.NoError(t, s.pool.QueryRow(t.Context(),
		`SELECT status FROM party.party_applications WHERE party_id = $1`, partyB.ID).Scan(&statusB))
	require.Equal(t, "CANCELLED", statusB)
}

func TestPartyApplication_LeaderStatusChangesAfterPrecheck(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)

	t.Run("預判是隊長、鎖定後已不是隊長：不能略過密碼", func(t *testing.T) {
		leader := s.member(t, "LSCLEAD1", 80)
		pb, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"requires_password":true`, `"password":"right"`), http.StatusCreated)
		r := s.raceOnAccountLock(t, leader,
			func() result {
				r, _ := s.send(t, http.MethodPost, "/parties/"+pb.ID.String()+"/applications", randomIP(), leader.token,
					fmt.Sprintf(`{"character_id":%q}`, leader.characterID))
				return r
			},
			func() {
				_, err := s.pool.Exec(t.Context(),
					`UPDATE party.party_members SET left_at = now(), leave_reason = 'LEFT' WHERE party_id = $1 AND role = 'LEADER'`, pb.ID)
				require.NoError(t, err)
			})
		require.Equal(t, http.StatusConflict, r.status, string(r.body))
		require.Equal(t, "PARTY_CONCURRENT_CHANGE", problem(t, r).Code)
		var apps int
		require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.party_applications WHERE party_id = $1`, pb.ID).Scan(&apps))
		require.Equal(t, 0, apps)
	})

	t.Run("預判不是隊長、鎖定後成為隊長：免密碼並退還額度", func(t *testing.T) {
		leader := s.member(t, "LSCLEAD2", 80)
		pb, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"requires_password":true`, `"password":"right"`), http.StatusCreated)
		applicant := s.member(t, "LSCAPPL1", 60)
		r, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), applicant.token,
			`{"player_code":"TEST0065","name":"小號","job_class_id":100,"level":60}`)
		require.Equal(t, http.StatusCreated, r.status, string(r.body))
		var alt struct {
			ID uuid.UUID `json:"id"`
		}
		r.decode(t, &alt)

		ip := randomIP()
		res := s.raceOnAccountLock(t, applicant,
			func() result {
				r, _ := s.send(t, http.MethodPost, "/parties/"+pb.ID.String()+"/applications", ip, applicant.token,
					fmt.Sprintf(`{"character_id":%q,"password":"wrong"}`, applicant.characterID))
				return r
			},
			func() {
				// 同一帳號的另一個角色在這之間成為隊長。
				_, err := s.pool.Exec(t.Context(),
					`UPDATE party.party_members SET character_id = $2 WHERE party_id = $1 AND role = 'LEADER'`, pb.ID, alt.ID)
				require.NoError(t, err)
			})
		require.Equal(t, http.StatusCreated, res.status, string(res.body))

		// 預判時扣的額度要退還：之後再猜 5 次錯誤密碼仍不會被限流（隊長身分已變，這裡改用新帳號對同一支隊伍驗證）。
		guesser := s.member(t, "LSCGUES1", 60)
		for range 5 {
			rr, _ := s.send(t, http.MethodPost, "/parties/"+pb.ID.String()+"/password-checks", ip, guesser.token, `{"password":"wrong"}`)
			require.Equal(t, http.StatusForbidden, rr.status, "額度已退還，同一個 IP 的 5 次猜測都還在額度內：%s", string(rr.body))
		}
	})
}

// 路徑參數驗證失敗時還沒讀 body；開啟契約核對也不能把這個情況當成宣告了 body 卻沒綁定。
func TestPartyApplication_PasswordCheckRejectsMalformedPartyID(t *testing.T) {
	s := newIdentityServer(t)
	guesser := s.member(t, "PRLBADID", 60)
	r, _ := s.send(t, http.MethodPost, "/parties/not-a-uuid/password-checks", randomIP(), guesser.token, `{"password":"x"}`)
	require.Equal(t, http.StatusBadRequest, r.status, string(r.body))
	require.Equal(t, "REQUEST_VALIDATION_FAILED", problem(t, r).Code)
}
