// 用途：讓測試檢查程式和 API 文件是否一致。載入 api/openapi.yaml、api/events.yaml，
// 驗證 HTTP 回應符合文件定義的狀態碼與 schema，以及掛上的路由和文件列出的一樣。

package testkit

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

// APIDoc 載入手寫的 HTTP API 文件 api/openapi.yaml。
func APIDoc(t testing.TB) *openapi3.T { return loadDoc(t, "openapi.yaml") }

// EventsDoc 載入手寫的即時事件文件 api/events.yaml。
func EventsDoc(t testing.TB) *openapi3.T { return loadDoc(t, "events.yaml") }

// loadDoc 從 repo 根目錄的 api/ 載入指定文件並驗證它是合法的 OpenAPI。
func loadDoc(t testing.TB, name string) *openapi3.T {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	require.True(t, ok)
	path := filepath.Join(filepath.Dir(file), "..", "..", "api", name)
	doc, err := openapi3.NewLoader().LoadFromFile(path)
	require.NoError(t, err)
	require.NoError(t, doc.Validate(context.Background()), "api/%s is not valid OpenAPI", name)
	return doc
}

// RequireMatchesContract 斷言 req 的回應（狀態碼、標頭、body）符合 api/openapi.yaml：
// 狀態碼、內容類型與 body schema。HTTP 測試都要用它，確保 handler 不會和文件不一致。
func RequireMatchesContract(t testing.TB, req *http.Request, status int, header http.Header, body []byte) {
	t.Helper()
	RequireMatchesSpec(t, APIDoc(t), req, status, header, body)
}

// RequireMatchesSpec 和 RequireMatchesContract 一樣，但比對指定的文件
// （給 testkit 自己的測試用，因為目前 api/openapi.yaml 還沒有任何 operation）。
func RequireMatchesSpec(t testing.TB, doc *openapi3.T, req *http.Request, status int, header http.Header, body []byte) {
	t.Helper()
	require.NoError(t, MatchSpec(doc, req, status, header, body))
}

// MatchSpec 驗證回應，有不符合時回傳錯誤而不是直接讓測試失敗。
func MatchSpec(doc *openapi3.T, req *http.Request, status int, header http.Header, body []byte) error {
	router, err := gorillamux.NewRouter(doc)
	if err != nil {
		return err
	}
	r := req.Clone(context.Background())
	route, params, err := router.FindRoute(r)
	if err != nil {
		return err
	}
	in := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: r, PathParams: params, Route: route},
		Status:                 status,
		Header:                 header,
		Body:                   io.NopCloser(bytes.NewReader(body)),
		Options:                &openapi3filter.Options{IncludeResponseStatus: true, MultiError: true},
	}
	return openapi3filter.ValidateResponse(context.Background(), in)
}

// RequireRoutesMatchDoc 斷言掛上的路由與 api/openapi.yaml 列出的 operation 相同、權限等級也相同。
// 標 x-status: unreleased 的 operation 要寫在文件但不能掛上。
// Gin 的路徑參數（:id、*id）對應 OpenAPI 的 {id}。
func RequireRoutesMatchDoc(t testing.TB, doc *openapi3.T, routes []httpx.Route) {
	t.Helper()
	require.Empty(t, RoutesDiff(doc, routes))
}

// RoutesDiff 回傳路由與文件之間所有不一致的地方（一致時回傳空清單）。
func RoutesDiff(doc *openapi3.T, routes []httpx.Route) []string {
	documented := map[string]httpx.Access{}
	unreleased := map[string]bool{}
	var diff []string
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			key := method + " " + path
			access, _ := op.Extensions["x-access"].(string)
			if access == "" {
				diff = append(diff, key+": api/openapi.yaml has no x-access")
			}
			if status, _ := op.Extensions["x-status"].(string); status == "unreleased" {
				unreleased[key] = true
				continue
			}
			documented[key] = httpx.Access(access)
		}
	}
	mounted := map[string]bool{}
	for _, r := range routes {
		key := r.Method + " " + openAPIPath(r.Path)
		mounted[key] = true
		switch want, ok := documented[key]; {
		case unreleased[key]:
			diff = append(diff, key+": marked x-status: unreleased but mounted")
		case !ok:
			diff = append(diff, key+": mounted but missing from api/openapi.yaml")
		case want != r.Access:
			diff = append(diff, fmt.Sprintf("%s: access %q in code, x-access %q in api/openapi.yaml", key, r.Access, want))
		}
	}
	for key := range documented {
		if !mounted[key] {
			diff = append(diff, key+": documented in api/openapi.yaml but not mounted")
		}
	}
	sort.Strings(diff)
	return diff
}

// openAPIPath 把 Gin 的路徑寫法（:id）轉成 OpenAPI 的寫法（{id}）。
func openAPIPath(ginPath string) string {
	parts := strings.Split(ginPath, "/")
	for i, p := range parts {
		if strings.HasPrefix(p, ":") || strings.HasPrefix(p, "*") {
			parts[i] = "{" + p[1:] + "}"
		}
	}
	return strings.Join(parts, "/")
}
