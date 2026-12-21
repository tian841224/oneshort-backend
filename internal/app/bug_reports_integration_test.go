//go:build integration

// 用途：透過公開與管理端 API 驗證問題回報的內容、欄位可見性與回覆更新。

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
			detail := "/admin/bug-reports/" + uuid.NewString()
			for _, route := range []struct{ method, path string }{
				{http.MethodGet, "/bug-reports"},
				{http.MethodPost, "/bug-reports"},
				{http.MethodGet, "/admin/bug-reports"},
				{http.MethodGet, detail},
				{http.MethodPatch, detail},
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
	admin := s.contentAdmin(t, "BUGNULL")
	for name, extra := range map[string]string{
		"omitted": "",
		"null":    `,"contact":null`,
		"blank":   `,"contact":"　 \t\n"`,
	} {
		t.Run(name, func(t *testing.T) {
			id := s.submitReport(t, `{"title":"題","description":"文"`+extra+"}")
			r := s.membershipRequest(t, admin, http.MethodGet, "/admin/bug-reports/"+id, "", http.StatusOK)
			obj := reportObject(t, r)
			require.Contains(t, obj, "contact")
			require.Nil(t, obj["contact"])
		})
	}
}

func TestBugReport_ValidatesWrites(t *testing.T) {
	s := newBugReportServer(t)
	admin := s.contentAdmin(t, "BUGSIZE")
	const malformed = apperr.CodeRequestValidationFailed
	const invalid = "MODERATION_BUG_REPORT_INVALID"
	title, description := strings.Repeat("題", 128), strings.Repeat("文", 2000)
	contact, reply := strings.Repeat("📬", 128), strings.Repeat("回", 2000)
	body := fmt.Sprintf(`{"title":%q,"description":%q,"contact":%q}`, title, description, contact)
	id := s.submitReport(t, body)
	path := "/admin/bug-reports/" + id
	s.membershipRequest(t, admin, http.MethodPatch, path, fmt.Sprintf(`{"developer_reply":%q}`, reply), http.StatusOK)
	r := s.membershipRequest(t, admin, http.MethodGet, path, "", http.StatusOK)
	before := reportObject(t, r)
	require.Equal(t, title, before["title"])
	require.Equal(t, description, before["description"])
	require.Equal(t, contact, before["contact"])
	require.Equal(t, reply, before["developer_reply"])
	s.clk.Advance(time.Minute)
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
		{"invalidUnicode", `{"title":"題","description":"\ud800"}`, malformed},
		{"trailing", body + "{}", malformed},
	} {
		t.Run("create/"+tc.name, func(t *testing.T) {
			r := s.membershipRequest(t, partyActor{}, http.MethodPost, "/bug-reports", tc.body, http.StatusBadRequest)
			require.Equal(t, tc.code, problem(t, r).Code)
		})
	}
	for _, tc := range []struct{ name, body, code string }{
		{"empty", `{}`, invalid},
		{"nullStatus", `{"status":null,"developer_reply":"新"}`, invalid},
		{"unknownStatus", `{"status":"CLOSED","developer_reply":null}`, invalid},
		{"lowercase", `{"status":"open"}`, invalid},
		{"blankReply", `{"developer_reply":"　\t\n","status":"COMPLETED"}`, invalid},
		{"longReply", fmt.Sprintf(`{"developer_reply":"%s "}`, reply), invalid},
		{"wrongType", `{"developer_reply":false}`, malformed},
		{"unknown", `{"status":"COMPLETED","contact":"他人"}`, malformed},
		{"duplicate", `{"status":"OPEN","\u0073tatus":"COMPLETED"}`, malformed},
		{"case", `{"Status":"COMPLETED"}`, malformed},
		{"trailing", `{"developer_reply":null} {}`, malformed},
	} {
		t.Run("patch/"+tc.name, func(t *testing.T) {
			r := s.membershipRequest(t, admin, http.MethodPatch, path, tc.body, http.StatusBadRequest)
			require.Equal(t, tc.code, problem(t, r).Code)
		})
	}
	r = s.membershipRequest(t, admin, http.MethodGet, "/admin/bug-reports", "", http.StatusOK)
	require.Equal(t, map[string]any{"items": []any{before}, "next_cursor": nil}, reportObject(t, r))
}

func TestBugReport_RejectsInvalidQueriesAndMissingReports(t *testing.T) {
	s := newBugReportServer(t)
	admin := s.contentAdmin(t, "BUGREAD")
	const list = "/admin/bug-reports"
	for _, tc := range []struct {
		actor      partyActor
		path, code string
	}{
		{partyActor{}, "/bug-reports?limit=0", apperr.CodeRequestValidationFailed},
		{partyActor{}, "/bug-reports?cursor=e30", apperr.CodeRequestValidationFailed},
		{admin, list + "?limit=101", apperr.CodeRequestValidationFailed},
		{admin, list + "?cursor=bad", apperr.CodeRequestValidationFailed},
		{admin, list + "?status=CLOSED", "MODERATION_BUG_REPORT_INVALID"},
		{admin, list + "/bad", apperr.CodeRequestValidationFailed},
	} {
		t.Run(tc.path, func(t *testing.T) {
			r := s.membershipRequest(t, tc.actor, http.MethodGet, tc.path, "", http.StatusBadRequest)
			require.Equal(t, tc.code, problem(t, r).Code)
		})
	}
	path := list + "/" + uuid.NewString()
	for name, body := range map[string]string{
		"invalidStatus":     `{"status":"CLOSED"}`,
		"invalidVisibility": `{"visibility":"DELETED"}`,
		"nullVisibility":    `{"visibility":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := s.membershipRequest(t, admin, http.MethodPatch, path, body, http.StatusBadRequest)
			require.Equal(t, "MODERATION_BUG_REPORT_INVALID", problem(t, r).Code)
		})
	}
	for method, body := range map[string]string{http.MethodGet: "", http.MethodPatch: `{"status":"COMPLETED"}`} {
		t.Run(method, func(t *testing.T) {
			r := s.membershipRequest(t, admin, method, path, body, http.StatusNotFound)
			require.Equal(t, "MODERATION_BUG_REPORT_NOT_FOUND", problem(t, r).Code)
		})
	}
}

func TestBugReport_Lifecycle(t *testing.T) {
	s := newBugReportServer(t)
	admin := s.contentAdmin(t, "BUGEDIT")
	const body = `{"title":"  <b>錯誤</b> ","description":" 第一行\n第二行  ","contact":" <我> "}`
	r := s.membershipRequest(t, partyActor{}, http.MethodPost, "/bug-reports", body, http.StatusCreated)
	created := reportObject(t, r)
	idText, ok := created["id"].(string)
	require.True(t, ok)
	id, err := uuid.Parse(idText)
	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, id)
	path := "/admin/bug-reports/" + id.String()
	now := s.clk.Now().UTC().Format(time.RFC3339Nano)
	want := map[string]any{
		"id": id.String(), "title": "  <b>錯誤</b> ", "description": " 第一行\n第二行  ",
		"status": "OPEN", "developer_reply": nil, "created_at": now, "updated_at": now,
	}
	require.Equal(t, want, created)
	for _, tc := range []struct {
		name, patch, status string
		reply               any
		changed             bool
	}{
		{"直接完成", `{"status":"COMPLETED","developer_reply":" <已修正>\n請重試 "}`, "COMPLETED", " <已修正>\n請重試 ", true},
		{"重開保留回覆", `{"status":"OPEN"}`, "OPEN", " <已修正>\n請重試 ", true},
		{"處理中", `{"status":"IN_PROGRESS"}`, "IN_PROGRESS", " <已修正>\n請重試 ", true},
		{"重送相同內容", `{"status":"IN_PROGRESS","developer_reply":" <已修正>\n請重試 "}`, "IN_PROGRESS", " <已修正>\n請重試 ", false},
		{"清除回覆", `{"developer_reply":null}`, "IN_PROGRESS", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.clk.Advance(time.Minute)
			want["status"], want["developer_reply"] = tc.status, tc.reply
			if tc.changed {
				want["updated_at"] = s.clk.Now().UTC().Format(time.RFC3339Nano)
			}
			r := s.membershipRequest(t, admin, http.MethodPatch, path, tc.patch, http.StatusOK)
			require.Equal(t, want, reportObject(t, r))
			r = s.membershipRequest(t, partyActor{}, http.MethodGet, "/bug-reports", "", http.StatusOK)
			require.Equal(t, map[string]any{"items": []any{want}, "next_cursor": nil}, reportObject(t, r))
			r = s.membershipRequest(t, admin, http.MethodGet, path, "", http.StatusOK)
			detail := reportObject(t, r)
			require.Equal(t, " <我> ", detail["contact"])
			require.Contains(t, detail, "reporter_account_id")
			require.Nil(t, detail["reporter_account_id"])
			delete(detail, "contact")
			delete(detail, "reporter_account_id")
			requirePublicReportMetadata(t, detail)
			require.Equal(t, want, detail)
		})
	}

	// 回撥到建立和最近一次更新之間，單靠 updated_at 不早於建立時間的約束無法防止時間倒退。
	s.clk.Advance(-30 * time.Second)
	want["developer_reply"] = "重新確認中"
	r = s.membershipRequest(t, admin, http.MethodPatch, path, `{"developer_reply":"重新確認中"}`, http.StatusOK)
	require.Equal(t, want, reportObject(t, r))
	r = s.membershipRequest(t, partyActor{}, http.MethodGet, "/bug-reports", "", http.StatusOK)
	require.Equal(t, map[string]any{"items": []any{want}, "next_cursor": nil}, reportObject(t, r))
}

func requirePublicReportMetadata(t *testing.T, admin map[string]any) {
	t.Helper()
	require.Equal(t, "PUBLIC", admin["visibility"])
	delete(admin, "visibility")
	for _, field := range []string{"hidden_at", "hidden_by", "hidden_reason"} {
		require.Contains(t, admin, field)
		require.Nil(t, admin[field])
		delete(admin, field)
	}
}

func TestBugReport_Visibility(t *testing.T) {
	s := newBugReportServer(t)
	admin := s.contentAdmin(t, "HIDEBUG")
	other := s.contentAdmin(t, "EDITBUG")
	adminID, otherID := s.membershipAccount(t, admin), s.membershipAccount(t, other)
	member := s.member(t, "HIDEREAD", 60)
	id := s.submitReport(t, `{"title":"顯示問題","description":"待確認","contact":"私密"}`)
	path := "/admin/bug-reports/" + id
	read := func() map[string]any {
		return reportObject(t, s.membershipRequest(t, admin, http.MethodGet, path, "", http.StatusOK))
	}
	const countLog = "SELECT count(*) FROM moderation.bug_report_visibility_log WHERE report_id=$1"
	checkHidden := func(actor uuid.UUID, reason any, count int) map[string]any {
		t.Helper()
		now := s.clk.Now().UTC()
		detail := read()
		require.Equal(t, "HIDDEN", detail["visibility"])
		require.Contains(t, detail, "hidden_reason")
		require.Equal(t, reason, detail["hidden_reason"])
		require.Equal(t, actor.String(), detail["hidden_by"])
		require.Equal(t, now.Format(time.RFC3339Nano), detail["hidden_at"])
		require.Equal(t, now.Format(time.RFC3339Nano), detail["updated_at"])
		s.requireGuildCount(t, count, countLog, id)
		s.requireGuildCount(t, 1, countLog+`
			AND visibility='HIDDEN' AND actor_id=$2 AND reason IS NOT DISTINCT FROM $3 AND changed_at=$4`, id, actor, reason, now)
		return detail
	}
	const hide = `{"visibility":"HIDDEN","hidden_reason":"  涉及個資  ","status":"IN_PROGRESS"}`
	s.membershipRequest(t, member, http.MethodPatch, path, hide, http.StatusForbidden)
	for _, body := range []string{
		`{"visibility":null}`,
		`{"visibility":"DELETED"}`,
		`{"hidden_reason":"缺少操作"}`,
		`{"visibility":"PUBLIC","hidden_reason":"無效"}`,
		`{"visibility":"HIDDEN","hidden_reason":" "}`,
		fmt.Sprintf(`{"visibility":"HIDDEN","hidden_reason":%q}`, strings.Repeat("字", 501)),
	} {
		s.membershipRequest(t, admin, http.MethodPatch, path, body, http.StatusBadRequest)
	}
	s.requireReportPage(t, partyActor{}, "/bug-reports", []string{id}, false)
	first := s.membershipRequest(t, admin, http.MethodPatch, path, hide, http.StatusOK)
	require.NotContains(t, string(first.body), "涉及個資")
	hidden := checkHidden(adminID, "  涉及個資  ", 1)
	require.Equal(t, "IN_PROGRESS", hidden["status"])
	s.clk.Advance(time.Minute)
	s.membershipRequest(t, admin, http.MethodPatch, path, hide, http.StatusOK)
	require.Equal(t, hidden, read())
	s.requireGuildCount(t, 1, countLog, id)

	s.clk.Advance(time.Minute)
	reason := strings.Repeat("字", 500)
	edit := fmt.Sprintf(`{"visibility":"HIDDEN","hidden_reason":%q}`, reason)
	s.membershipRequest(t, other, http.MethodPatch, path, edit, http.StatusOK)
	edited := checkHidden(otherID, reason, 2)
	s.clk.Advance(time.Minute)
	s.membershipRequest(t, admin, http.MethodPatch, path, `{"visibility":"HIDDEN"}`, http.StatusOK)
	require.Equal(t, edited, read())
	s.requireGuildCount(t, 2, countLog, id)
	s.clk.Advance(time.Minute)
	s.membershipRequest(t, other, http.MethodPatch, path, `{"visibility":"HIDDEN","hidden_reason":null}`, http.StatusOK)
	checkHidden(otherID, nil, 3)

	s.clk.Advance(time.Minute)
	s.membershipRequest(t, admin, http.MethodPatch, path, `{"status":"COMPLETED","developer_reply":"已處理"}`, http.StatusOK)
	require.Equal(t, "HIDDEN", read()["visibility"])
	s.requireGuildCount(t, 3, countLog, id)
	s.requireReportPage(t, partyActor{}, "/bug-reports", nil, false)
	s.clk.Advance(time.Minute)
	s.membershipRequest(t, admin, http.MethodPatch, path, `{"visibility":"PUBLIC"}`, http.StatusOK)
	visible := read()
	requirePublicReportMetadata(t, visible)
	require.Equal(t, "COMPLETED", visible["status"])
	require.Equal(t, "已處理", visible["developer_reply"])
	s.requireReportPage(t, partyActor{}, "/bug-reports", []string{id}, false)
	s.requireGuildCount(t, 4, countLog, id)
	s.requireGuildCount(t, 1, countLog+` AND visibility='HIDDEN' AND reason='  涉及個資  ' AND actor_id=$2`, id, adminID)
	s.requireGuildCount(t, 1, countLog+` AND visibility='PUBLIC' AND reason IS NULL AND actor_id=$2 AND changed_at=$3`, id, adminID, s.clk.Now())
}
