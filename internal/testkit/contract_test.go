// 用途：驗證 API 契約核對器只接受符合 OpenAPI 回應定義的狀態碼與 body。

package testkit

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

const fixtureDoc = `{
  "paths": {
    "/things/{thingId}": {
      "get": {"responses": {
        "200": {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/Thing"}}}},
        "409": {"content": {"application/problem+json": {"schema": {"anyOf": [{"$ref": "#/components/schemas/Problem"}, {"$ref": "#/components/schemas/ConflictProblem"}]}}}},
        "default": {"content": {"application/problem+json": {"schema": {"$ref": "#/components/schemas/Problem"}}}}
      }},
      "delete": {"responses": {
        "204": {"description": "成功"},
        "default": {"content": {"application/problem+json": {"schema": {"$ref": "#/components/schemas/Problem"}}}}
      }}
    },
    "/pictures": {
      "get": {"responses": {
        "200": {"description": "成功", "content": {"image/png": {"schema": {"type": "string", "format": "binary"}}, "image/webp": {"schema": {"type": "string", "format": "binary"}}}},
        "default": {"content": {"application/problem+json": {"schema": {"$ref": "#/components/schemas/Problem"}}}}
      }}
    },
    "/sessions": {
      "post": {"responses": {
        "201": {"description": "已建立", "headers": {"X-Oneshort-Session": {"$ref": "#/components/headers/SessionChanged"}}},
        "429": {"$ref": "#/components/responses/TooManyRequests"},
        "default": {"content": {"application/problem+json": {"schema": {"$ref": "#/components/schemas/Problem"}}}}
      }}
    }
  },
  "components": {
  "headers": {
    "SessionChanged": {"description": "session 換了", "schema": {"type": "string", "enum": ["changed"]}},
    "RetryAfter": {"description": "等待秒數", "schema": {"type": "integer", "minimum": 1}}
  },
  "responses": {
    "TooManyRequests": {"description": "請求過於頻繁", "headers": {"Retry-After": {"$ref": "#/components/headers/RetryAfter"}},
      "content": {"application/problem+json": {"schema": {"$ref": "#/components/schemas/Problem"}}}}
  },
  "schemas": {
    "Kind": {"type": "string", "enum": ["OPEN", "CLOSED"]},
    "Thing": {"type": "object", "required": ["id", "kind", "count", "tags"], "properties": {
      "id": {"type": "string", "format": "uuid"},
      "kind": {"$ref": "#/components/schemas/Kind"},
      "count": {"type": "integer", "format": "int32", "minimum": 0},
      "note": {"type": ["string", "null"], "maxLength": 3},
      "code": {"type": "string", "pattern": "^[0-9]{1,4}$"},
      "at": {"type": "string", "format": "date-time"},
      "owner": {"anyOf": [{"$ref": "#/components/schemas/Owner"}, {"type": "null"}]},
      "tags": {"type": "array", "items": {"type": "string"}, "maxItems": 2},
      "labels": {"type": "object", "additionalProperties": {"type": "string"}},
      "data": {}
    }},
    "Owner": {"type": "object", "required": ["name"], "properties": {"name": {"type": "string"}}},
    "Problem": {"type": "object", "required": ["status", "code"], "properties": {
      "status": {"type": "integer", "format": "int64"}, "code": {"type": "string"}, "title": {"type": "string"}
    }},
    "ConflictProblem": {"type": "object", "required": ["status", "code", "preview"], "properties": {
      "status": {"type": "integer", "format": "int64"}, "code": {"type": "string"}, "preview": {"type": "string"}
    }},
    "Weird": {"type": "object", "properties": {}, "patternProperties": {}},
    "RefWithLimit": {"$ref": "#/components/schemas/Kind", "maxLength": 3},
    "Email": {"type": "string", "format": "email"}
  }}
}`

const validThing = `{"id":"0198a2f0-0000-7000-8000-000000000001","kind":"OPEN","count":2,"tags":["a"]}`

func fixtureContract(t *testing.T) *contractDoc {
	t.Helper()
	doc, err := parseContract([]byte(fixtureDoc))
	require.NoError(t, err)
	return doc
}

func exchange(method string, status int, mediaType, body string) httpx.ContractExchange {
	h := http.Header{}
	if mediaType != "" {
		h.Set("Content-Type", mediaType+"; charset=utf-8")
	}
	return httpx.ContractExchange{
		Route: httpx.Route{Method: method, Path: "/things/:thingId"}, Status: status, Header: h, Body: []byte(body),
	}
}

func TestContractResponse_Accepts(t *testing.T) {
	doc := fixtureContract(t)
	for name, e := range map[string]httpx.ContractExchange{
		"最少欄位": exchange(http.MethodGet, 200, "application/json", validThing),
		"完整欄位": exchange(http.MethodGet, 200, "application/json",
			`{"id":"0198a2f0-0000-7000-8000-000000000001","kind":"CLOSED","count":0,"note":null,"code":"125",`+
				`"at":"2026-12-19T08:00:00.123Z","owner":{"name":"甲"},"tags":[],"labels":{"a":"b"},"data":{"seq":1,"name":"任意"}}`),
		"可為 null 的物件": exchange(http.MethodGet, 200, "application/json",
			`{"id":"0198a2f0-0000-7000-8000-000000000001","kind":"OPEN","count":1,"tags":[],"owner":null}`),
		"多帶欄位的錯誤回應":          exchange(http.MethodGet, 409, "application/problem+json", `{"status":409,"code":"X","preview":"p"}`),
		"未列出的錯誤狀態碼用 default": exchange(http.MethodGet, 401, "application/problem+json", `{"status":401,"code":"ACCESS"}`),
		"無內容":                exchange(http.MethodDelete, 204, "", ""),
	} {
		require.Empty(t, doc.check(e), name)
	}
}

func TestContractResponse_Rejects(t *testing.T) {
	doc := fixtureContract(t)
	thing := func(fields string) httpx.ContractExchange {
		return exchange(http.MethodGet, 200, "application/json", strings.Replace(validThing, `"count":2`, fields, 1))
	}
	for name, tc := range map[string]struct {
		e    httpx.ContractExchange
		want string
	}{
		"少了必填欄位":      {exchange(http.MethodGet, 200, "application/json", `{"id":"0198a2f0-0000-7000-8000-000000000001","kind":"OPEN","tags":[]}`), "$.count"},
		"多了未宣告的欄位":    {thing(`"count":2,"extra":1`), "$.extra"},
		"型別不符":        {thing(`"count":"2"`), "$.count"},
		"整數欄位帶小數":     {thing(`"count":1.5`), "$.count"},
		"低於下限":        {thing(`"count":-1`), "$.count"},
		"列舉值不在契約內":    {exchange(http.MethodGet, 200, "application/json", strings.Replace(validThing, "OPEN", "FOO", 1)), "$.kind"},
		"不可為 null":    {thing(`"count":null`), "$.count"},
		"格式不符":        {exchange(http.MethodGet, 200, "application/json", strings.Replace(validThing, "0198a2f0-0000-7000-8000-000000000001", "abc", 1)), "$.id"},
		"日期時間格式不符":    {thing(`"count":2,"at":"2026/12/19"`), "$.at"},
		"不符 pattern":  {thing(`"count":2,"code":"12345"`), "$.code"},
		"超過長度":        {thing(`"count":2,"note":"四個字元"`), "$.note"},
		"陣列超過上限":      {exchange(http.MethodGet, 200, "application/json", strings.Replace(validThing, `["a"]`, `["a","b","c"]`, 1)), "$.tags"},
		"陣列元素型別不符":    {exchange(http.MethodGet, 200, "application/json", strings.Replace(validThing, `["a"]`, `[1]`, 1)), "$.tags[0]"},
		"巢狀物件缺欄位":     {thing(`"count":2,"owner":{}`), "$.owner"},
		"成功狀態碼不在宣告內":  {exchange(http.MethodGet, 201, "application/json", validThing), "201"},
		"錯誤回應不符合任一選項": {exchange(http.MethodGet, 409, "application/problem+json", `{"status":409}`), "$"},
		"無內容卻有 body":  {exchange(http.MethodDelete, 204, "application/json", `{}`), "body"},
		"媒體型別不在契約內":   {exchange(http.MethodGet, 200, "text/plain", validThing), "text/plain"},
		"不是 JSON":     {exchange(http.MethodGet, 200, "application/json", `{`), "JSON"},
		"契約沒有這條路由": {httpx.ContractExchange{
			Route: httpx.Route{Method: http.MethodPost, Path: "/things/:thingId"}, Status: 200,
		}, "POST /things/{thingId}"},
	} {
		problems := doc.check(tc.e)
		require.NotEmpty(t, problems, name)
		require.Contains(t, strings.Join(problems, "\n"), tc.want, name)
	}
}

func headerExchange(method, path string, status int, headers map[string]string, mediaType, body string) httpx.ContractExchange {
	e := exchange(method, status, mediaType, body)
	e.Route.Path = path
	for k, v := range headers {
		e.Header.Set(k, v)
	}
	return e
}

// 契約管理的標頭只能出現在宣告它的回應上，值也要符合宣告。
func TestContractResponse_Headers(t *testing.T) {
	doc := fixtureContract(t)
	problem := `{"status":429,"code":"REQUEST_RATE_LIMITED"}`
	for name, e := range map[string]httpx.ContractExchange{
		"宣告了 session 標頭":      headerExchange(http.MethodPost, "/sessions", 201, map[string]string{"X-Oneshort-Session": "changed"}, "", ""),
		"選填的標頭可以不帶":           headerExchange(http.MethodPost, "/sessions", 201, nil, "", ""),
		"共用回應宣告的 Retry-After": headerExchange(http.MethodPost, "/sessions", 429, map[string]string{"Retry-After": "30"}, "application/problem+json", problem),
		"共用回應不帶 Retry-After":  headerExchange(http.MethodPost, "/sessions", 429, nil, "application/problem+json", problem),
		"其他標頭不受管":             headerExchange(http.MethodPost, "/sessions", 201, map[string]string{"X-Request-ID": "abc"}, "", ""),
	} {
		require.Empty(t, doc.check(e), name)
	}

	for name, tc := range map[string]struct {
		e    httpx.ContractExchange
		want string
	}{
		"沒宣告的 session 標頭":  {headerExchange(http.MethodDelete, "/things/:thingId", 204, map[string]string{"X-Oneshort-Session": "changed"}, "", ""), "X-Oneshort-Session"},
		"沒宣告的重放標頭":         {headerExchange(http.MethodDelete, "/things/:thingId", 204, map[string]string{"Idempotent-Replayed": "true"}, "", ""), "Idempotent-Replayed"},
		"default 沒宣告的等待時間": {headerExchange(http.MethodPost, "/sessions", 401, map[string]string{"Retry-After": "1"}, "application/problem+json", `{"status":401,"code":"ACCESS"}`), "Retry-After"},
		"值不在列舉內":           {headerExchange(http.MethodPost, "/sessions", 201, map[string]string{"X-Oneshort-Session": "renewed"}, "", ""), "X-Oneshort-Session"},
		"等待時間不是整數":         {headerExchange(http.MethodPost, "/sessions", 429, map[string]string{"Retry-After": "soon"}, "application/problem+json", problem), "Retry-After"},
		"等待時間低於下限":         {headerExchange(http.MethodPost, "/sessions", 429, map[string]string{"Retry-After": "0"}, "application/problem+json", problem), "Retry-After"},
		"共用回應的 body 不符":    {headerExchange(http.MethodPost, "/sessions", 429, nil, "application/problem+json", `{"status":429}`), "$"},
	} {
		problems := doc.check(tc.e)
		require.NotEmpty(t, problems, name)
		require.Contains(t, strings.Join(problems, "\n"), tc.want, name)
	}
}

// 圖片回應只核對媒體型別與 body 不是空的，不當成 JSON 解碼。
func TestContractResponse_Image(t *testing.T) {
	doc := fixtureContract(t)
	require.Empty(t, doc.check(headerExchange(http.MethodGet, "/pictures", 200, nil, "image/png", "\x89PNG")))
	require.Contains(t, strings.Join(doc.check(headerExchange(http.MethodGet, "/pictures", 200, nil, "image/gif", "GIF89a")), "\n"), "image/gif")
	require.Contains(t, strings.Join(doc.check(headerExchange(http.MethodGet, "/pictures", 200, nil, "image/png", "")), "\n"), "body")
	require.Contains(t, strings.Join(doc.check(headerExchange(http.MethodGet, "/pictures", 200, nil, "application/json", "{}")), "\n"), "application/json")
}

// 匯出器沒有產生過的關鍵字要讓核對失敗，避免驗證器默默略過新的規則。
func TestContractResponse_RejectsUnknownKeyword(t *testing.T) {
	doc := fixtureContract(t)
	problems := doc.validate(map[string]any{"$ref": "#/components/schemas/Weird"}, map[string]any{}, "$")
	require.NotEmpty(t, problems)
	require.Contains(t, problems[0], "patternProperties")
}

// 和 $ref 並列的規則或匯出器以外的格式不能默默略過。
func TestContractResponse_RejectsUnsupportedCombinations(t *testing.T) {
	doc := fixtureContract(t)
	problems := doc.validate(map[string]any{"$ref": "#/components/schemas/RefWithLimit"}, "OPEN", "$")
	require.NotEmpty(t, problems)
	require.Contains(t, problems[0], "maxLength")
	problems = doc.validate(map[string]any{"$ref": "#/components/schemas/Email"}, "a@b.c", "$")
	require.NotEmpty(t, problems)
	require.Contains(t, problems[0], "email")
}

type recordingTB struct {
	testing.TB
	errors []string
}

func (r *recordingTB) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// 綁定與回應不符都要讓所屬的測試失敗，並記錄路由已被打到。
func TestContractChecker_ReportsToTheTest(t *testing.T) {
	tb := &recordingTB{TB: t}
	checker := &ContractChecker{t: tb, doc: fixtureContract(t)}
	unbound := exchange(http.MethodGet, 200, "application/json", validThing)
	unbound.HandlerRan = true
	unbound.Route.URI = struct{ ID string }{}
	checker.CheckContract(unbound)
	require.Len(t, tb.errors, 1)
	require.Contains(t, tb.errors[0], "沒有綁定")

	checker.CheckContract(exchange(http.MethodGet, 200, "application/json", `{}`))
	require.Greater(t, len(tb.errors), 1)
	require.Contains(t, strings.Join(tb.errors[1:], "\n"), "缺少必填欄位")

	coveredMu.Lock()
	hit := covered["GET /things/{thingId}"]
	coveredMu.Unlock()
	require.True(t, hit)
}

func TestContractCoverage_ListsRoutesNotHit(t *testing.T) {
	doc := fixtureContract(t)
	hit := map[string]bool{"GET /things/{thingId}": true, "POST /sessions": true, "GET /pictures": true}
	require.Equal(t, []string{"DELETE /things/{thingId}"}, doc.uncovered(hit))
}
