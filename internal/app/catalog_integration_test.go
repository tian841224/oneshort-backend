//go:build integration

// 用途：catalog API 的 HTTP 測試（需要真的 PostgreSQL）。用完整組裝根啟動伺服器，
// 驗證三個公開 API 的狀態碼、快取標頭、回應 JSON 格式與錯誤碼。

package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	catalogdata "github.com/tian841224/oneshort-backend/db/catalog"
	"github.com/tian841224/oneshort-backend/internal/catalog"
)

// newSeededServer 啟動伺服器並先寫入參照資料。
func newSeededServer(t *testing.T) *httptest.Server {
	t.Helper()
	c := newContainer(t)
	seed, err := catalogdata.Load()
	require.NoError(t, err)
	_, err = c.Catalog.SeedCatalog(context.Background(), seed)
	require.NoError(t, err)
	h, _, err := c.HTTPHandler()
	require.NoError(t, err)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func TestCatalogAPI_ListsArePublicAndCacheable(t *testing.T) {
	srv := newSeededServer(t)
	for _, tc := range []struct {
		path  string
		count int
		first map[string]any
	}{
		{"/catalog/maps", 828, map[string]any{"id": 1001.0, "code": "01001", "region": "楓之島", "name": "大菇菇"}},
		{"/catalog/raid-targets", 17, map[string]any{"id": "01a23ecd-c633-7065-999b-7083917dde3e", "kind": "BOSS", "name": "拉圖斯", "sort_order": 1.0}},
		{"/catalog/raid-targets?kind=BOSS", 9, nil},
		{"/catalog/raid-targets?kind=GROUP", 8, nil},
		{"/catalog/job-classes", 48, map[string]any{"id": 0.0, "name": "初心者"}},
	} {
		t.Run(tc.path, func(t *testing.T) {
			r := do(t, srv, http.MethodGet, "/api/v3"+tc.path, nil)
			require.Equal(t, http.StatusOK, r.status, string(r.body))
			require.Equal(t, "public, max-age=300", r.header.Get("Cache-Control"))
			var body map[string]json.RawMessage
			r.decode(t, &body)
			require.JSONEq(t, "null", string(body["next_cursor"]), "next_cursor 一定存在且為 null")
			var items []map[string]any
			require.NoError(t, json.Unmarshal(body["items"], &items))
			require.Len(t, items, tc.count)
			if tc.first != nil {
				require.Equal(t, tc.first, items[0])
			}
		})
	}
}

func TestCatalogAPI_RejectsUnknownKind(t *testing.T) {
	srv := newSeededServer(t)
	r := do(t, srv, http.MethodGet, "/api/v3/catalog/raid-targets?kind=RAID", nil)

	require.Equal(t, http.StatusBadRequest, r.status)
	require.Equal(t, "no-store", r.header.Get("Cache-Control"), "錯誤回應不能被快取")
	p := problem(t, r)
	require.Equal(t, catalog.ErrRaidTargetKindInvalid.Code, p.Code, "kind 的合法值只由 catalog.ParseRaidTargetKind 驗證")
	var body map[string]json.RawMessage
	r.decode(t, &body)
	require.NotContains(t, body, "errors", "kind 不合法時不回傳欄位錯誤清單")
}
