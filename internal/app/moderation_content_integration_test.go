//go:build integration

// 用途：從公開與管理端路由驗證系統公告、置頂排序、分頁與跑馬燈的可見資料。

package app_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

func (s identityServer) contentAdmin(t *testing.T, label string) partyActor {
	t.Helper()
	m := identity.New(identity.Deps{
		Pool: s.pool, Tx: s.container.Tx, Clock: s.clk, Logger: s.container.Logger,
		PINPepper: testPINPepper, AllowDevSessions: true,
	})
	admin := true
	res, err := m.CreateDevSession(t.Context(), principal.Principal{}, identity.CreateDevSessionInput{
		AccountName: label, IsAdmin: &admin,
	})
	require.NoError(t, err)
	require.True(t, res.IsAdmin)
	return partyActor{token: res.Token, characterID: res.Character.ID}
}

func TestModerationContent_Empty(t *testing.T) {
	s := newIdentityServer(t)
	admin := s.contentAdmin(t, "MDEMPTY")
	for _, tc := range []struct {
		actor partyActor
		path  string
		code  string
	}{
		{partyActor{}, "/announcements", ""},
		{admin, "/admin/announcements", ""},
		{partyActor{}, "/announcements/latest", "MODERATION_ANNOUNCEMENT_NOT_FOUND"},
		{admin, "/admin/announcements/primary", "MODERATION_ANNOUNCEMENT_NOT_FOUND"},
		{partyActor{}, "/notice", "MODERATION_NOTICE_NOT_FOUND"},
		{admin, "/admin/notice", "MODERATION_NOTICE_NOT_FOUND"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			if tc.code != "" {
				r := s.membershipRequest(t, tc.actor, http.MethodGet, tc.path, "", http.StatusNotFound)
				require.Equal(t, tc.code, problem(t, r).Code)
				return
			}
			r := s.membershipRequest(t, tc.actor, http.MethodGet, tc.path, "", http.StatusOK)
			require.Contains(t, r.header.Get("Content-Type"), "application/json")
			require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(r.body))
		})
	}
	s.membershipRequest(t, admin, http.MethodDelete, "/admin/announcements", "", http.StatusNoContent)
	s.membershipRequest(t, admin, http.MethodDelete, "/admin/notice", "", http.StatusNoContent)
}

type systemAnnouncement struct {
	ID        uuid.UUID `json:"id"`
	Content   string    `json:"content"`
	Pinned    bool      `json:"pinned"`
	Active    bool      `json:"active"`
	CreatedBy uuid.UUID `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

func readAdminAnnouncement(t *testing.T, r result) systemAnnouncement {
	t.Helper()
	var item systemAnnouncement
	r.decode(t, &item)
	require.NotEqual(t, uuid.Nil, item.ID)
	require.NotEqual(t, uuid.Nil, item.CreatedBy)
	require.False(t, item.CreatedAt.IsZero())
	return item
}

func (s identityServer) postAnnouncement(t *testing.T, admin partyActor, body string) systemAnnouncement {
	t.Helper()
	r := s.membershipRequest(t, admin, http.MethodPost, "/admin/announcements", body, http.StatusCreated)
	return readAdminAnnouncement(t, r)
}

func TestModerationContent_AnnouncementLifecycle(t *testing.T) {
	s := newIdentityServer(t)
	author, editor := s.contentAdmin(t, "MDAUTH"), s.contentAdmin(t, "MDEDIT")
	const primary = "/admin/announcements/primary"
	item := s.postAnnouncement(t, author, `{"content":"  **提醒**\n    <b>保留 Markdown</b>  "}`)
	require.Equal(t, systemAnnouncement{
		ID: item.ID, Content: "  **提醒**\n    <b>保留 Markdown</b>  ", Active: true,
		CreatedBy: s.membershipAccount(t, author), CreatedAt: s.clk.Now().UTC(),
	}, item)
	path := "/admin/announcements/" + item.ID.String()
	s.clk.Advance(time.Minute)
	r := s.membershipRequest(t, editor, http.MethodPatch, path, `{"pinned":true}`, http.StatusOK)
	item.Pinned = true
	require.Equal(t, item, readAdminAnnouncement(t, r))
	s.clk.Advance(time.Minute)
	r = s.membershipRequest(t, editor, http.MethodPut, primary, `{"content":"  新內容  "}`, http.StatusOK)
	item.Content = "  新內容  "
	require.Equal(t, item, readAdminAnnouncement(t, r))
	r = s.membershipRequest(t, editor, http.MethodGet, primary, "", http.StatusOK)
	require.Equal(t, item, readAdminAnnouncement(t, r))
	r = s.membershipRequest(t, partyActor{}, http.MethodGet, "/announcements/latest", "", http.StatusOK)
	require.JSONEq(t, fmt.Sprintf(`{"id":%q,"content":"  新內容  ","pinned":true,"created_at":%q}`,
		item.ID, item.CreatedAt.Format(time.RFC3339Nano)), string(r.body))

	r = s.membershipRequest(t, editor, http.MethodPatch, path, `{"content":"已下架","pinned":false,"active":false}`, http.StatusOK)
	item.Content, item.Pinned, item.Active = "已下架", false, false
	require.Equal(t, item, readAdminAnnouncement(t, r))
	r = s.membershipRequest(t, partyActor{}, http.MethodGet, "/announcements", "", http.StatusOK)
	require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(r.body))
	s.membershipRequest(t, editor, http.MethodGet, primary, "", http.StatusNotFound)
	s.membershipRequest(t, partyActor{}, http.MethodGet, "/announcements/latest", "", http.StatusNotFound)
	r = s.membershipRequest(t, editor, http.MethodPut, primary, `{"content":"另一則"}`, http.StatusCreated)
	next := readAdminAnnouncement(t, r)
	require.NotEqual(t, item.ID, next.ID)
	require.Equal(t, systemAnnouncement{
		ID: next.ID, Content: "另一則", Active: true,
		CreatedBy: s.membershipAccount(t, editor), CreatedAt: s.clk.Now().UTC(),
	}, next)
	r = s.membershipRequest(t, editor, http.MethodPatch, path, `{"active":true}`, http.StatusOK)
	item.Active = true
	require.Equal(t, item, readAdminAnnouncement(t, r))
	r = s.membershipRequest(t, editor, http.MethodGet, primary, "", http.StatusOK)
	require.Equal(t, next, readAdminAnnouncement(t, r))

	s.membershipRequest(t, editor, http.MethodDelete, path, "", http.StatusNoContent)
	for _, method := range []string{http.MethodDelete, http.MethodPatch} {
		body := ""
		if method == http.MethodPatch {
			body = `{"content":"不應還原"}`
		}
		r = s.membershipRequest(t, editor, method, path, body, http.StatusNotFound)
		require.Equal(t, "MODERATION_ANNOUNCEMENT_NOT_FOUND", problem(t, r).Code)
	}
	s.postAnnouncement(t, editor, `{"content":"草稿","active":false}`)
	s.membershipRequest(t, editor, http.MethodDelete, "/admin/announcements", "", http.StatusNoContent)
	r = s.membershipRequest(t, editor, http.MethodGet, "/admin/announcements", "", http.StatusOK)
	require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(r.body))
}

func (s identityServer) requireAnnouncementPages(t *testing.T, actor partyActor, want ...systemAnnouncement) {
	t.Helper()
	base := "/announcements?limit=2"
	if actor.token != "" {
		base = "/admin" + base
	}
	path := base
	for len(want) > 0 {
		r := s.membershipRequest(t, actor, http.MethodGet, path, "", http.StatusOK)
		var page struct {
			Items []json.RawMessage `json:"items"`
			Next  *string           `json:"next_cursor"`
		}
		r.decode(t, &page)
		require.Len(t, page.Items, min(2, len(want)))
		for i, raw := range page.Items {
			item := want[i]
			if actor.token == "" {
				require.JSONEq(t, fmt.Sprintf(`{"id":%q,"content":%q,"pinned":%t,"created_at":%q}`,
					item.ID, item.Content, item.Pinned, item.CreatedAt.Format(time.RFC3339Nano)), string(raw))
				continue
			}
			expected, err := json.Marshal(item)
			require.NoError(t, err)
			require.JSONEq(t, string(expected), string(raw))
		}
		want = want[len(page.Items):]
		if len(want) == 0 {
			require.Nil(t, page.Next)
			return
		}
		require.NotNil(t, page.Next)
		require.NotEmpty(t, *page.Next)
		path = base + "&cursor=" + url.QueryEscape(*page.Next)
	}
}

func TestModerationContent_PinnedWindowAcrossPages(t *testing.T) {
	s := newIdentityServer(t)
	admin := s.contentAdmin(t, "MDPINS")
	post := func(body string) systemAnnouncement {
		t.Helper()
		s.clk.Advance(time.Second)
		return s.postAnnouncement(t, admin, body)
	}
	old := post(`{"content":"最早一般"}`)
	a := post(`{"content":"置頂甲","pinned":true}`)
	middle := post(`{"content":"中間一般"}`)
	b := post(`{"content":"置頂乙","pinned":true}`)
	c := post(`{"content":"置頂丙","pinned":true}`)
	d := post(`{"content":"置頂丁","pinned":true}`)
	latest := post(`{"content":"最新一般"}`)
	hidden := post(`{"content":"停用","pinned":true,"active":false}`)
	require.True(t, a.Pinned)
	require.False(t, hidden.Active)
	s.requireAnnouncementPages(t, partyActor{}, d, c, b, latest, middle, a, old)
	s.requireAnnouncementPages(t, admin, d, c, b, hidden, latest, middle, a, old)

	r := s.membershipRequest(t, partyActor{}, http.MethodGet, "/announcements/latest", "", http.StatusOK)
	require.JSONEq(t, fmt.Sprintf(`{"id":%q,"content":"最新一般","pinned":false,"created_at":%q}`,
		latest.ID, latest.CreatedAt.Format(time.RFC3339Nano)), string(r.body))
	r = s.membershipRequest(t, admin, http.MethodGet, "/admin/announcements/primary", "", http.StatusOK)
	require.Equal(t, latest, readAdminAnnouncement(t, r))
	r = s.membershipRequest(t, admin, http.MethodPut, "/admin/announcements/primary", `{"content":"更新一般"}`, http.StatusOK)
	latest.Content = "更新一般"
	require.Equal(t, latest, readAdminAnnouncement(t, r))

	s.membershipRequest(t, admin, http.MethodPatch, "/admin/announcements/"+d.ID.String(), `{"active":false}`, http.StatusOK)
	d.Active = false
	s.requireAnnouncementPages(t, partyActor{}, c, b, a, latest, middle, old)
	s.requireAnnouncementPages(t, admin, c, b, a, hidden, latest, d, middle, old)
	s.membershipRequest(t, admin, http.MethodDelete, "/admin/announcements/"+b.ID.String(), "", http.StatusNoContent)
	s.requireAnnouncementPages(t, partyActor{}, c, a, latest, middle, old)
}

func TestModerationContent_SameTime(t *testing.T) {
	s := newIdentityServer(t)
	admin := s.contentAdmin(t, "MDSAME")
	var pinned []systemAnnouncement
	for _, name := range []string{"甲", "乙", "丙", "丁", "戊"} {
		item := s.postAnnouncement(t, admin, fmt.Sprintf(`{"content":%q,"pinned":true}`, name))
		require.Equal(t, s.clk.Now().UTC(), item.CreatedAt)
		pinned = append(pinned, item)
	}
	slices.SortFunc(pinned, func(a, b systemAnnouncement) int {
		return strings.Compare(b.ID.String(), a.ID.String())
	})
	s.requireAnnouncementPages(t, partyActor{}, pinned...)
	r := s.membershipRequest(t, admin, http.MethodGet, "/admin/announcements/primary", "", http.StatusOK)
	require.Equal(t, pinned[0], readAdminAnnouncement(t, r))
	s.clk.Advance(time.Second)
	latest := s.postAnnouncement(t, admin, `{"content":"一般"}`)
	s.requireAnnouncementPages(t, admin, pinned[0], pinned[1], pinned[2], latest, pinned[3], pinned[4])
}

func TestModerationContent_NoticeReplacement(t *testing.T) {
	s := newIdentityServer(t)
	admin := s.contentAdmin(t, "MDNEWS")
	other := s.contentAdmin(t, "MDOTHER")
	announcement := s.postAnnouncement(t, admin, `{"content":"獨立公告"}`)
	const path = "/admin/notice"
	var last uuid.UUID
	for _, tc := range []struct {
		actor   partyActor
		content string
	}{
		{admin, "  <b>全服</b>\n維護  "},
		{other, strings.Repeat("燈", 240)},
		{other, strings.Repeat("燈", 240)},
	} {
		s.clk.Advance(time.Second)
		r := s.membershipRequest(t, tc.actor, http.MethodPut, path, fmt.Sprintf(`{"content":%q}`, tc.content), http.StatusOK)
		var item struct {
			ID uuid.UUID `json:"id"`
		}
		r.decode(t, &item)
		require.NotEqual(t, uuid.Nil, item.ID)
		require.NotEqual(t, last, item.ID)
		if last != uuid.Nil {
			s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.notices WHERE id=$1 AND NOT active", last)
		}
		s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.notices WHERE id=$1 AND active", item.ID)
		s.requireGuildCount(t, 1, "SELECT count(*) FROM moderation.notices WHERE active")
		last = item.ID
		at := s.clk.Now().UTC().Format(time.RFC3339Nano)
		want := fmt.Sprintf(`{"id":%q,"content":%q,"created_at":%q,"created_by":%q,"active":true}`,
			item.ID, tc.content, at, s.membershipAccount(t, tc.actor))
		require.JSONEq(t, want, string(r.body))
		r = s.membershipRequest(t, admin, http.MethodGet, path, "", http.StatusOK)
		require.JSONEq(t, want, string(r.body))
		r = s.membershipRequest(t, partyActor{}, http.MethodGet, "/notice", "", http.StatusOK)
		require.JSONEq(t, fmt.Sprintf(`{"id":%q,"content":%q,"created_at":%q}`, item.ID, tc.content, at), string(r.body))
	}
	s.membershipRequest(t, admin, http.MethodDelete, path, "", http.StatusNoContent)
	s.membershipRequest(t, admin, http.MethodGet, path, "", http.StatusNotFound)
	s.membershipRequest(t, partyActor{}, http.MethodGet, "/notice", "", http.StatusNotFound)
	s.requireAnnouncementPages(t, partyActor{}, announcement)
}

func TestModerationContent_Validation(t *testing.T) {
	s := newIdentityServer(t)
	admin := s.contentAdmin(t, "MDVALID")
	const list = "/admin/announcements"
	const primary = list + "/primary"
	const notice = "/admin/notice"
	const malformed = apperr.CodeRequestValidationFailed
	const invalid = "MODERATION_INVALID"
	full := strings.Repeat("文", 4000)
	item := s.postAnnouncement(t, admin, fmt.Sprintf(`{"content":%q}`, full))
	require.Equal(t, full, item.Content)
	path := list + "/" + item.ID.String()
	tooLong := fmt.Sprintf(`{"content":%q}`, full+" ")
	for _, tc := range []struct {
		method, path, body, code string
	}{
		{http.MethodPost, list, `{}`, malformed},
		{http.MethodPost, list, `{"content":"公告","priority":2}`, malformed},
		{http.MethodPost, list, `{"content":"公告","active":null}`, invalid},
		{http.MethodPost, list, `{"content":"公告","pinned":"true"}`, malformed},
		{http.MethodPost, list, tooLong, invalid},
		{http.MethodPatch, path, `{}`, invalid},
		{http.MethodPatch, path, `{"content":null}`, invalid},
		{http.MethodPatch, path, `{"content":"變更","pinned":null}`, invalid},
		{http.MethodPatch, path, `{"active":1}`, malformed},
		{http.MethodPatch, path, `{"content":"變更","priority":1}`, malformed},
		{http.MethodPatch, path, tooLong, invalid},
		{http.MethodPut, primary, `{"content":"變更","active":false}`, malformed},
		{http.MethodPut, primary, `{"content":"　\t\n"}`, invalid},
		{http.MethodPut, primary, tooLong, invalid},
		{http.MethodPut, notice, `{"content":"跑馬燈","pinned":true}`, malformed},
		{http.MethodPut, notice, `{"content":"\u0000"}`, invalid},
		{http.MethodPut, notice, fmt.Sprintf(`{"content":%q}`, strings.Repeat("字", 241)), invalid},
		{http.MethodPut, notice, `{"content":null}`, malformed},
		{http.MethodPut, notice, `{"content":42}`, malformed},
	} {
		r := s.membershipRequest(t, admin, tc.method, tc.path, tc.body, http.StatusBadRequest)
		require.Equal(t, tc.code, problem(t, r).Code, "%s %s %s", tc.method, tc.path, tc.body)
	}
	s.requireAnnouncementPages(t, admin, item)
	s.membershipRequest(t, admin, http.MethodGet, notice, "", http.StatusNotFound)
}

func TestModerationContent_RejectsAmbiguousJSON(t *testing.T) {
	s := newIdentityServer(t)
	admin := s.contentAdmin(t, "MDJSON")
	draft := s.postAnnouncement(t, admin, `{"content":"原草稿","active":false}`)
	path := adminAnnouncements + "/" + draft.ID.String()
	for _, tc := range []struct{ name, method, path, body string }{
		{"case", http.MethodPost, adminAnnouncements, `{"content":"草稿","active":false,"Active":true}`},
		{"duplicate", http.MethodPatch, path, `{"active":false,"active":true}`},
		{"escapedDuplicate", http.MethodPatch, path, `{"active":false,"\u0061ctive":true}`},
		{"caseOnly", http.MethodPut, adminPrimary, `{"Content":"誤發"}`},
		{"invalidUTF8", http.MethodPost, adminAnnouncements, `{"content":"` + "\xff" + `"}`},
		{"invalidUTF8Patch", http.MethodPatch, path, `{"content":"` + "\xff" + `"}`},
		{"invalidUTF8Notice", http.MethodPut, adminNotice, `{"content":"` + "\xff" + `"}`},
		{"unpairedSurrogate", http.MethodPut, adminNotice, `{"content":"\ud800"}`},
		{"twoObjects", http.MethodPost, adminAnnouncements, `{"content":"草稿"} {"active":false}`},
		{"trailing", http.MethodPut, adminNotice, `{"content":"跑馬燈"}` + "\xff"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := s.membershipRequest(t, admin, tc.method, tc.path, tc.body, http.StatusBadRequest)
			require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, r).Code)
			s.requireAnnouncementPages(t, admin, draft)
			s.requireGuildCount(t, 0, "SELECT count(*) FROM moderation.notices")
			s.requireModerationEvents(t, 0, 0)
		})
	}
}

func TestModerationContent_InvalidPathAndQuery(t *testing.T) {
	s := newIdentityServer(t)
	admin := s.contentAdmin(t, "MDQUERY")
	for _, tc := range []struct {
		actor              partyActor
		method, path, body string
	}{
		{admin, http.MethodPatch, "/admin/announcements/bad", `{"content":"測試"}`},
		{admin, http.MethodDelete, "/admin/announcements/bad", ""},
		{admin, http.MethodGet, "/admin/announcements?limit=101", ""},
		{admin, http.MethodGet, "/admin/announcements?cursor=bad", ""},
		{partyActor{}, http.MethodGet, "/announcements?limit=0", ""},
		{partyActor{}, http.MethodGet, "/announcements?limit=bad", ""},
		{partyActor{}, http.MethodGet, "/announcements?cursor=e30", ""},
	} {
		r := s.membershipRequest(t, tc.actor, tc.method, tc.path, tc.body, http.StatusBadRequest)
		require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, r).Code)
	}
}

func TestModerationContent_MissingAuthor(t *testing.T) {
	s := newIdentityServer(t)
	admin := s.contentAdmin(t, "MDNULL")
	announcement, notice := uuid.New(), uuid.New()
	now := s.clk.Now()
	_, err := s.pool.Exec(t.Context(), `INSERT INTO moderation.announcements (id, content, created_at)
		VALUES ($1, '公告', $2)`, announcement, now)
	require.NoError(t, err)
	_, err = s.pool.Exec(t.Context(), `INSERT INTO moderation.notices (id, content, created_at)
		VALUES ($1, '跑馬燈', $2)`, notice, now)
	require.NoError(t, err)
	at := now.Format(time.RFC3339Nano)
	r := s.membershipRequest(t, admin, http.MethodGet, "/admin/notice", "", http.StatusOK)
	require.JSONEq(t, fmt.Sprintf(`{"id":%q,"content":"跑馬燈","active":true,"created_at":%q,"created_by":null}`, notice, at), string(r.body))
	s.clk.Advance(time.Minute)
	r = s.membershipRequest(t, admin, http.MethodPut, "/admin/announcements/primary", `{"content":"修改"}`, http.StatusOK)
	want := fmt.Sprintf(`{"id":%q,"content":"修改","pinned":false,"active":true,"created_at":%q,"created_by":null}`,
		announcement, at)
	require.JSONEq(t, want, string(r.body))
	r = s.membershipRequest(t, admin, http.MethodGet, "/admin/announcements", "", http.StatusOK)
	require.JSONEq(t, fmt.Sprintf(`{"items":[%s],"next_cursor":null}`, want), string(r.body))
}
