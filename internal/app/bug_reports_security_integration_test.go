//go:build integration

// 用途：驗證問題回報的身分、限流、重送與私密欄位。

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

// 已撤銷的 session 等同未登入：回報只能以匿名身分送出，不能掛在原帳號下，也不能重播原帳號的回應。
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
	testkit.RevokeSession(t, s.container.Redis, p)
	for _, k := range []string{key, uuid.NewString(), ""} {
		r := post(k)
		require.Equal(t, http.StatusCreated, r.status, string(r.body))
		require.NotEqual(t, first.body, r.body)
		require.Empty(t, r.header.Get("Idempotent-Replayed"))
		require.NotContains(t, string(r.body), "private@example.org")
	}
	s.requireGuildCount(t, 3, "SELECT count(*) FROM moderation.bug_reports WHERE reporter_account_id IS NULL")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.bug_reports WHERE reporter_account_id=$1", p.AccountID)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM platform.idempotency_keys WHERE account_id=$1", p.AccountID)
}

func TestBugReportSecurity_AccountEndsWhileWaitingForLock(t *testing.T) {
	s := newBugReportServer(t)
	member := s.member(t, "BRENDED", 100)
	account := s.membershipAccount(t, member)

	r := s.endAccountWhileWaiting(t, member, func() result {
		return sendIdem(t, s, http.MethodPost, reportSubmissionPath, member.token, uuid.NewString(), reportSubmission)
	})

	require.Equal(t, http.StatusUnauthorized, r.status, string(r.body))
	require.Equal(t, apperr.CodeAccessSessionRequired, problem(t, r).Code)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.bug_reports")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.idempotency_keys WHERE account_id=$1", account)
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

func TestBugReportSecurity_PrivateFieldsNeverPublic(t *testing.T) {
	s := newBugReportServer(t)
	member := s.member(t, "BRDETAIL", 100)
	reporter := s.membershipAccount(t, member)
	id := s.submitSecurityReport(t, member)
	s.requireGuildCount(t, 1, `SELECT count(*) FROM moderation.bug_reports
		WHERE id=$1 AND reporter_account_id=$2 AND contact='private@example.org'`, id, reporter)
	at := s.clk.Now().UTC().Format(time.RFC3339Nano)
	want := map[string]any{
		"id": id.String(), "title": "無法加入", "description": "按鈕沒有反應",
		"status": "OPEN", "developer_reply": nil, "created_at": at, "updated_at": at,
	}
	for _, actor := range []partyActor{member, s.guestActor(t), {}} {
		public := s.membershipRequest(t, actor, http.MethodGet, reportSubmissionPath, "", http.StatusOK)
		require.Equal(t, map[string]any{"items": []any{want}, "next_cursor": nil}, reportObject(t, public))
	}
}
