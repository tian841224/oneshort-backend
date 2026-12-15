//go:build integration

// 用途：驗證公告與跑馬燈的即時管理權限、重送、並行覆寫及交易內廣播。

package app_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const (
	adminAnnouncements = "/admin/announcements"
	adminPrimary       = "/admin/announcements/primary"
	adminNotice        = "/admin/notice"
)

func (s identityServer) requireModerationEvents(t *testing.T, announcements, notices int) {
	t.Helper()
	var gotAnnouncements, gotNotices, unexpected int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT
		count(*) FILTER (WHERE type='system.announcements.changed'),
		count(*) FILTER (WHERE type='system.notice.updated'),
		count(*) FILTER (WHERE room<>'broadcast' OR data<>'{}'::jsonb
			OR type NOT IN ('system.announcements.changed','system.notice.updated'))
		FROM platform.outbox_events
		WHERE room='broadcast' OR type IN ('system.announcements.changed','system.notice.updated')`).
		Scan(&gotAnnouncements, &gotNotices, &unexpected))
	require.Equal(t, announcements, gotAnnouncements)
	require.Equal(t, notices, gotNotices)
	require.Zero(t, unexpected)
}

// 保留 API 實例快取的管理員身分，模擬漏接另一實例的撤權通知。
func (s identityServer) removeCachedAdminAccess(t *testing.T, actor partyActor, revokeSession bool) {
	t.Helper()
	ctx := t.Context()
	p, err := s.container.Identity.Resolve(ctx, actor.token)
	require.NoError(t, err)
	require.True(t, p.IsAdmin)
	if revokeSession {
		_, err = s.pool.Exec(ctx, "UPDATE identity.sessions SET revoked_at=$2 WHERE id=$1", p.SessionID, s.clk.Now())
	} else {
		_, err = s.pool.Exec(ctx, "UPDATE identity.accounts SET is_admin=false WHERE id=$1", p.AccountID)
	}
	require.NoError(t, err)
	cached, err := s.container.Identity.Resolve(ctx, actor.token)
	require.NoError(t, err)
	require.Equal(t, p, cached)
}

func TestModerationSecurity_AdminRoutesRequireCurrentAccess(t *testing.T) {
	s := newIdentityServer(t)
	admin := s.contentAdmin(t, "MDAUTH01")
	private := s.postAnnouncement(t, admin, `{"content":"管理員草稿","active":false}`)
	s.postAnnouncement(t, admin, `{"content":"原始公告"}`)
	s.membershipRequest(t, admin, http.MethodPut, adminNotice, `{"content":"原始跑馬燈"}`, http.StatusOK)
	item := adminAnnouncements + "/" + private.ID.String()
	demoted, revoked := s.contentAdmin(t, "MDDEMOTE"), s.contentAdmin(t, "MDREVOKE")
	s.removeCachedAdminAccess(t, demoted, false)
	s.removeCachedAdminAccess(t, revoked, true)

	for _, tc := range []struct {
		name   string
		actor  partyActor
		status int
		code   string
	}{
		{"anonymous", partyActor{}, http.StatusUnauthorized, apperr.CodeAccessSessionRequired},
		{"guest", s.guestActor(t), http.StatusForbidden, apperr.CodeAccessAdminRequired},
		{"member", s.member(t, "MDMEM01", 100), http.StatusForbidden, apperr.CodeAccessAdminRequired},
		{"demoted", demoted, http.StatusForbidden, apperr.CodeAccessAdminRequired},
		{"revoked", revoked, http.StatusUnauthorized, apperr.CodeAccessSessionRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, q := range []struct{ method, path, body string }{
				{http.MethodGet, adminAnnouncements, ""},
				{http.MethodGet, adminPrimary, ""},
				{http.MethodGet, adminNotice, ""},
				{http.MethodPost, adminAnnouncements, `{"content":"新增"}`},
				{http.MethodPut, adminPrimary, `{"content":"取代"}`},
				{http.MethodPatch, item, `{"active":true}`},
				{http.MethodDelete, item, ""},
				{http.MethodDelete, adminAnnouncements, ""},
				{http.MethodPut, adminNotice, `{"content":"更新"}`},
				{http.MethodDelete, adminNotice, ""},
			} {
				r := s.membershipRequest(t, tc.actor, q.method, q.path, q.body, tc.status)
				require.Equal(t, tc.code, problem(t, r).Code, "%s %s", q.method, q.path)
				require.NotContains(t, string(r.body), private.Content)
				require.NotContains(t, string(r.body), private.CreatedBy.String())
			}
			s.requireGuildCount(t, 2, "SELECT count(*) FROM moderation.announcements")
			s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.announcements WHERE id=$1 AND NOT active AND content=$2", private.ID, private.Content)
			s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.announcements WHERE active AND content='原始公告'")
			s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.notices WHERE active AND content='原始跑馬燈'")
			s.requireModerationEvents(t, 1, 1)
		})
	}
}

func TestModerationSecurity_ReplayRequiresCurrentAccess(t *testing.T) {
	for _, tc := range []struct {
		name          string
		revokeSession bool
		status        int
		code          string
	}{
		{"demoted", false, http.StatusForbidden, apperr.CodeAccessAdminRequired},
		{"revoked", true, http.StatusUnauthorized, apperr.CodeAccessSessionRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIdentityServer(t)
			admin := s.contentAdmin(t, "MDREPLAY")
			type request struct{ method, path, key, body string }
			var requests []request
			send := func(q request) result {
				t.Helper()
				return sendIdem(t, s, q.method, q.path, admin.token, q.key, q.body)
			}
			write := func(method, path, body string, status int) result {
				t.Helper()
				q := request{method, path, uuid.NewString(), body}
				requests = append(requests, q)
				r := send(q)
				require.Equal(t, status, r.status, "%s %s %s", method, path, r.body)
				require.Empty(t, r.header.Get("Idempotent-Replayed"))
				return r
			}
			created := write(http.MethodPost, adminAnnouncements, `{"content":"機密草稿","active":false}`, http.StatusCreated)
			private := readAdminAnnouncement(t, created)
			path := adminAnnouncements + "/" + private.ID.String()
			write(http.MethodPatch, path, `{"pinned":true}`, http.StatusOK)
			published := write(http.MethodPut, adminPrimary, `{"content":"新公告"}`, http.StatusCreated)
			write(http.MethodDelete, adminAnnouncements+"/"+readAdminAnnouncement(t, published).ID.String(), "", http.StatusNoContent)
			write(http.MethodDelete, adminAnnouncements, "", http.StatusNoContent)
			write(http.MethodPut, adminNotice, `{"content":"新跑馬燈"}`, http.StatusOK)
			write(http.MethodDelete, adminNotice, "", http.StatusNoContent)
			replay := send(requests[0])
			require.Equal(t, created.status, replay.status)
			require.Equal(t, "true", replay.header.Get("Idempotent-Replayed"))
			require.Equal(t, created.body, replay.body)
			s.requireModerationEvents(t, 2, 2)

			s.removeCachedAdminAccess(t, admin, tc.revokeSession)
			for _, q := range requests {
				r := send(q)
				require.Equal(t, tc.status, r.status, "%s %s %s", q.method, q.path, r.body)
				require.Empty(t, r.header.Get("Idempotent-Replayed"))
				require.Equal(t, tc.code, problem(t, r).Code)
				require.NotContains(t, string(r.body), private.Content)
				require.NotContains(t, string(r.body), private.CreatedBy.String())
			}
			s.requireGuildCount(t, len(requests), "SELECT count(*) FROM platform.idempotency_keys WHERE account_id=$1 AND response_status IS NOT NULL", private.CreatedBy)
			s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.announcements")
			s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.notices WHERE active")
			s.requireModerationEvents(t, 2, 2)
		})
	}
}

func TestModerationSecurity_DemotionCommitsBeforeWrite(t *testing.T) {
	s := newIdentityServer(t)
	admin := s.contentAdmin(t, "MDLOCK")
	ctx := t.Context()
	p, err := s.container.Identity.Resolve(ctx, admin.token)
	require.NoError(t, err)
	require.True(t, p.IsAdmin)
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, "UPDATE identity.accounts SET is_admin=false WHERE id=$1 RETURNING pg_backend_pid()", p.AccountID).Scan(&blocker))
	done := make(chan result, 1)
	go func() {
		r, _ := s.send(t, http.MethodPost, adminAnnouncements, randomIP(), admin.token, `{"content":"不得刊登"}`)
		done <- r
	}()
	s.waitForPartyQueryLock(t, blocker, "identity.accounts")
	require.NoError(t, tx.Commit(ctx))
	select {
	case r := <-done:
		require.Equal(t, http.StatusForbidden, r.status, string(r.body))
		require.Equal(t, apperr.CodeAccessAdminRequired, problem(t, r).Code)
	case <-time.After(6 * time.Second):
		t.Fatal("等待公告寫入回應逾時")
	}
	s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.announcements")
	s.requireModerationEvents(t, 0, 0)
}

func TestModerationConcurrent_FirstReplacements(t *testing.T) {
	s := newIdentityServer(t)
	admins := []partyActor{s.contentAdmin(t, "MDFIRST"), s.contentAdmin(t, "MDSECOND")}
	replace := func(path string) []result {
		t.Helper()
		bodies := []string{`{"content":"甲"}`, `{"content":"乙"}`}
		responses := make([]result, len(admins))
		testkit.RunConcurrently(len(admins), func(i int) error {
			responses[i], _ = s.send(t, http.MethodPut, path, randomIP(), admins[i].token, bodies[i])
			return nil
		})
		return responses
	}
	primary := replace(adminPrimary)
	require.ElementsMatch(t, []int{http.StatusCreated, http.StatusOK}, []int{primary[0].status, primary[1].status},
		"%s %s", primary[0].body, primary[1].body)
	created, updated := readAdminAnnouncement(t, primary[0]), readAdminAnnouncement(t, primary[1])
	if primary[1].status == http.StatusCreated {
		created, updated = updated, created
	}
	require.Equal(t, created.ID, updated.ID)
	require.Equal(t, created.CreatedBy, updated.CreatedBy)
	require.ElementsMatch(t, []string{"甲", "乙"}, []string{created.Content, updated.Content})
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.announcements")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.announcements WHERE id=$1 AND content=$2 AND active", created.ID, updated.Content)

	var ids []uuid.UUID
	for i, r := range replace(adminNotice) {
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		var item struct {
			ID uuid.UUID `json:"id"`
		}
		r.decode(t, &item)
		require.NotEqual(t, uuid.Nil, item.ID)
		ids = append(ids, item.ID)
		s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.notices WHERE id=$1 AND created_by=$2", item.ID, s.membershipAccount(t, admins[i]))
	}
	require.NotEqual(t, ids[0], ids[1])
	s.requireGuildCount(t, 2, "SELECT count(*) FROM moderation.notices")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.notices WHERE active")
	s.requireModerationEvents(t, 2, 2)
}

func TestModerationEvents_OnlyVisibleChanges(t *testing.T) {
	s := newIdentityServer(t)
	admin := s.contentAdmin(t, "MDEVENTS")
	draft := s.postAnnouncement(t, admin, `{"content":"草稿","active":false}`)
	item := adminAnnouncements + "/" + draft.ID.String()
	s.requireModerationEvents(t, 0, 0)
	for _, tc := range []struct {
		method, path, body             string
		status, announcements, notices int
	}{
		{http.MethodPatch, item, `{"content":"修改草稿","pinned":true}`, http.StatusOK, 0, 0},
		{http.MethodPatch, item, `{"active":true}`, http.StatusOK, 1, 0},
		{http.MethodPatch, item, `{"active":true,"pinned":true}`, http.StatusOK, 1, 0},
		{http.MethodPatch, item, `{"pinned":false}`, http.StatusOK, 2, 0},
		{http.MethodPut, adminPrimary, `{"content":"修改草稿"}`, http.StatusOK, 2, 0},
		{http.MethodPut, adminPrimary, `{"content":"新內容"}`, http.StatusOK, 3, 0},
		{http.MethodPatch, item, `{"active":false}`, http.StatusOK, 4, 0},
		{http.MethodDelete, item, "", http.StatusNoContent, 4, 0},
		{http.MethodPost, adminAnnouncements, `{"content":"下架中","active":false}`, http.StatusCreated, 4, 0},
		{http.MethodDelete, adminAnnouncements, "", http.StatusNoContent, 4, 0},
		{http.MethodPost, adminAnnouncements, `{"content":"公告甲"}`, http.StatusCreated, 5, 0},
		{http.MethodPost, adminAnnouncements, `{"content":"公告乙"}`, http.StatusCreated, 6, 0},
		{http.MethodDelete, adminAnnouncements, "", http.StatusNoContent, 7, 0},
		{http.MethodDelete, adminAnnouncements, "", http.StatusNoContent, 7, 0},
		{http.MethodPut, adminNotice, `{"content":"跑馬燈"}`, http.StatusOK, 7, 1},
		{http.MethodPut, adminNotice, `{"content":"跑馬燈"}`, http.StatusOK, 7, 2},
		{http.MethodDelete, adminNotice, "", http.StatusNoContent, 7, 3},
		{http.MethodDelete, adminNotice, "", http.StatusNoContent, 7, 3},
	} {
		t.Log(tc.method, tc.path, tc.body)
		s.membershipRequest(t, admin, tc.method, tc.path, tc.body, tc.status)
		s.requireModerationEvents(t, tc.announcements, tc.notices)
	}
}

func TestModerationEvents_OutboxFailureRollsBackWritesAndKeys(t *testing.T) {
	s := newIdentityServer(t)
	admin := s.contentAdmin(t, "MDRLBACK")
	item := s.postAnnouncement(t, admin, `{"content":"原公告"}`)
	s.membershipRequest(t, admin, http.MethodPut, adminNotice, `{"content":"原跑馬燈"}`, http.StatusOK)
	ctx := t.Context()
	_, err := s.pool.Exec(ctx, `ALTER TABLE platform.outbox_events ADD CONSTRAINT reject_moderation_ck
		CHECK (type NOT IN ('system.announcements.changed','system.notice.updated')) NOT VALID`)
	require.NoError(t, err)
	type change struct{ path, key, body string }
	changes := []change{
		{adminPrimary, uuid.NewString(), `{"content":"新公告"}`},
		{adminNotice, uuid.NewString(), `{"content":"新跑馬燈"}`},
	}
	for _, q := range changes {
		r := sendIdem(t, s, http.MethodPut, q.path, admin.token, q.key, q.body)
		require.Equal(t, http.StatusInternalServerError, r.status, string(r.body))
		require.Equal(t, apperr.CodeSystemInternalError, problem(t, r).Code)
		require.NotContains(t, string(r.body), "reject_moderation_ck")
	}
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.announcements WHERE id=$1 AND content=$2 AND active", item.ID, item.Content)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.notices")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.notices WHERE active AND content='原跑馬燈'")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.idempotency_keys WHERE account_id=$1", item.CreatedBy)
	s.requireModerationEvents(t, 1, 1)

	_, err = s.pool.Exec(ctx, "ALTER TABLE platform.outbox_events DROP CONSTRAINT reject_moderation_ck")
	require.NoError(t, err)
	for _, q := range changes {
		r := sendIdem(t, s, http.MethodPut, q.path, admin.token, q.key, q.body)
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		require.Empty(t, r.header.Get("Idempotent-Replayed"))
	}
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.announcements WHERE id=$1 AND content='新公告' AND active", item.ID)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.notices WHERE active AND content='新跑馬燈'")
	s.requireModerationEvents(t, 2, 2)
}
