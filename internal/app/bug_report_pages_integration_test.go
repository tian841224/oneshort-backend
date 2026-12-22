//go:build integration

// 用途：驗證問題回報只公開最新 50 筆、跨頁排序，以及隱藏後由較早的回報遞補。

package app_test

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func (s identityServer) requireReportPage(t *testing.T, path string, ids []string, more bool) string {
	t.Helper()
	r := s.membershipRequest(t, partyActor{}, http.MethodGet, path, "", http.StatusOK)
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
		for _, private := range []string{"contact", "reporter_account_id", "visibility", "hidden_at", "hidden_by", "hidden_reason"} {
			require.NotContains(t, item, private)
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

func (s identityServer) updateReport(t *testing.T, id, set string, args ...any) {
	t.Helper()
	res, err := s.pool.Exec(t.Context(), "UPDATE moderation.bug_reports SET "+set+" WHERE id=$1", append([]any{id}, args...)...)
	require.NoError(t, err)
	require.Equal(t, int64(1), res.RowsAffected())
}

func (s identityServer) hideReport(t *testing.T, id string, actor uuid.UUID) {
	t.Helper()
	s.updateReport(t, id, "visibility='HIDDEN', hidden_by=$2, hidden_at=$3, hidden_reason='涉及個資'", actor, s.clk.Now())
}

func (s identityServer) showReport(t *testing.T, id string) {
	t.Helper()
	s.updateReport(t, id, "visibility='PUBLIC', hidden_by=NULL, hidden_at=NULL, hidden_reason=NULL")
}

func TestBugReport_PaginatesOnlyLatestFiftyInPublic(t *testing.T) {
	s := newBugReportServer(t)
	operator := s.membershipAccount(t, s.member(t, "BUGPAGE", 80))
	const list = "/bug-reports"
	const body = `{"title":"問題","description":"內容","contact":"私密"}`
	s.requireReportPage(t, list, nil, false)

	oldest := s.submitReport(t, body)
	s.clk.Advance(time.Minute)
	second := s.submitReport(t, body)
	secondTime := s.clk.Now().UTC().Format(time.RFC3339Nano)
	stale := s.requireReportPage(t, list+"?limit=1", []string{second}, true)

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
		s.updateReport(t, id, "status='COMPLETED', updated_at=$2", s.clk.Now())
	}

	c := s.requireReportPage(t, list, ids[:20], true)
	c = s.requireReportPage(t, list+"?limit=17&cursor="+c, ids[20:37], true)
	s.requireReportPage(t, list+"?limit=17&cursor="+c, ids[37:], false)
	s.requireReportPage(t, list+"?limit=100", ids, false)
	s.requireReportPage(t, list+"?cursor="+stale, nil, false)
	forged := fmt.Sprintf(`{"created_at":%q,"id":"ffffffff-ffff-7fff-bfff-ffffffffffff"}`, secondTime)
	s.requireReportPage(t, list+"?cursor="+base64.RawURLEncoding.EncodeToString([]byte(forged)), nil, false)

	s.hideReport(t, ids[0], operator)
	visible := append(slices.Clone(ids[1:]), second)
	s.requireReportPage(t, list+"?limit=100", visible, false)
	s.requireReportPage(t, list+"?cursor="+stale, nil, false)
	s.showReport(t, ids[0])
	s.requireReportPage(t, list+"?limit=100", ids, false)
}
