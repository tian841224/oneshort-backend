//go:build integration

// 用途：驗證問題回報的身分、限流、重送與管理員權限。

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
	reportSubmission     = `{"title":"無法加入","description":"按鈕沒有反應","contact":"private@example.org"}`
	reportSubmissionPath = "/bug-reports"
)

func TestBugReportSecurity_ReplaySharesIPLimitWithAnonymousGuestAndMember(t *testing.T) {
	s := newBugReportServer(t)
	member, guest := s.member(t, "BRLIMIT", 100), s.guestActor(t)
	key := uuid.NewString()
	first := sendIdem(t, s, http.MethodPost, reportSubmissionPath, member.token, key, reportSubmission)
	require.Equal(t, http.StatusCreated, first.status, string(first.body))
	replay := sendIdem(t, s, http.MethodPost, reportSubmissionPath, member.token, key, reportSubmission)
	require.Equal(t, http.StatusCreated, replay.status, string(replay.body))
	require.Equal(t, "true", replay.header.Get("Idempotent-Replayed"))
	require.JSONEq(t, string(first.body), string(replay.body))

	ip := replay.req.Header.Get("X-Forwarded-For")
	for _, token := range []string{"", guest.token} {
		r, _ := s.send(t, http.MethodPost, reportSubmissionPath, ip, token, reportSubmission)
		require.Equal(t, http.StatusCreated, r.status, string(r.body))
	}
	limited, _ := s.send(t, http.MethodPost, reportSubmissionPath, ip, member.token, reportSubmission)
	require.Equal(t, http.StatusTooManyRequests, limited.status, string(limited.body))
	require.Equal(t, apperr.CodeRequestRateLimited, problem(t, limited).Code)
	require.Equal(t, "20", limited.header.Get("Retry-After"))
	s.requireGuildCount(t, 3, "SELECT count(*) FROM moderation.bug_reports")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.bug_reports WHERE reporter_account_id IS NULL")
	for _, actor := range []partyActor{member, guest} {
		s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.bug_reports WHERE reporter_account_id=$1", s.membershipAccount(t, actor))
	}
	s.clk.Advance(20 * time.Second)
	retry, _ := s.send(t, http.MethodPost, reportSubmissionPath, ip, member.token, reportSubmission)
	require.Equal(t, http.StatusCreated, retry.status, string(retry.body))
	s.requireGuildCount(t, 4, "SELECT count(*) FROM moderation.bug_reports")
}

func TestBugReportSecurity_IdempotencyRequiresSession(t *testing.T) {
	s := newBugReportServer(t)
	key := uuid.NewString()
	for _, actor := range []partyActor{s.guestActor(t), s.member(t, "BRIDEM", 100)} {
		account := s.membershipAccount(t, actor)
		post := func(body string) result {
			t.Helper()
			return sendIdem(t, s, http.MethodPost, reportSubmissionPath, actor.token, key, body)
		}
		first := post(reportSubmission)
		require.Equal(t, http.StatusCreated, first.status, string(first.body))
		require.Empty(t, first.header.Get("Idempotent-Replayed"))
		require.NotContains(t, string(first.body), "private@example.org")
		require.NotContains(t, string(first.body), account.String())
		again := post(reportSubmission)
		require.Equal(t, http.StatusCreated, again.status, string(again.body))
		require.Equal(t, "true", again.header.Get("Idempotent-Replayed"))
		require.Equal(t, first.body, again.body)
		conflict := post(`{"title":"無法加入","description":"按鈕沒有反應","contact":"other@example.org"}`)
		require.Equal(t, http.StatusConflict, conflict.status, string(conflict.body))
		require.Equal(t, apperr.CodeIdempotencyKeyMismatch, problem(t, conflict).Code)
		s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.bug_reports WHERE reporter_account_id=$1 AND contact='private@example.org'", account)
	}
	for _, k := range []string{key, key, "invalid"} {
		r := sendIdem(t, s, http.MethodPost, reportSubmissionPath, "", k, reportSubmission)
		require.Equal(t, http.StatusCreated, r.status, string(r.body))
		require.Empty(t, r.header.Get("Idempotent-Replayed"))
	}
	s.requireGuildCount(t, 3, "SELECT count(*) FROM moderation.bug_reports WHERE reporter_account_id IS NULL")
	s.requireGuildCount(t, 5, "SELECT count(*) FROM moderation.bug_reports")
}

func TestBugReportSecurity_ConcurrentSubmissionsWithSameKey(t *testing.T) {
	s := newBugReportServer(t)
	for name, actor := range map[string]partyActor{"guest": s.guestActor(t), "member": s.member(t, "BRMULTI", 100)} {
		t.Run(name, func(t *testing.T) {
			account := s.membershipAccount(t, actor)
			key := uuid.NewString()
			submit := func() result {
				return sendIdem(t, s, http.MethodPost, reportSubmissionPath, actor.token, key, reportSubmission)
			}
			// 各自使用不同 IP，讓所有請求都能通過限流並競爭同一個帳號與鍵。
			var replies [8]result
			testkit.RunConcurrently(len(replies), func(i int) error {
				replies[i] = submit()
				return nil
			})
			final := submit()
			require.Equal(t, http.StatusCreated, final.status, string(final.body))
			require.Equal(t, "true", final.header.Get("Idempotent-Replayed"))
			created := 0
			for _, r := range replies {
				switch r.status {
				case http.StatusConflict:
					require.Equal(t, apperr.CodeRequestInProgress, problem(t, r).Code)
				case http.StatusCreated:
					require.Equal(t, final.body, r.body)
					if replay := r.header.Get("Idempotent-Replayed"); replay == "" {
						created++
					} else {
						require.Equal(t, "true", replay)
					}
				default:
					t.Fatalf("非預期回應 %d %s", r.status, r.body)
				}
			}
			require.Equal(t, 1, created)
			s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.bug_reports WHERE reporter_account_id=$1", account)
			s.requireGuildCount(t, 1, `SELECT count(*) FROM platform.idempotency_keys
				WHERE account_id=$1 AND idempotency_key=$2 AND response_status=201 AND response_body=$3`, account, key, final.body)
		})
	}
}

func TestBugReportSecurity_RejectForgedReporter(t *testing.T) {
	s := newBugReportServer(t)
	victim := s.membershipAccount(t, s.member(t, "BRVICTIM", 100))
	for _, token := range []string{"", s.guest(t), s.member(t, "BRFAKE", 100).token} {
		for _, key := range []string{"account_id", "reporter_account_id"} {
			body := `{"title":"無法加入","description":"沒有反應","` + key + `":"` + victim.String() + `"}`
			r, _ := s.send(t, http.MethodPost, reportSubmissionPath, randomIP(), token, body)
			require.Equal(t, http.StatusBadRequest, r.status, string(r.body))
			require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, r).Code)
			require.NotContains(t, string(r.body), victim.String())
		}
	}
	s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.bug_reports")
}

func TestBugReportSecurity_RevokedSessionCannotSubmitOrReplay(t *testing.T) {
	s := newBugReportServer(t)
	member := s.member(t, "BRREVOKE", 100)
	key := uuid.NewString()
	post := func(k string) result {
		t.Helper()
		return sendIdem(t, s, http.MethodPost, reportSubmissionPath, member.token, k, reportSubmission)
	}
	first := post(key)
	require.Equal(t, http.StatusCreated, first.status, string(first.body))
	ctx := t.Context()
	p, err := s.container.Identity.Resolve(ctx, member.token)
	require.NoError(t, err)
	_, err = s.pool.Exec(ctx, "UPDATE identity.sessions SET revoked_at=$2 WHERE id=$1", p.SessionID, s.clk.Now())
	require.NoError(t, err)
	for _, k := range []string{key, uuid.NewString(), ""} {
		cached, err := s.container.Identity.Resolve(ctx, member.token)
		require.NoError(t, err)
		require.Equal(t, p, cached)
		r := post(k)
		require.Equal(t, http.StatusUnauthorized, r.status, string(r.body))
		require.Equal(t, apperr.CodeAccessSessionRequired, problem(t, r).Code)
		require.Empty(t, r.header.Get("Idempotent-Replayed"))
		require.NotContains(t, string(r.body), "private@example.org")
	}
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.bug_reports")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.bug_reports WHERE reporter_account_id=$1", p.AccountID)
}

func (s identityServer) submitSecurityReport(t *testing.T, actor partyActor) uuid.UUID {
	t.Helper()
	r := s.membershipRequest(t, actor, http.MethodPost, reportSubmissionPath, reportSubmission, http.StatusCreated)
	var report struct {
		ID uuid.UUID `json:"id"`
	}
	r.decode(t, &report)
	require.NotEqual(t, uuid.Nil, report.ID)
	return report.ID
}

func TestBugReportSecurity_AdminAccessRequiresCurrentSessionAndRole(t *testing.T) {
	s := newBugReportServer(t)
	member := s.member(t, "BRMEMBER", 100)
	reporter := s.membershipAccount(t, member)
	id := s.submitSecurityReport(t, member)
	path := "/admin/bug-reports/" + id.String()
	demoted, revoked := s.contentAdmin(t, "BRDEMOTE"), s.contentAdmin(t, "BRADMIN")
	const edit = `{"status":"IN_PROGRESS"}`
	key := uuid.NewString()
	for _, admin := range []partyActor{demoted, revoked} {
		first := sendIdem(t, s, http.MethodPatch, path, admin.token, key, edit)
		require.Equal(t, http.StatusOK, first.status, string(first.body))
		require.NotContains(t, string(first.body), "private@example.org")
		require.NotContains(t, string(first.body), reporter.String())
		replay := sendIdem(t, s, http.MethodPatch, path, admin.token, key, edit)
		require.Equal(t, http.StatusOK, replay.status, string(replay.body))
		require.Equal(t, "true", replay.header.Get("Idempotent-Replayed"))
		require.Equal(t, first.body, replay.body)
	}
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
		{"reporter", member, http.StatusForbidden, apperr.CodeAccessAdminRequired},
		{"demoted", demoted, http.StatusForbidden, apperr.CodeAccessAdminRequired},
		{"revoked", revoked, http.StatusUnauthorized, apperr.CodeAccessSessionRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, r := range []result{
				s.membershipRequest(t, tc.actor, http.MethodGet, "/admin/bug-reports", "", tc.status),
				s.membershipRequest(t, tc.actor, http.MethodGet, path, "", tc.status),
				s.membershipRequest(t, tc.actor, http.MethodPatch, path, `{"status":"COMPLETED","developer_reply":"不應寫入"}`, tc.status),
				sendIdem(t, s, http.MethodPatch, path, tc.actor.token, key, edit),
			} {
				require.Equal(t, tc.status, r.status, string(r.body))
				require.Equal(t, tc.code, problem(t, r).Code)
				require.Empty(t, r.header.Get("Idempotent-Replayed"))
				require.NotContains(t, string(r.body), "private@example.org")
				require.NotContains(t, string(r.body), reporter.String())
			}
			s.requireGuildCount(t, 1, `SELECT count(*) FROM moderation.bug_reports
				WHERE id=$1 AND status='IN_PROGRESS' AND developer_reply IS NULL AND contact='private@example.org' AND reporter_account_id=$2`, id, reporter)
		})
	}
}

func TestBugReportSecurity_PrivateFieldsOnlyOnAdminReads(t *testing.T) {
	s := newBugReportServer(t)
	member, admin := s.member(t, "BRDETAIL", 100), s.contentAdmin(t, "BRVIEW")
	reporter := s.membershipAccount(t, member)
	id := s.submitSecurityReport(t, member)
	path := "/admin/bug-reports/" + id.String()
	detail := reportObject(t, s.membershipRequest(t, admin, http.MethodGet, path, "", http.StatusOK))
	require.Equal(t, reporter.String(), detail["reporter_account_id"])
	require.Equal(t, "private@example.org", detail["contact"])
	history := s.membershipRequest(t, admin, http.MethodGet, "/admin/bug-reports", "", http.StatusOK)
	require.Equal(t, map[string]any{"items": []any{detail}, "next_cursor": nil}, reportObject(t, history))
	delete(detail, "contact")
	delete(detail, "reporter_account_id")
	requirePublicReportMetadata(t, detail)
	for _, actor := range []partyActor{member, admin, {}} {
		public := s.membershipRequest(t, actor, http.MethodGet, reportSubmissionPath, "", http.StatusOK)
		require.Equal(t, map[string]any{"items": []any{detail}, "next_cursor": nil}, reportObject(t, public))
	}

	key := uuid.NewString()
	invalid := sendIdem(t, s, http.MethodPatch, path, admin.token, key, `{"status":"COMPLETED","developer_reply":" "}`)
	require.Equal(t, http.StatusBadRequest, invalid.status, string(invalid.body))
	require.Equal(t, "MODERATION_BUG_REPORT_INVALID", problem(t, invalid).Code)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.idempotency_keys WHERE idempotency_key=$1", key)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.bug_reports WHERE id=$1 AND status='OPEN' AND developer_reply IS NULL", id)
	retry := sendIdem(t, s, http.MethodPatch, path, admin.token, key, `{"status":"COMPLETED"}`)
	require.Equal(t, http.StatusOK, retry.status, string(retry.body))
	require.Empty(t, retry.header.Get("Idempotent-Replayed"))
	require.Equal(t, "COMPLETED", reportObject(t, retry)["status"])
	var saved []byte
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT response_body FROM platform.idempotency_keys
		WHERE account_id=$1 AND idempotency_key=$2`, s.membershipAccount(t, admin), key).Scan(&saved))
	require.Equal(t, retry.body, saved)
	require.NotContains(t, string(saved), "private@example.org")
	require.NotContains(t, string(saved), reporter.String())
}

func TestBugReportSecurity_ConcurrentPatchesPreserveBothChanges(t *testing.T) {
	s := newBugReportServer(t)
	id := s.submitSecurityReport(t, partyActor{})
	path := "/admin/bug-reports/" + id.String()
	admins := []partyActor{s.contentAdmin(t, "BRSTATUS"), s.contentAdmin(t, "BRREPLY")}
	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var locked uuid.UUID
	require.NoError(t, tx.QueryRow(ctx, "SELECT id FROM moderation.bug_reports WHERE id=$1 FOR UPDATE", id).Scan(&locked))
	done := make(chan result, 2)
	for i, body := range []string{`{"status":"COMPLETED"}`, `{"developer_reply":"已修正"}`} {
		go func() {
			r, _ := s.send(t, http.MethodPatch, path, randomIP(), admins[i].token, body)
			done <- r
		}()
	}
	require.Eventually(t, func() bool {
		var waiting int
		err := s.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%moderation.bug_reports%'`).Scan(&waiting)
		return err == nil && waiting == 2
	}, 3*time.Second, 20*time.Millisecond)
	require.NoError(t, tx.Commit(ctx))
	for range admins {
		select {
		case r := <-done:
			require.Equal(t, http.StatusOK, r.status, string(r.body))
		case <-time.After(6 * time.Second):
			t.Fatal("等待管理員更新回報逾時")
		}
	}
	s.requireGuildCount(t, 1, `SELECT count(*) FROM moderation.bug_reports WHERE id=$1 AND status='COMPLETED' AND developer_reply='已修正'`, id)
}
