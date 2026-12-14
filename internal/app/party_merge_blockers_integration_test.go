//go:build integration

// 用途：驗證會員合併預覽與確認都會檢查雙方角色的隊伍佔用與待審申請。

package app_test

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

type partyMergeProblem struct {
	Code    string `json:"code"`
	Preview struct {
		Token     *string    `json:"merge_token"`
		ExpiresAt *time.Time `json:"expires_at"`
		Blockers  []struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"blockers"`
	} `json:"merge_preview"`
}

func (s identityServer) bindPartyMergeSource(t *testing.T, source partyActor) string {
	t.Helper()
	subject := uuid.NewString()
	_, err := s.pool.Exec(t.Context(), `INSERT INTO identity.auth_identities (id, account_id, provider, subject, created_at)
        SELECT $1, account_id, 'DISCORD', $2, $3 FROM identity.characters WHERE id=$4`,
		uuid.New(), subject, s.clk.Now(), source.characterID)
	require.NoError(t, err)
	return subject
}

func (s identityServer) partyMergePreview(t *testing.T, dc *discord.Fake, subject string, target partyActor) partyMergeProblem {
	t.Helper()
	auth, cookies := s.send(t, http.MethodGet, "/auth/discord/authorize?intent=link", randomIP(), target.token, "")
	require.Equal(t, http.StatusOK, auth.status, string(auth.body))
	var body struct {
		AuthorizeURL string `json:"authorize_url"`
	}
	auth.decode(t, &body)
	u, err := url.Parse(body.AuthorizeURL)
	require.NoError(t, err)
	code := uuid.NewString()
	dc.SetUser(code, discord.User{ID: subject})
	link, _ := s.sendWithCookies(t, http.MethodPost, "/me/identities/discord", randomIP(), []*http.Cookie{
		{Name: httpx.SessionCookieName, Value: target.token},
		findCookie(cookies, "oneshort_discord_oauth"),
	}, fmt.Sprintf(`{"code":%q,"state":%q}`, code, u.Query().Get("state")))
	require.Equal(t, http.StatusConflict, link.status, string(link.body))
	require.Equal(t, "application/problem+json", link.header.Get("Content-Type"))
	var result partyMergeProblem
	link.decode(t, &result)
	return result
}

func TestPartyMergeBlockers_Preview(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	source := s.member(t, "MRGSRC", 60)
	target := s.quickLoginMember(t, "MRGTGT", 60)
	alt := s.leaveAlt(t, source, "MRGALT")
	raid := s.firstRaidTargetID(t)
	hidden := s.approvalParty(t, alt, raid)
	_, err := s.pool.Exec(t.Context(), `UPDATE party.parties SET status='HIDDEN', hidden_reason='MANUAL' WHERE id=$1`, hidden.ID)
	require.NoError(t, err)
	scheduled := s.approvalParty(t, s.member(t, "MRGHEAD", 80), raid, `"scheduled_at":"2099-01-01T00:00:00Z"`)
	s.apply(t, target, scheduled.ID, "", http.StatusCreated)

	problem := s.partyMergePreview(t, dc, s.bindPartyMergeSource(t, source), target)
	require.Equal(t, "IDENTITY_MERGE_BLOCKED", problem.Code)
	require.Nil(t, problem.Preview.Token)
	require.Nil(t, problem.Preview.ExpiresAt)
	var codes []string
	for _, b := range problem.Preview.Blockers {
		require.NotEmpty(t, b.Message)
		codes = append(codes, b.Code)
	}
	require.ElementsMatch(t, []string{"SOURCE_PARTY_MEMBER", "TARGET_PARTY_APPLICATION_PENDING"}, codes)
	var intents int
	require.NoError(t, s.pool.QueryRow(t.Context(), "SELECT count(*) FROM identity.merge_intents").Scan(&intents))
	require.Zero(t, intents)
}

func TestPartyMergeBlockers_ConfirmRechecksAndConsumesToken(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	source := s.member(t, "MERGESRC", 60)
	target := s.quickLoginMember(t, "MERGETGT", 60)
	preview := s.partyMergePreview(t, dc, s.bindPartyMergeSource(t, source), target)
	require.Equal(t, "IDENTITY_MERGE_REQUIRED", preview.Code)
	require.NotNil(t, preview.Preview.Token)
	body := fmt.Sprintf(`{"merge_token":%q}`, *preview.Preview.Token)

	// 預覽完成後才加入預約隊伍。此時已額滿，即使不佔用即時隊伍也要阻擋。
	leader := s.member(t, "MERGELDR", 80)
	scheduled := s.approvalParty(t, leader, s.firstRaidTargetID(t), `"scheduled_at":"2099-01-01T00:00:00Z"`)
	app, _ := s.apply(t, target, scheduled.ID, "", http.StatusCreated)
	s.review(t, leader, scheduled.ID, app.ID, "accept", http.StatusOK)
	require.Equal(t, "ACTIVE", s.partyDetail(t, target, scheduled.ID).Status)

	blocked, cookies := s.send(t, http.MethodPost, "/me/account-merges", randomIP(), target.token, body)
	require.Equal(t, http.StatusConflict, blocked.status, string(blocked.body))
	require.Equal(t, "IDENTITY_MERGE_BLOCKED", problem(t, blocked).Code)
	require.Empty(t, blocked.header.Get("X-Oneshort-Session"))
	require.Empty(t, cookies)
	for _, actor := range []partyActor{source, target} {
		me, _ := s.send(t, http.MethodGet, "/me", randomIP(), actor.token, "")
		require.Equal(t, http.StatusOK, me.status)
		var profile struct {
			Character struct {
				ID uuid.UUID `json:"id"`
			} `json:"character"`
		}
		me.decode(t, &profile)
		require.Equal(t, actor.characterID, profile.Character.ID)
	}
	s.removePartyMember(t, scheduled.ID, target, "me?character_id="+target.characterID.String(), http.StatusNoContent)
	retry, _ := s.send(t, http.MethodPost, "/me/account-merges", randomIP(), target.token, body)
	require.Equal(t, http.StatusBadRequest, retry.status, string(retry.body))
	require.Equal(t, "IDENTITY_MERGE_TOKEN_INVALID", problem(t, retry).Code)
}

func TestPartyMergeBlockers_FormerMembersAndCancelledApplicationsKeepHistory(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	source := s.member(t, "PASTSRC", 60)
	target := s.quickLoginMember(t, "PASTTGT", 60)
	var targetAccountID uuid.UUID
	require.NoError(t, s.pool.QueryRow(t.Context(),
		"SELECT account_id FROM identity.character_profiles_v WHERE id = $1", target.characterID).Scan(&targetAccountID))
	leader := s.member(t, "PASTLDR", 80)
	room := s.approvalParty(t, leader, s.firstRaidTargetID(t))
	app, _ := s.apply(t, source, room.ID, "", http.StatusCreated)
	s.review(t, leader, room.ID, app.ID, "accept", http.StatusOK)
	member := s.partyDetail(t, source, room.ID).Slots[1].Member
	require.NotNil(t, member)
	s.removePartyMember(t, room.ID, source, "me?character_id="+source.characterID.String(), http.StatusNoContent)
	pending, _ := s.apply(t, source, room.ID, "", http.StatusCreated)
	require.Equal(t, "PENDING", pending.Status)
	subject := s.bindPartyMergeSource(t, source)
	blocked := s.partyMergePreview(t, dc, subject, target)
	require.Equal(t, "IDENTITY_MERGE_BLOCKED", blocked.Code)
	require.Nil(t, blocked.Preview.Token)
	require.Nil(t, blocked.Preview.ExpiresAt)
	require.Len(t, blocked.Preview.Blockers, 1)
	require.Equal(t, "SOURCE_PARTY_APPLICATION_PENDING", blocked.Preview.Blockers[0].Code)

	cancel, _ := s.send(t, http.MethodDelete, fmt.Sprintf("/parties/%s/applications/%s", room.ID, pending.ID), randomIP(), source.token, "")
	require.Equal(t, http.StatusNoContent, cancel.status)

	preview := s.partyMergePreview(t, dc, subject, target)
	require.Equal(t, "IDENTITY_MERGE_REQUIRED", preview.Code)
	require.Empty(t, preview.Preview.Blockers)
	require.NotNil(t, preview.Preview.Token)
	merged, _ := s.send(t, http.MethodPost, "/me/account-merges", randomIP(), target.token,
		fmt.Sprintf(`{"merge_token":%q}`, *preview.Preview.Token))
	require.Equal(t, http.StatusOK, merged.status, string(merged.body))
	status, reason := s.applicationStatus(t, pending.ID)
	require.Equal(t, "CANCELLED", status)
	require.NotNil(t, reason)
	require.Equal(t, "APPLICANT", *reason)
	status, _ = s.applicationStatus(t, app.ID)
	require.Equal(t, "ACCEPTED", status)
	var kept bool
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT EXISTS (
		SELECT 1 FROM party.party_members m
		JOIN identity.character_profiles_v c ON c.id = m.character_id
		JOIN party.party_applications a ON a.party_id = m.party_id AND a.character_id = m.character_id
		WHERE m.party_id = $1 AND m.character_id = $2 AND c.account_id = $3
		  AND m.id = $4 AND m.joined_at = $5 AND m.left_at IS NOT NULL AND m.leave_reason = 'LEFT'
		  AND a.id = $6
	)`, room.ID, source.characterID, targetAccountID, member.MemberID, member.JoinedAt, pending.ID).Scan(&kept))
	require.True(t, kept)
}
