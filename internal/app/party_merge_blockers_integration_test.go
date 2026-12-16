//go:build integration

// 用途：驗證會員合併的隊伍阻擋條件、歷史保留與來源帳號授權撤銷。

package app_test

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/testkit"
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

func (s identityServer) requireMergeBlockedByReopen(t *testing.T, target partyActor, token string, partyID uuid.UUID) {
	t.Helper()
	// 另一筆交易在合併等鎖時重新公開隊伍，先前的預覽不能讓合併繼續。
	ctx := t.Context()
	p, err := s.container.Identity.Resolve(ctx, target.token)
	require.NoError(t, err)
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `UPDATE party.parties SET status='RECRUITING', hidden_reason=NULL
		WHERE id=$1 RETURNING pg_backend_pid()`, partyID).Scan(&blocker))
	done := make(chan error, 1)
	go func() {
		_, err := s.container.Identity.ConfirmAccountMerge(ctx, p, identity.ConfirmAccountMergeInput{MergeToken: token})
		done <- err
	}()
	s.waitForPartyQueryLock(t, blocker, "party.parties")
	require.NoError(t, tx.Commit(ctx))
	require.ErrorIs(t, <-done, party.ErrConcurrentChange)
	_, err = s.pool.Exec(ctx, "UPDATE party.parties SET status='HIDDEN', hidden_reason='MANUAL' WHERE id=$1", partyID)
	require.NoError(t, err)
}

func TestAccountMerge_PartyAccess(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	source := s.member(t, "PMSRC", 60)
	alt := s.leaveAlt(t, source, "PMALT")
	target := s.member(t, "PMTGT", 60)
	other := s.member(t, "PMOTHER", 60)
	sourceID, targetID := s.membershipAccount(t, source), s.membershipAccount(t, target)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "PMLEAD", 80)
	quick, _ := s.createParty(t, leader, createBody(leader.characterID, raid,
		`"kind":"QUICK"`, `"requires_password":true`, `"password":"pass"`), http.StatusCreated)
	standard, _ := s.createParty(t, leader, createBody(leader.characterID, raid,
		`"scheduled_at":"2099-01-01T00:00:00Z"`, `"requires_password":true`, `"password":"pass"`), http.StatusCreated)
	hidden := s.approvalParty(t, source, raid, `"scheduled_at":"2099-01-01T00:00:00Z"`)
	_, err := s.pool.Exec(t.Context(), `UPDATE party.parties SET status='HIDDEN', hidden_reason='MANUAL' WHERE id=$1`, hidden.ID)
	require.NoError(t, err)
	_, err = s.pool.Exec(t.Context(), `INSERT INTO messaging.chat_messages
		(channel_type, channel_id, sender_character_id, client_msg_id, body, created_at)
		VALUES ('PARTY', $1, $2, gen_random_uuid(), '原角色發言', $3)`, hidden.ID, source.characterID, s.clk.Now())
	require.NoError(t, err)
	messages := s.partyMessages(t, source, hidden.ID)
	require.Len(t, messages, 1)
	require.NotEmpty(t, messages[0].MessageID)
	require.Equal(t, source.characterID, messages[0].Sender.ID)
	require.Equal(t, "原角色發言", messages[0].Body)

	// 同一帳號的兩個角色都有看房紀錄，只有一份帳號層級的檢視授權。
	_, err = s.pool.Exec(t.Context(), `WITH visitors AS (
		INSERT INTO party.party_visitors (party_id, character_id, password_verified, entered_at)
		SELECT $1, id, true, $2 FROM identity.characters WHERE id = ANY($3::uuid[])
		RETURNING character_id
	)
	INSERT INTO party.party_password_grants (party_id, account_id, granted_at, expires_at)
	SELECT DISTINCT $4::uuid, c.account_id, $2::timestamptz, $5::timestamptz
	FROM visitors v JOIN identity.characters c ON c.id = v.character_id`,
		quick.ID, s.clk.Now(), []uuid.UUID{source.characterID, alt.characterID, target.characterID, other.characterID},
		standard.ID, s.clk.Now().Add(24*time.Hour))
	require.NoError(t, err)

	token := s.accountMergeToken(t, dc, source, target)
	s.requireMergeBlockedByReopen(t, target, token, hidden.ID)
	require.Equal(t, sourceID, s.membershipAccount(t, source))
	s.requireGuildCount(t, 2, "SELECT count(*) FROM party.party_visitors WHERE party_id=$1 AND character_id IN ($2,$3)", quick.ID, source.characterID, alt.characterID)
	target.token = s.confirmAccountMerge(t, target, token)
	require.Equal(t, messages, s.partyMessages(t, target, hidden.ID))

	for _, actor := range []partyActor{source, alt, target, other} {
		var visit, verified bool
		require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) > 0, COALESCE(bool_and(password_verified), false)
			FROM party.party_visitors WHERE party_id=$1 AND character_id=$2`, quick.ID, actor.characterID).Scan(&visit, &verified))
		require.Equal(t, actor == target || actor == other, visit)
		require.Equal(t, visit, verified)
	}
	for _, id := range []uuid.UUID{sourceID, targetID, s.membershipAccount(t, other)} {
		var grant bool
		var revokedVisit, revokedMember int
		require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT
			EXISTS(SELECT 1 FROM party.party_password_grants WHERE party_id=$1 AND account_id=$2),
			count(*) FILTER (WHERE data->>'room'=$3),
			count(*) FILTER (WHERE data->'rooms' @> jsonb_build_array($4::text, $4::text||':chat'))
			FROM platform.outbox_events WHERE room='account:'||$2::uuid::text AND type='subscription.revoked'`,
			standard.ID, id, "party:"+quick.ID.String(), "party:"+hidden.ID.String()).Scan(&grant, &revokedVisit, &revokedMember))
		require.Equal(t, id != sourceID, grant)
		want := 0
		if id == sourceID {
			want = 1
		}
		require.Equal(t, want, revokedVisit)
		require.Equal(t, want, revokedMember)
	}
	require.Equal(t, targetID, s.membershipAccount(t, source))
	var seated bool
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT EXISTS (
		SELECT 1 FROM party.party_members WHERE party_id=$1 AND character_id=$2 AND role='LEADER' AND left_at IS NULL
	)`, hidden.ID, source.characterID).Scan(&seated))
	require.True(t, seated)

	t.Run("只有目標帳號佔席", func(t *testing.T) {
		from, to := s.member(t, "PMEMPTY", 60), s.member(t, "PMSEAT", 60)
		toID := s.membershipAccount(t, to)
		room := s.approvalParty(t, to, raid, `"scheduled_at":"2099-01-01T00:00:00Z"`)
		_, err := s.pool.Exec(t.Context(), "UPDATE party.parties SET status='HIDDEN', hidden_reason='MANUAL' WHERE id=$1", room.ID)
		require.NoError(t, err)
		intent := s.accountMergeToken(t, dc, from, to)
		s.requireMergeBlockedByReopen(t, to, intent, room.ID)
		s.confirmAccountMerge(t, to, intent)
		require.Equal(t, toID, s.membershipAccount(t, from))
	})
}
