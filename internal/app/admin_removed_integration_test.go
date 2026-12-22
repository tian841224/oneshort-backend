//go:build integration

// 用途：對完整 HTTP 入口實際送出請求，驗證管理路由與 Telegram webhook 都不存在。

package app_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/app"
)

func TestHTTP_AdminAndTelegramRoutesAreGone(t *testing.T) {
	srv := newServer(t)
	const id = "/01900000-0000-7000-8000-000000000999"
	routes := []struct {
		path    string
		methods []string
	}{
		{"/admin/announcements", []string{http.MethodGet, http.MethodPost, http.MethodDelete}},
		{"/admin/announcements/primary", []string{http.MethodGet, http.MethodPut}},
		{"/admin/announcements" + id, []string{http.MethodPatch, http.MethodDelete}},
		{"/admin/notice", []string{http.MethodGet, http.MethodPut, http.MethodDelete}},
		{"/admin/stats", []string{http.MethodGet}},
		{"/admin/bans", []string{http.MethodGet, http.MethodPost}},
		{"/admin/bans" + id, []string{http.MethodDelete}},
		{"/admin/parties", []string{http.MethodGet}},
		{"/admin/parties" + id, []string{http.MethodDelete}},
		{"/admin/guilds", []string{http.MethodGet}},
		{"/admin/guilds" + id, []string{http.MethodDelete}},
		{"/admin/bug-reports", []string{http.MethodGet}},
		{"/admin/bug-reports" + id, []string{http.MethodGet, http.MethodPatch}},
		{"/webhooks/telegram", []string{http.MethodPost}},
	}
	for _, route := range routes {
		for _, method := range route.methods {
			t.Run(method+" "+route.path, func(t *testing.T) {
				res := do(t, srv, method, app.APIPrefix+route.path, http.Header{"Origin": {frontend}})
				require.Equal(t, http.StatusNotFound, res.status, string(res.body))
				require.Contains(t, string(res.body), "REQUEST_NOT_FOUND")

				// 來源檢查先於路由比對，不帶 Origin 的寫入請求在確認路由前就被拒絕。
				want := http.StatusForbidden
				if method == http.MethodGet {
					want = http.StatusNotFound
				}
				require.Equal(t, want, do(t, srv, method, app.APIPrefix+route.path, nil).status)
			})
		}
	}
}
