//go:build integration

// 用途：透過公開 API 驗證問題回報的內容、欄位可見性、處理進度與隱藏狀態。

package app_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/config"
)

func newBugReportServer(t *testing.T) identityServer {
	t.Helper()
	c := newContainer(t)
	h, err := c.HTTPHandlerWithTestRoutes(c.Moderation.BugReportRoutes())
	require.NoError(t, err)
	return startIdentityServer(t, c, h)
}

func TestBugReport_NotMountedByDefault(t *testing.T) {
	c := newContainer(t)
	for _, env := range []config.Env{config.EnvLocal, config.EnvDemo, config.EnvProduction} {
		t.Run(string(env), func(t *testing.T) {
			c.Config.AppEnv = env
			h, _, err := c.HTTPHandler()
			require.NoError(t, err)
			srv := httptest.NewServer(h)
			t.Cleanup(srv.Close)
			for _, route := range []struct{ method, path string }{
				{http.MethodGet, "/bug-reports"},
				{http.MethodPost, "/bug-reports"},
			} {
				t.Run(route.method+route.path, func(t *testing.T) {
					r := do(t, srv, route.method, app.APIPrefix+route.path, origin(frontend))
					require.Equal(t, http.StatusNotFound, r.status, string(r.body))
					require.Equal(t, apperr.CodeRequestNotFound, problem(t, r).Code)
				})
			}
			for _, route := range c.APIRoutes() {
				require.NotContains(t, route.Path, "/bug-reports")
			}
		})
	}
}

func TestBugReport_WritesRequireAllowedOrigin(t *testing.T) {
	s := newBugReportServer(t)
	for _, rt := range s.container.Moderation.BugReportRoutes() {
		if rt.Method == http.MethodGet {
			continue
		}
		path := app.APIPrefix + pathParam.ReplaceAllString(rt.Path, "/"+uuid.NewString())
		for _, header := range []http.Header{nil, origin("https://evil.example")} {
			r := do(t, s.srv, rt.Method, path, header)
			require.Equal(t, http.StatusForbidden, r.status)
			require.Equal(t, apperr.CodeAccessOriginRejected, problem(t, r).Code)
		}
	}
	s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.bug_reports")
}

func reportObject(t *testing.T, r result) map[string]any {
	t.Helper()
	require.Contains(t, r.header.Get("Content-Type"), "application/json")
	var obj map[string]any
	r.decode(t, &obj)
	return obj
}

func (s identityServer) submitReport(t *testing.T, body string) string {
	t.Helper()
	r := s.membershipRequest(t, partyActor{}, http.MethodPost, "/bug-reports", body, http.StatusCreated)
	var row struct {
		ID uuid.UUID
	}
	r.decode(t, &row)
	require.NotEqual(t, uuid.Nil, row.ID)
	return row.ID.String()
}

func TestBugReport_OptionalContact(t *testing.T) {
	s := newBugReportServer(t)
	for name, extra := range map[string]string{
		"omitted": "",
		"null":    `,"contact":null`,
		"blank":   `,"contact":"　 \t\n"`,
	} {
		t.Run(name, func(t *testing.T) {
			id := s.submitReport(t, `{"title":"題","description":"文"`+extra+"}")
			s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.bug_reports WHERE id=$1 AND contact IS NULL", id)
		})
	}
}

func TestBugReport_ValidatesWrites(t *testing.T) {
	s := newBugReportServer(t)
	const malformed = apperr.CodeRequestValidationFailed
	const invalid = "MODERATION_BUG_REPORT_INVALID"
	title, description, contact := strings.Repeat("題", 128), strings.Repeat("文", 2000), strings.Repeat("📬", 128)
	body := fmt.Sprintf(`{"title":%q,"description":%q,"contact":%q}`, title, description, contact)
	id := s.submitReport(t, body)
	for _, tc := range []struct{ name, body, code string }{
		{"missingTitle", `{"description":"文"}`, malformed},
		{"nullDescription", `{"title":"題","description":null}`, malformed},
		{"missingDescription", `{"title":"題"}`, malformed},
		{"blankTitle", `{"title":"　\n","description":"文"}`, invalid},
		{"blankDescription", `{"title":"題","description":" \t"}`, invalid},
		{"longTitle", fmt.Sprintf(`{"title":"%s ","description":"文"}`, title), invalid},
		{"longDescription", fmt.Sprintf(`{"title":"題","description":"%s "}`, description), invalid},
		{"longContact", fmt.Sprintf(`{"title":"題","description":"文","contact":"%s "}`, contact), invalid},
		{"wrongType", `{"title":"題","description":"文","contact":42}`, malformed},
		{"unknown", `{"title":"題","description":"文","status":"OPEN"}`, malformed},
		{"case", `{"Title":"題","description":"文"}`, malformed},
		{"duplicate", `{"title":"題","title":"改","description":"文"}`, malformed},
		{"escapedDuplicate", `{"title":"題","\u0074itle":"改","description":"文"}`, malformed},
		{"invalidUTF8", `{"title":"` + "\xff" + `","description":"文"}`, malformed},
		{"invalidUnicode", `{"title":"題","description":"\ud800"}`, malformed},
		{"trailing", body + "{}", malformed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := s.membershipRequest(t, partyActor{}, http.MethodPost, "/bug-reports", tc.body, http.StatusBadRequest)
			require.Equal(t, tc.code, problem(t, r).Code)
		})
	}
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.bug_reports")
	s.requireGuildCount(t, 1, `SELECT count(*) FROM moderation.bug_reports
		WHERE id=$1 AND title=$2 AND description=$3 AND contact=$4`, id, title, description, contact)
}

func TestBugReport_RejectsInvalidQueries(t *testing.T) {
	s := newBugReportServer(t)
	for _, query := range []string{"limit=0", "limit=101", "cursor=bad", "cursor=e30"} {
		r := s.membershipRequest(t, partyActor{}, http.MethodGet, "/bug-reports?"+query, "", http.StatusBadRequest)
		require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, r).Code, query)
	}
}

func TestBugReport_PublicProgress(t *testing.T) {
	s := newBugReportServer(t)
	const body = `{"title":"  <b>錯誤</b> ","description":" 第一行\n第二行  ","contact":" <我> "}`
	r := s.membershipRequest(t, partyActor{}, http.MethodPost, "/bug-reports", body, http.StatusCreated)
	created := reportObject(t, r)
	idText, ok := created["id"].(string)
	require.True(t, ok)
	id, err := uuid.Parse(idText)
	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, id)
	now := s.clk.Now().UTC().Format(time.RFC3339Nano)
	want := map[string]any{
		"id": idText, "title": "  <b>錯誤</b> ", "description": " 第一行\n第二行  ",
		"status": "OPEN", "developer_reply": nil, "created_at": now, "updated_at": now,
	}
	require.Equal(t, want, created)
	s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.bug_reports WHERE id=$1 AND contact=' <我> ' AND reporter_account_id IS NULL", id)
	for _, tc := range []struct {
		status string
		reply  any
	}{
		{"COMPLETED", " <已修正>\n請重試 "},
		{"OPEN", " <已修正>\n請重試 "},
		{"IN_PROGRESS", nil},
	} {
		t.Run(tc.status, func(t *testing.T) {
			s.clk.Advance(time.Minute)
			s.updateReport(t, idText, "status=$2, developer_reply=$3, updated_at=$4", tc.status, tc.reply, s.clk.Now())
			want["status"], want["developer_reply"] = tc.status, tc.reply
			want["updated_at"] = s.clk.Now().UTC().Format(time.RFC3339Nano)
			r := s.membershipRequest(t, partyActor{}, http.MethodGet, "/bug-reports", "", http.StatusOK)
			require.Equal(t, map[string]any{"items": []any{want}, "next_cursor": nil}, reportObject(t, r))
		})
	}
}

func TestBugReport_Visibility(t *testing.T) {
	s := newBugReportServer(t)
	operator := s.membershipAccount(t, s.member(t, "HIDEBUG", 80))
	id := s.submitReport(t, `{"title":"顯示問題","description":"待確認","contact":"私密"}`)
	s.requireReportPage(t, "/bug-reports", []string{id}, false)
	s.hideReport(t, id, operator)
	s.requireReportPage(t, "/bug-reports", nil, false)
	s.showReport(t, id)
	s.requireReportPage(t, "/bug-reports", []string{id}, false)
}
