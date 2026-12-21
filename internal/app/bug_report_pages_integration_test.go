//go:build integration

// 用途：驗證問題回報的公開範圍、管理端歷史紀錄及跨頁排序。

package app_test

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func (s identityServer) requireReportPage(t *testing.T, actor partyActor, path string, ids []string, more bool) string {
	t.Helper()
	r := s.membershipRequest(t, actor, http.MethodGet, path, "", http.StatusOK)
	var page struct {
		Items []map[string]any
		Next  *string `json:"next_cursor"`
	}
	r.decode(t, &page)
	require.NotNil(t, page.Items)
	require.Len(t, page.Items, len(ids))
	require.Contains(t, reportObject(t, r), "next_cursor")
	for i, item := range page.Items {
		require.Equal(t, ids[i], item["id"])
		if actor.token == "" {
			require.NotContains(t, item, "contact")
			require.NotContains(t, item, "reporter_account_id")
		} else {
			require.Equal(t, "私密", item["contact"])
			require.Contains(t, item, "reporter_account_id")
			require.Nil(t, item["reporter_account_id"])
		}
	}
	if !more {
		require.Nil(t, page.Next)
		return ""
	}
	require.NotNil(t, page.Next)
	require.NotEmpty(t, *page.Next)
	return url.QueryEscape(*page.Next)
}

func TestBugReport_PaginatesOnlyLatestFiftyInPublic(t *testing.T) {
	s := newBugReportServer(t)
	admin := s.contentAdmin(t, "BUGPAGE")
	public := partyActor{}
	const list = "/bug-reports"
	const history = "/admin/bug-reports"
	const body = `{"title":"問題","description":"內容","contact":"私密"}`
	s.requireReportPage(t, public, list, nil, false)
	s.requireReportPage(t, admin, history, nil, false)

	oldest := s.submitReport(t, body)
	s.clk.Advance(time.Minute)
	second := s.submitReport(t, body)
	secondTime := s.clk.Now().UTC().Format(time.RFC3339Nano)
	stale := s.requireReportPage(t, public, list+"?limit=1", []string{second}, true)

	// 較早建立的資料有較晚的時間戳記，讓只依 UUID 排序也會出錯。
	s.clk.Advance(2 * time.Minute)
	var ids []string
	for range 2 {
		var batch []string
		for range 25 {
			batch = append(batch, s.submitReport(t, body))
		}
		slices.Sort(batch)
		slices.Reverse(batch)
		ids = append(ids, batch...)
		s.clk.Advance(-time.Minute)
	}
	s.clk.Advance(3 * time.Minute)
	for _, id := range []string{ids[0], ids[49], oldest} {
		s.membershipRequest(t, admin, http.MethodPatch, history+"/"+id, `{"status":"COMPLETED"}`, http.StatusOK)
	}
	s.membershipRequest(t, admin, http.MethodPatch, history+"/"+ids[24], `{"status":"IN_PROGRESS"}`, http.StatusOK)

	c := s.requireReportPage(t, public, list, ids[:20], true)
	c = s.requireReportPage(t, public, list+"?limit=17&cursor="+c, ids[20:37], true)
	s.requireReportPage(t, public, list+"?limit=17&cursor="+c, ids[37:], false)
	s.requireReportPage(t, public, list+"?limit=100", ids, false)
	s.requireReportPage(t, public, list+"?cursor="+stale, nil, false)
	forged := fmt.Sprintf(`{"created_at":%q,"id":"ffffffff-ffff-7fff-bfff-ffffffffffff"}`, secondTime)
	s.requireReportPage(t, public, list+"?cursor="+base64.RawURLEncoding.EncodeToString([]byte(forged)), nil, false)

	c = s.requireReportPage(t, admin, history+"?limit=50", ids, true)
	s.requireReportPage(t, admin, history+"?cursor="+c, []string{second, oldest}, false)
	const completed = history + "?status=COMPLETED&limit=2"
	c = s.requireReportPage(t, admin, completed, []string{ids[0], ids[49]}, true)
	s.requireReportPage(t, admin, completed+"&cursor="+c, []string{oldest}, false)
	s.requireReportPage(t, admin, history+"?status=IN_PROGRESS", []string{ids[24]}, false)
	s.requireReportPage(t, admin, history+"?status=OPEN&limit=1", []string{ids[1]}, true)
	r := s.membershipRequest(t, admin, http.MethodGet, history+"/"+oldest, "", http.StatusOK)
	require.Equal(t, oldest, reportObject(t, r)["id"])

	s.membershipRequest(t, admin, http.MethodPatch, history+"/"+ids[0], `{"visibility":"HIDDEN"}`, http.StatusOK)
	visible := append(slices.Clone(ids[1:]), second)
	s.requireReportPage(t, public, list+"?limit=100", visible, false)
	s.requireReportPage(t, public, list+"?cursor="+stale, nil, false)
	s.requireReportPage(t, admin, history+"?limit=50", ids, true)
	s.membershipRequest(t, admin, http.MethodPatch, history+"/"+ids[0], `{"visibility":"PUBLIC"}`, http.StatusOK)
	s.requireReportPage(t, public, list+"?limit=100", ids, false)
}
