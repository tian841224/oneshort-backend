//go:build integration

// 用途：驗證入會申請的重送、審核、切換加入方式、通知送達與交易回滾。

package app_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/testkit"
)

type pendingGuildPage struct {
	Items []struct {
		ID          uuid.UUID `json:"id"`
		AccountID   uuid.UUID `json:"account_id"`
		DisplayName string    `json:"display_name"`
		CreatedAt   time.Time `json:"created_at"`
	} `json:"items"`
	Next *string `json:"next_cursor"`
}

func (s identityServer) pendingGuildPage(t *testing.T, reviewer partyActor, path, query string) pendingGuildPage {
	t.Helper()
	r := s.membershipRequest(t, reviewer, http.MethodGet, path+"/join-requests"+query, "", http.StatusOK)
	var page pendingGuildPage
	r.decode(t, &page)
	require.NotNil(t, page.Items)
	return page
}

func (s identityServer) requireGuildCount(t *testing.T, want int, query string, args ...any) {
	t.Helper()
	var got int
	require.NoError(t, s.pool.QueryRow(t.Context(), query, args...).Scan(&got))
	require.Equal(t, want, got, query)
}

func TestAccountMerge_GuildJoinRequests(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	source := s.member(t, "GMSRC", 60)
	target := s.member(t, "GMTGT", 60)
	leader := s.member(t, "GMOWNER", 90)
	sourceID, targetID := s.membershipAccount(t, source), s.membershipAccount(t, target)
	apply := func(name string, applicant partyActor) (string, uuid.UUID) {
		t.Helper()
		path := s.membershipGuild(t, leader, `{"name":"`+name+`","join_mode":"APPROVAL"}`)
		s.joinGuildAs(t, applicant, path, "{}", "PENDING")
		page := s.pendingGuildPage(t, leader, path, "")
		require.Len(t, page.Items, 1)
		return path, page.Items[0].ID
	}
	submitted := s.clk.Now()
	single, singleID := apply("沿用申請", source)
	both, bothTargetID := apply("保留目標申請", target)
	s.joinGuildAs(t, source, both, "{}", "PENDING")
	sourceMember, redundantTargetID := apply("來源已入會", target)
	targetMember, redundantSourceID := apply("目標已入會", source)
	for path, member := range map[string]partyActor{sourceMember: source, targetMember: target} {
		s.membershipRequest(t, leader, http.MethodPatch, path, `{"join_mode":"OPEN"}`, http.StatusOK)
		s.joinGuildAs(t, member, path, "{}", "JOINED")
	}

	leaderID := s.membershipAccount(t, leader)
	oldGuild := strings.TrimPrefix(sourceMember, "/guilds/")
	accepted, rejected := uuid.New(), uuid.New()
	_, err := s.pool.Exec(t.Context(), `INSERT INTO guild.guild_join_requests
		(id, guild_id, account_id, status, reason, created_at, decided_at, decided_by) VALUES
		($1, $3, $4, 'ACCEPTED', NULL, $7, $8, $6),
		($2, $3, $5, 'REJECTED', '上次拒絕', $7, $8, $4)`,
		accepted, rejected, oldGuild, sourceID, targetID, leaderID, submitted.Add(-time.Hour), submitted.Add(-time.Minute))
	require.NoError(t, err)
	s.clk.Advance(time.Minute)
	token := s.accountMergeToken(t, dc, source, target)
	s.confirmAccountMerge(t, target, token)

	for path, original := range map[string]uuid.UUID{single: singleID, both: bothTargetID} {
		pending := s.pendingGuildPage(t, leader, path, "").Items
		require.Len(t, pending, 1)
		require.Equal(t, targetID, pending[0].AccountID)
		require.Equal(t, original, pending[0].ID)
		require.Equal(t, submitted, pending[0].CreatedAt)
	}
	s.requireGuildCount(t, 2, `SELECT count(*) FROM guild.guild_join_requests
		WHERE guild_id=$3 AND created_at=$7 AND decided_at=$8 AND (
			(id=$1 AND account_id=$4 AND status='ACCEPTED' AND decided_by=$6 AND reason IS NULL)
			OR (id=$2 AND account_id=$5 AND status='REJECTED' AND decided_by=$4 AND reason='上次拒絕'))`,
		accepted, rejected, oldGuild, sourceID, targetID, leaderID, submitted.Add(-time.Hour), submitted.Add(-time.Minute))
	s.requireGuildCount(t, 3, `SELECT count(*) FROM guild.guild_join_requests
		WHERE ((guild_id=$1 AND account_id=$2) OR id IN ($3, $4))
		AND status='CANCELLED' AND decided_by IS NULL AND decided_at IS NOT NULL`,
		strings.TrimPrefix(both, "/guilds/"), sourceID, redundantTargetID, redundantSourceID)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_members WHERE account_id = $1", sourceID)
	s.requireGuildCount(t, 2, "SELECT count(*) FROM guild.guild_members WHERE account_id = $1", targetID)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE type = 'guild.join_request.reviewed'")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM messaging.notifications WHERE type = 'guild.join_request_reviewed'")
	s.membershipRequest(t, leader, http.MethodPatch, single+"/join-requests/"+singleID.String(), `{"action":"accept"}`, http.StatusNoContent)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_members WHERE guild_id = $1 AND account_id = $2", strings.TrimPrefix(single, "/guilds/"), targetID)
}

func TestGuildMembership_ReviewAndNotifications(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GMREV", 100)
	officer := s.member(t, "GMOFF", 100)
	applicant := s.member(t, "GMAPP", 10)
	second := s.member(t, "GMAPP2", 10)
	officerID := s.membershipAccount(t, officer)
	applicantID := s.membershipAccount(t, applicant)
	secondID := s.membershipAccount(t, second)
	path := s.membershipGuild(t, leader, `{"name":"等候區","join_mode":"OPEN","capacity":2}`)
	guildID := strings.TrimPrefix(path, "/guilds/")
	other := s.membershipGuild(t, leader, `{"name":"別的公會","join_mode":"APPROVAL"}`)
	s.joinGuildAs(t, officer, path, "{}", "JOINED")
	s.membershipRequest(t, leader, http.MethodPatch, path, `{"join_mode":"APPROVAL"}`, http.StatusOK)
	for range 2 {
		s.joinGuildAs(t, applicant, path, "{}", "PENDING")
	}
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_join_requests WHERE guild_id = $1 AND account_id = $2 AND status = 'PENDING'", guildID, applicantID)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM platform.outbox_events WHERE type = 'guild.join_request.created' AND room = $1", "guild:"+guildID+":officers")
	s.clk.Advance(time.Second)
	s.joinGuildAs(t, second, path, "{}", "PENDING")
	r := s.membershipRequest(t, applicant, http.MethodGet, path+"/join-requests", "", http.StatusNotFound)
	require.Equal(t, "GUILD_NOT_FOUND", problem(t, r).Code)
	r = s.membershipRequest(t, officer, http.MethodGet, path+"/join-requests", "", http.StatusForbidden)
	require.Equal(t, "GUILD_FORBIDDEN", problem(t, r).Code)
	r = s.membershipRequest(t, officer, http.MethodPatch, path+"/join-requests/"+uuid.NewString(), `{"action":"accept"}`, http.StatusForbidden)
	require.Equal(t, "GUILD_FORBIDDEN", problem(t, r).Code)
	s.membershipRequest(t, leader, http.MethodPatch, path+"/members/"+officerID.String(), `{"role":"OFFICER"}`, http.StatusNoContent)
	firstPage := s.pendingGuildPage(t, officer, path, "?limit=1")
	require.Len(t, firstPage.Items, 1)
	require.Equal(t, secondID, firstPage.Items[0].AccountID)
	require.NotNil(t, firstPage.Next)
	next := s.pendingGuildPage(t, officer, path, "?limit=1&cursor="+*firstPage.Next)
	require.Len(t, next.Items, 1)
	require.Nil(t, next.Next)
	req := next.Items[0]
	require.Equal(t, applicantID, req.AccountID)
	require.Equal(t, "玩家GMAPP", req.DisplayName)
	require.False(t, req.CreatedAt.IsZero())
	review := "/join-requests/" + req.ID.String()
	r = s.membershipRequest(t, leader, http.MethodPatch, other+review, `{"action":"accept"}`, http.StatusNotFound)
	require.Equal(t, "GUILD_JOIN_REQUEST_NOT_FOUND", problem(t, r).Code)
	for _, body := range []string{
		`{"action":"unknown"}`, `{"action":"accept","reason":"說明"}`, `{"action":"reject","reason":"a\u0000b"}`,
		`{"action":"reject","reason":"` + strings.Repeat("字", 501) + `"}`,
	} {
		s.membershipRequest(t, officer, http.MethodPatch, path+review, body, http.StatusBadRequest)
	}
	r = s.membershipRequest(t, officer, http.MethodPatch, path+review, `{"action":"accept"}`, http.StatusConflict)
	require.Equal(t, "GUILD_FULL", problem(t, r).Code)
	s.requireGuildCount(t, 2, "SELECT count(*) FROM guild.guild_join_requests WHERE status = 'PENDING'")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM messaging.notifications")
	s.membershipRequest(t, leader, http.MethodPatch, path, `{"join_mode":"OPEN","capacity":3}`, http.StatusOK)

	// 審核結果與成員、通知及所有即時事件應一起回滾。
	_, err := s.pool.Exec(t.Context(), `ALTER TABLE platform.outbox_events ADD CONSTRAINT test_review_ck CHECK (type <> 'guild.join_request.reviewed')`)
	require.NoError(t, err)
	r = s.membershipRequest(t, officer, http.MethodPatch, path+review, `{"action":"accept"}`, http.StatusInternalServerError)
	require.Equal(t, "SYSTEM_INTERNAL_ERROR", problem(t, r).Code)
	require.NotContains(t, string(r.body), "test_review_ck")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_members WHERE account_id = $1", applicantID)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_join_requests WHERE id = $1 AND status = 'PENDING' AND decided_at IS NULL", req.ID)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM messaging.notifications")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE type = 'notification.created'")
	_, err = s.pool.Exec(t.Context(), "ALTER TABLE platform.outbox_events DROP CONSTRAINT test_review_ck")
	require.NoError(t, err)

	s.membershipRequest(t, officer, http.MethodPatch, path+review, `{"action":"accept"}`, http.StatusNoContent)
	s.membershipRequest(t, officer, http.MethodPatch, path+review, `{"action":"reject"}`, http.StatusNotFound)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_members WHERE guild_id = $1 AND account_id = $2 AND role = 'MEMBER'", guildID, applicantID)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_join_requests WHERE id = $1 AND status = 'ACCEPTED' AND decided_by = $2 AND decided_at IS NOT NULL", req.ID, officerID)
	s.requireGuildCount(t, 1, `SELECT count(*) FROM messaging.notifications WHERE account_id = $1 AND type = 'guild.join_request_reviewed'
		AND data->>'status' = 'ACCEPTED' AND data->>'guild_id' = $2 AND data->>'request_id' = $3`, applicantID, guildID, req.ID.String())
	s.requireGuildCount(t, 1, `SELECT count(*) FROM platform.outbox_events WHERE type = 'guild.join_request.reviewed' AND room = $1
		AND data->>'request_id' = $2 AND data->>'status' = 'ACCEPTED'`, "account:"+applicantID.String(), req.ID.String())
	s.requireGuildCount(t, 1, "SELECT count(*) FROM platform.outbox_events WHERE type = 'notification.created' AND room = $1", "account:"+applicantID.String())
	s.requireGuildCount(t, 1, "SELECT count(*) FROM platform.outbox_events WHERE type = 'guild.member_joined' AND data->>'account_id' = $1 AND room = $2", applicantID.String(), "guild:"+guildID)

	_, err = s.pool.Exec(t.Context(), "INSERT INTO messaging.notification_preferences (account_id, application_status, updated_at) VALUES ($1, false, $2)", secondID, s.clk.Now())
	require.NoError(t, err)
	reason := "<b> " + strings.Repeat("字", 492) + "</b>"
	secondReq := firstPage.Items[0].ID
	s.membershipRequest(t, leader, http.MethodPatch, path+"/join-requests/"+secondReq.String(), `{"action":"reject","reason":`+jsonQuote(reason)+`}`, http.StatusNoContent)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_join_requests WHERE id = $1 AND status = 'REJECTED' AND reason = $2", secondReq, reason)
	s.requireGuildCount(t, 1, `SELECT count(*) FROM messaging.notifications WHERE account_id=$1 AND type='guild.join_request_reviewed'
		AND data->>'status'='REJECTED' AND data->>'reason'=$2 AND data->>'request_id'=$3`, secondID, reason, secondReq.String())
	s.requireGuildCount(t, 1, `SELECT count(*) FROM platform.outbox_events WHERE type='notification.created'
		AND room=$1 AND data->>'type'='guild.join_request_reviewed'`, "account:"+secondID.String())
	s.requireGuildCount(t, 1, `SELECT count(*) FROM platform.outbox_events WHERE room = $1 AND type = 'guild.join_request.reviewed'
		AND data->>'reason' = $2 AND data->>'status' = 'REJECTED'`, "account:"+secondID.String(), reason)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE room IN ('lobby', 'parties:public', 'broadcast')")
	require.Empty(t, s.pendingGuildPage(t, officer, path, "").Items)
}

func TestGuildMembership_CancelsPendingOnJoinAndDisband(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GMCAN", 80)
	one := s.member(t, "GMONE", 60)
	two := s.member(t, "GMTWO", 60)
	path := s.membershipGuild(t, leader, `{"name":"切換","join_mode":"APPROVAL"}`)
	s.joinGuildAs(t, one, path, "{}", "PENDING")
	s.joinGuildAs(t, two, path, "{}", "PENDING")
	s.membershipRequest(t, leader, http.MethodPatch, path, `{"join_mode":"PASSWORD","password":"山"}`, http.StatusOK)
	s.membershipRequest(t, one, http.MethodPost, path+"/join-requests", `{"password":"海"}`, http.StatusForbidden)
	require.Len(t, s.pendingGuildPage(t, leader, path, "").Items, 2)
	s.joinGuildAs(t, one, path, `{"password":"山"}`, "JOINED")
	remaining := s.pendingGuildPage(t, leader, path, "")
	require.Len(t, remaining.Items, 1)
	require.Equal(t, s.membershipAccount(t, two), remaining.Items[0].AccountID)
	s.membershipRequest(t, leader, http.MethodDelete, path, "", http.StatusNoContent)
	s.requireGuildCount(t, 2, "SELECT count(*) FROM guild.guild_join_requests WHERE status = 'CANCELLED' AND decided_at IS NOT NULL AND decided_by IS NULL")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM messaging.notifications")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE type = 'guild.join_request.reviewed'")
}

func TestGuildMembership_DecisionClockBehindRequest(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GCOWNER", 70)
	first, second := s.member(t, "GCFIRST", 80), s.member(t, "GCSECOND", 60)
	path := s.membershipGuild(t, leader, `{"name":"跨主機","join_mode":"APPROVAL"}`)
	s.clk.Advance(time.Minute)
	s.joinGuildAs(t, first, path, "{}", "PENDING")
	req := s.pendingGuildPage(t, leader, path, "").Items[0]
	s.joinGuildAs(t, second, path, "{}", "PENDING")
	s.clk.Advance(-time.Second)
	s.membershipRequest(t, leader, http.MethodPatch, path, `{"join_mode":"PASSWORD","password":"轉制"}`, http.StatusOK)
	s.membershipRequest(t, leader, http.MethodPatch, path+"/join-requests/"+req.ID.String(), `{"action":"accept"}`, http.StatusNoContent)
	s.joinGuildAs(t, second, path, `{"password":"轉制"}`, "JOINED")
	s.requireGuildCount(t, 2, `SELECT count(*) FROM guild.guild_join_requests
		WHERE status IN ('ACCEPTED','CANCELLED') AND decided_at >= created_at`)
	s.requireGuildCount(t, 1, `SELECT count(*) FROM guild.guild_members m JOIN guild.guild_join_requests r USING(guild_id, account_id)
		WHERE r.id=$1 AND r.status='ACCEPTED' AND m.joined_at=r.decided_at`, req.ID)
}

func TestGuildMembership_ConcurrentCapacity(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GMLIM", 20)
	a := s.member(t, "GMLIMA", 20)
	b := s.member(t, "GMLIMB", 20)
	path := s.membershipGuild(t, leader, `{"name":"最後一位","join_mode":"APPROVAL","capacity":2}`)
	var replies [2]result
	testkit.RunConcurrently(2, func(i int) error {
		replies[i], _ = s.send(t, http.MethodPost, path+"/join-requests", randomIP(), a.token, "{}")
		return nil
	})
	for _, reply := range replies {
		require.Equal(t, http.StatusCreated, reply.status)
		require.JSONEq(t, `{"status":"PENDING"}`, string(reply.body))
	}
	s.requireGuildCount(t, 1, "SELECT count(*) FROM platform.outbox_events WHERE type = 'guild.join_request.created'")
	pending := s.pendingGuildPage(t, leader, path, "")
	require.Len(t, pending.Items, 1)
	s.membershipRequest(t, leader, http.MethodPatch, path, `{"join_mode":"OPEN"}`, http.StatusOK)
	testkit.RunConcurrently(2, func(i int) error {
		if i == 0 {
			replies[i], _ = s.send(t, http.MethodPatch, path+"/join-requests/"+pending.Items[0].ID.String(), randomIP(), leader.token, `{"action":"accept"}`)
		} else {
			replies[i], _ = s.send(t, http.MethodPost, path+"/join-requests", randomIP(), b.token, "{}")
		}
		return nil
	})
	require.True(t, replies[0].status == http.StatusNoContent && replies[1].status == http.StatusConflict ||
		replies[0].status == http.StatusConflict && replies[1].status == http.StatusCreated, "%s %s", replies[0].body, replies[1].body)
	for _, reply := range replies {
		if reply.status == http.StatusConflict {
			require.Equal(t, "GUILD_FULL", problem(t, reply).Code)
		}
	}
	s.requireGuildCount(t, 2, "SELECT count(*) FROM guild.guild_members")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM platform.outbox_events WHERE type = 'guild.member_joined'")
}
