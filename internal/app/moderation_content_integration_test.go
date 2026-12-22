//go:build integration

// 用途：直接寫入公告與跑馬燈，從公開路由驗證置頂排序、分頁、可見範圍與回傳欄位。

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

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

type systemAnnouncement struct {
	id        uuid.UUID
	content   string
	pinned    bool
	active    bool
	createdAt time.Time
}

func (s identityServer) insertAnnouncement(t *testing.T, content string, pinned, active bool) systemAnnouncement {
	t.Helper()
	item := systemAnnouncement{id: uuid.New(), content: content, pinned: pinned, active: active, createdAt: s.clk.Now().UTC()}
	_, err := s.pool.Exec(t.Context(), `INSERT INTO moderation.announcements (id, content, pinned, active, created_at)
		VALUES ($1, $2, $3, $4, $5)`, item.id, item.content, item.pinned, item.active, item.createdAt)
	require.NoError(t, err)
	return item
}

func (item systemAnnouncement) publicJSON() string {
	return fmt.Sprintf(`{"id":%q,"content":%q,"pinned":%t,"created_at":%q}`,
		item.id, item.content, item.pinned, item.createdAt.Format(time.RFC3339Nano))
}

func (s identityServer) requireLatestAnnouncement(t *testing.T, want systemAnnouncement) {
	t.Helper()
	r := s.membershipRequest(t, partyActor{}, http.MethodGet, "/announcements/latest", "", http.StatusOK)
	require.JSONEq(t, want.publicJSON(), string(r.body))
}

func (s identityServer) requireAnnouncementPages(t *testing.T, want ...systemAnnouncement) {
	t.Helper()
	const base = "/announcements?limit=2"
	path := base
	for len(want) > 0 {
		r := s.membershipRequest(t, partyActor{}, http.MethodGet, path, "", http.StatusOK)
		var page struct {
			Items []json.RawMessage `json:"items"`
			Next  *string           `json:"next_cursor"`
		}
		r.decode(t, &page)
		require.Len(t, page.Items, min(2, len(want)))
		for i, raw := range page.Items {
			require.JSONEq(t, want[i].publicJSON(), string(raw))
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

func TestModerationContent_Empty(t *testing.T) {
	s := newIdentityServer(t)
	// 只有停用的內容時，公開路由的回應與完全沒有內容相同。
	check := func() {
		t.Helper()
		r := s.membershipRequest(t, partyActor{}, http.MethodGet, "/announcements", "", http.StatusOK)
		require.Contains(t, r.header.Get("Content-Type"), "application/json")
		require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(r.body))
		for path, code := range map[string]string{
			"/announcements/latest": "MODERATION_ANNOUNCEMENT_NOT_FOUND",
			"/notice":               "MODERATION_NOTICE_NOT_FOUND",
		} {
			r := s.membershipRequest(t, partyActor{}, http.MethodGet, path, "", http.StatusNotFound)
			require.Equal(t, code, problem(t, r).Code)
		}
	}
	check()
	s.insertAnnouncement(t, "草稿", true, false)
	_, err := s.pool.Exec(t.Context(), `INSERT INTO moderation.notices (id, content, active, created_at)
		VALUES ($1, '已下架', false, $2)`, uuid.New(), s.clk.Now())
	require.NoError(t, err)
	check()
}

func TestModerationContent_PinnedWindowAcrossPages(t *testing.T) {
	s := newIdentityServer(t)
	post := func(content string, pinned, active bool) systemAnnouncement {
		t.Helper()
		s.clk.Advance(time.Second)
		return s.insertAnnouncement(t, content, pinned, active)
	}
	old := post("  **最早一般**\n    <b>保留 Markdown</b>  ", false, true)
	a := post("置頂甲", true, true)
	middle := post("中間一般", false, true)
	b := post("置頂乙", true, true)
	c := post("置頂丙", true, true)
	d := post("置頂丁", true, true)
	latest := post("最新一般", false, true)
	post("停用", true, false)
	s.requireAnnouncementPages(t, d, c, b, latest, middle, a, old)
	s.requireLatestAnnouncement(t, latest)

	_, err := s.pool.Exec(t.Context(), `UPDATE moderation.announcements SET active=false WHERE id=$1`, d.id)
	require.NoError(t, err)
	s.requireAnnouncementPages(t, c, b, a, latest, middle, old)
	_, err = s.pool.Exec(t.Context(), `DELETE FROM moderation.announcements WHERE id=$1`, b.id)
	require.NoError(t, err)
	s.requireAnnouncementPages(t, c, a, latest, middle, old)
}

func TestModerationContent_SameTime(t *testing.T) {
	s := newIdentityServer(t)
	var pinned []systemAnnouncement
	for _, name := range []string{"甲", "乙", "丙", "丁", "戊"} {
		pinned = append(pinned, s.insertAnnouncement(t, name, true, true))
	}
	slices.SortFunc(pinned, func(a, b systemAnnouncement) int {
		return strings.Compare(b.id.String(), a.id.String())
	})
	s.requireAnnouncementPages(t, pinned...)
	s.requireLatestAnnouncement(t, pinned[0])
	s.clk.Advance(time.Second)
	latest := s.insertAnnouncement(t, "一般", false, true)
	s.requireAnnouncementPages(t, pinned[0], pinned[1], pinned[2], latest, pinned[3], pinned[4])
}

func TestModerationContent_AuthorNeverExposed(t *testing.T) {
	s := newIdentityServer(t)
	author := s.membershipAccount(t, s.member(t, "MDAUTHOR", 80))
	item := s.insertAnnouncement(t, "公告", false, true)
	notice, now := uuid.New(), s.clk.Now().UTC()
	_, err := s.pool.Exec(t.Context(), `INSERT INTO moderation.notices (id, content, created_at)
		VALUES ($1, $2, $3)`, notice, "  <b>全服</b>\n維護  ", now)
	require.NoError(t, err)
	check := func() {
		t.Helper()
		s.requireAnnouncementPages(t, item)
		s.requireLatestAnnouncement(t, item)
		r := s.membershipRequest(t, partyActor{}, http.MethodGet, "/notice", "", http.StatusOK)
		require.JSONEq(t, fmt.Sprintf(`{"id":%q,"content":"  <b>全服</b>\n維護  ","created_at":%q}`,
			notice, now.Format(time.RFC3339Nano)), string(r.body))
	}
	check()
	_, err = s.pool.Exec(t.Context(), `WITH a AS (UPDATE moderation.announcements SET created_by=$1)
		UPDATE moderation.notices SET created_by=$1`, author)
	require.NoError(t, err)
	check()
}

func TestModerationContent_InvalidQuery(t *testing.T) {
	s := newIdentityServer(t)
	for _, query := range []string{"limit=0", "limit=bad", "limit=101", "cursor=bad", "cursor=e30"} {
		r := s.membershipRequest(t, partyActor{}, http.MethodGet, "/announcements?"+query, "", http.StatusBadRequest)
		require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, r).Code, query)
	}
}
