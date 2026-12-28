package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/scripts/contractexport/internal/fixture"
	subfixture "github.com/tian841224/oneshort-backend/scripts/contractexport/internal/fixture/sub/fixture"
)

var repoRoot = filepath.Join("..", "..")

func fixtureInput() input {
	m := &fixture.Module{}
	return input{
		Groups: []app.ContractRouteGroup{
			{Routes: m.Routes(), Mounted: true},
			{Routes: m.HiddenRoutes()},
		},
		Ops:        []realtime.ClientOpHandler{fixture.SendOp{}},
		Events:     fixture.Events,
		ErrorCodes: []string{"PARTY_NOT_FOUND", "ACCESS_SESSION_REQUIRED"},
		FieldEnums: map[fieldRef]reflect.Type{
			{reflect.TypeFor[fixture.ItemUpdated](), "State"}:    reflect.TypeFor[fixture.Kind](),
			{reflect.TypeFor[fixture.ItemUpdated](), "Previous"}: reflect.TypeFor[fixture.Kind](),
		},
		Root: repoRoot,
	}
}

// buildJSON 產生契約並轉回一般的 JSON 值，方便以路徑取值。
func buildJSON(t *testing.T, in input) (map[string]any, []string) {
	t.Helper()
	doc, warnings, err := build(in)
	require.NoError(t, err)
	b, err := render(doc)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(b, &out))
	return out, warnings
}

// at 依序取出巢狀 JSON 物件的值。
func at(t *testing.T, v any, keys ...string) any {
	t.Helper()
	for _, k := range keys {
		m, ok := v.(map[string]any)
		require.Truef(t, ok, "取 %q 時不是物件：%v", k, v)
		v, ok = m[k]
		require.Truef(t, ok, "找不到 %q，現有：%v", k, keys)
	}
	return v
}

func schema(t *testing.T, doc map[string]any, name string) map[string]any {
	t.Helper()
	return at(t, doc, "components", "schemas", name).(map[string]any)
}

func ref(name string) map[string]any {
	return map[string]any{"$ref": "#/components/schemas/" + name}
}

func TestSchemaNames(t *testing.T) {
	cases := map[string]string{
		modulePath + "/internal/party|detailResponse":                                                  "PartyDetailResponse",
		modulePath + "/internal/party/domain|Kind":                                                     "PartyKind",
		modulePath + "/internal/identity|OnlineCharacter":                                              "IdentityOnlineCharacter",
		modulePath + "/internal/platform/realtime|ClientFrame":                                         "RealtimeClientFrame",
		modulePath + "/internal/events|ChatSender":                                                     "EventsChatSender",
		modulePath + "/internal/kernel/jobclass|ID":                                                    "JobclassID",
		modulePath + "/internal/platform/page|Page[" + modulePath + "/internal/party.summaryResponse]": "PagePartySummaryResponse",
	}
	for in, want := range cases {
		pkg, name, _ := strings.Cut(in, "|")
		got, err := schemaName(pkg, name)
		require.NoError(t, err, in)
		require.Equal(t, want, got, in)
	}
	_, err := schemaName("github.com/google/uuid", "UUID")
	require.Error(t, err, "專案外的型別不能自動命名")
}

func TestPaths(t *testing.T) {
	doc, _ := buildJSON(t, fixtureInput())
	require.Equal(t, "3.1.0", doc["openapi"])

	list := at(t, doc, "paths", "/items", "get").(map[string]any)
	require.Equal(t, "fixtureListItems", list["operationId"])
	require.Equal(t, []any{"fixture"}, list["tags"])
	require.Equal(t, "public", list["x-access"])
	require.Equal(t, ref("PageFixtureItemResponse"), at(t, list, "responses", "200", "content", "application/json", "schema"))
	require.Equal(t, ref("Problem"), at(t, list, "responses", "default", "content", "application/problem+json", "schema"))
	params := map[string]map[string]any{}
	for _, p := range list["parameters"].([]any) {
		pm := p.(map[string]any)
		require.Equal(t, "query", pm["in"])
		params[pm["name"].(string)] = pm
	}
	require.Len(t, params, 4)
	require.Equal(t, true, params["name"]["required"])
	require.Equal(t, false, params["limit"]["required"])
	require.Equal(t, map[string]any{"type": "string", "maxLength": float64(20)}, params["name"]["schema"])
	require.Equal(t, map[string]any{"type": "string", "enum": []any{"open", "closed"}}, params["kind"]["schema"], "查詢參數無法表達 null")
	require.Equal(t, map[string]any{"type": "integer", "format": "int64", "minimum": float64(1), "maximum": float64(50)}, params["limit"]["schema"])

	create := at(t, doc, "paths", "/items", "post").(map[string]any)
	require.Equal(t, true, at(t, create, "requestBody", "required"))
	require.Equal(t, ref("FixtureCreateRequest"), at(t, create, "requestBody", "content", "application/json", "schema"))
	require.Equal(t, ref("FixtureItemResponse"), at(t, create, "responses", "201", "content", "application/json", "schema"))
	require.Equal(t, "已建立", at(t, create, "responses", "201", "description"), "說明用繁體中文")
	require.NotContains(t, at(t, create, "responses"), "200")

	update := at(t, doc, "paths", "/items/{itemId}", "patch").(map[string]any)
	p := update["parameters"].([]any)[0].(map[string]any)
	require.Equal(t, map[string]any{"name": "itemId", "in": "path", "required": true, "schema": map[string]any{"type": "string", "format": "uuid"}}, p)
	require.Equal(t, map[string]any{"anyOf": []any{ref("Problem"), ref("FixtureConflictProblem")}},
		at(t, update, "responses", "409", "content", "application/problem+json", "schema"))

	del := at(t, doc, "paths", "/items/{itemId}/tags/{tag}", "delete").(map[string]any)
	require.Equal(t, "成功，無內容", at(t, del, "responses", "204", "description"))
	require.NotContains(t, at(t, del, "responses", "204"), "content")
	var pathParams []any
	for _, p := range del["parameters"].([]any) {
		if p.(map[string]any)["in"] == "path" {
			pathParams = append(pathParams, p)
		}
	}
	require.Len(t, pathParams, 2, "沒有 URI struct 時路徑參數由 Path 推導")
	require.NotContains(t, del, "requestBody")

	put := at(t, doc, "paths", "/primary", "put").(map[string]any)
	require.Contains(t, at(t, put, "responses"), "200")
	require.Contains(t, at(t, put, "responses"), "201")

	ping := at(t, doc, "paths", "/items/{itemId}/pings", "post").(map[string]any)
	require.NotContains(t, ping, "requestBody", "NoBody 不輸出 requestBody")

	require.Equal(t, false, at(t, doc, "paths", "/hidden", "get", "x-oneshort-mounted"))
	require.NotContains(t, list, "x-oneshort-mounted")
}

func TestHeaders(t *testing.T) {
	doc, _ := buildJSON(t, fixtureInput())
	idemParam := map[string]any{"$ref": "#/components/parameters/IdempotencyKey"}
	replayed := map[string]any{"$ref": "#/components/headers/IdempotentReplayed"}

	key := at(t, doc, "components", "parameters", "IdempotencyKey").(map[string]any)
	require.Equal(t, "Idempotency-Key", key["name"])
	require.Equal(t, "header", key["in"])
	require.Equal(t, false, key["required"])
	require.Equal(t, map[string]any{"type": "string", "format": "uuid"}, key["schema"])
	require.Equal(t, map[string]any{"type": "string", "enum": []any{"true"}}, at(t, doc, "components", "headers", "IdempotentReplayed", "schema"))
	require.Equal(t, map[string]any{"type": "string", "enum": []any{"changed"}}, at(t, doc, "components", "headers", "SessionChanged", "schema"))
	require.Equal(t, map[string]any{"type": "integer", "minimum": float64(1)}, at(t, doc, "components", "headers", "RetryAfter", "schema"))
	retryAfter := map[string]any{"$ref": "#/components/headers/RetryAfter"}
	for _, name := range []string{"TooManyRequests", "ServiceUnavailable"} {
		resp := at(t, doc, "components", "responses", name).(map[string]any)
		require.Equal(t, map[string]any{"Retry-After": retryAfter}, resp["headers"], name)
		require.Equal(t, ref("Problem"), at(t, resp, "content", "application/problem+json", "schema"), name)
		resp = at(t, doc, "components", "responses", "Idempotent"+name).(map[string]any)
		require.Equal(t, map[string]any{"Retry-After": retryAfter, "Idempotent-Replayed": replayed}, resp["headers"], name)
		require.Equal(t, ref("Problem"), at(t, resp, "content", "application/problem+json", "schema"), name)
	}

	create := at(t, doc, "paths", "/items", "post").(map[string]any)
	require.Contains(t, create["parameters"], idemParam, "有 session 的寫入接受冪等鍵")
	require.Equal(t, map[string]any{"Idempotent-Replayed": replayed}, at(t, create, "responses", "201", "headers"))
	del := at(t, doc, "paths", "/items/{itemId}/tags/{tag}", "delete").(map[string]any)
	require.Contains(t, del["parameters"], idemParam, "DELETE 也接受冪等鍵")
	require.Equal(t, map[string]any{"Idempotent-Replayed": replayed}, at(t, del, "responses", "204", "headers"))
	update := at(t, doc, "paths", "/items/{itemId}", "patch").(map[string]any)
	require.Equal(t, map[string]any{"Idempotent-Replayed": replayed}, at(t, update, "responses", "409", "headers"),
		"交易 commit 後回的錯誤也會重放")
	require.Equal(t, map[string]any{"Idempotent-Replayed": replayed}, at(t, update, "responses", "default", "headers"))

	list := at(t, doc, "paths", "/items", "get").(map[string]any)
	require.NotContains(t, list["parameters"], idemParam, "讀取不接受冪等鍵")
	require.NotContains(t, at(t, list, "responses", "200"), "headers")
	require.NotContains(t, at(t, list, "responses", "default"), "headers")

	session := at(t, doc, "paths", "/sessions", "post").(map[string]any)
	require.NotContains(t, session, "parameters", "依 IP 限流的公開寫入不接受冪等鍵")
	require.Equal(t, map[string]any{"X-Oneshort-Session": map[string]any{"$ref": "#/components/headers/SessionChanged"}},
		at(t, session, "responses", "201", "headers"))

	for _, op := range []map[string]any{list, session} {
		require.Equal(t, map[string]any{"$ref": "#/components/responses/TooManyRequests"}, at(t, op, "responses", "429"))
		require.Equal(t, map[string]any{"$ref": "#/components/responses/ServiceUnavailable"}, at(t, op, "responses", "503"))
	}
	for _, op := range []map[string]any{create, del, update} {
		require.Equal(t, map[string]any{"$ref": "#/components/responses/IdempotentTooManyRequests"}, at(t, op, "responses", "429"))
		require.Equal(t, map[string]any{"$ref": "#/components/responses/IdempotentServiceUnavailable"}, at(t, op, "responses", "503"))
	}
}

func TestImageResponse(t *testing.T) {
	doc, _ := buildJSON(t, fixtureInput())
	binary := map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}}
	require.Equal(t, map[string]any{"image/png": binary, "image/jpeg": binary, "image/gif": binary, "image/webp": binary},
		at(t, doc, "paths", "/items/{itemId}/picture", "get", "responses", "200", "content"))
}

func TestHeaders_RejectsOwnRetryResponses(t *testing.T) {
	for _, st := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		in := fixtureInput()
		routes := slices.Clone(in.Groups[0].Routes)
		routes[0].Errors = map[int]any{st: httpx.Problem{}}
		in.Groups[0].Routes = routes
		_, _, err := build(in)
		require.ErrorContains(t, err, "共用回應", st)
	}
}

func TestContractTag_Parse(t *testing.T) {
	r, err := parseContract("nonnull,minLength=1,maxLength=64,pattern=^a,b$")
	require.NoError(t, err)
	require.True(t, r.nonNull)
	require.Equal(t, "^a,b$", r.pattern)
	require.Equal(t, map[string]int{"minLength": 1, "maxLength": 64}, r.bounds)

	for _, tag := range []string{
		"maxlength=3", "maxLength=", "maxLength=x", "maxLength=-1", "maxLength=3,maxLength=4", "pattern=", "nonnull,", "foo",
	} {
		_, err := parseContract(tag)
		require.Error(t, err, tag)
	}
}

func TestContractTag_RejectsMismatchedKinds(t *testing.T) {
	type wrongKinds struct {
		LengthOnInt  int      `json:"a" contract:"maxLength=3"`
		RangeOnText  string   `json:"b" contract:"maximum=3"`
		ItemsOnText  string   `json:"c" contract:"maxItems=3"`
		LengthOnList []string `json:"d" contract:"maxLength=3"`
	}
	type bothSources struct {
		Name string `json:"name" binding:"max=20" contract:"maxLength=20"`
	}
	type onReference struct {
		Kind fixture.Kind `json:"kind" contract:"maxLength=3"`
	}
	for _, typ := range []reflect.Type{reflect.TypeFor[wrongKinds](), reflect.TypeFor[bothSources](), reflect.TypeFor[onReference]()} {
		g := newGenerator(repoRoot)
		for _, f := range mustFields(t, typ) {
			_, _, err := g.fieldSchema(f, modeRequest)
			require.Error(t, err, "%s.%s", typ, f.goName)
		}
	}

	type complementary struct {
		Title string `json:"title" binding:"required,max=128" contract:"minLength=1"`
	}
	g := newGenerator(repoRoot)
	s, _, err := g.fieldSchema(mustFields(t, reflect.TypeFor[complementary]())[0], modeRequest)
	require.NoError(t, err, "binding 與 contract 寫不同的界線可以並存")
	require.Equal(t, object{"type": "string", "minLength": float64(1), "maxLength": float64(128)}, s)
}

func mustFields(t *testing.T, typ reflect.Type) []field {
	t.Helper()
	fields, err := structFields(typ, "json")
	require.NoError(t, err)
	return fields
}

func TestSchemas(t *testing.T) {
	doc, warnings := buildJSON(t, fixtureInput())

	create := schema(t, doc, "FixtureCreateRequest")
	require.Equal(t, []any{"kind", "name"}, create["required"], "請求只有 binding:\"required\" 才必填")
	props := create["properties"].(map[string]any)
	require.Equal(t, map[string]any{"type": "string", "maxLength": float64(20)}, props["name"], "必填的指標不可為 null")
	require.Equal(t, ref("FixtureKind"), props["kind"])
	require.Equal(t, map[string]any{"anyOf": []any{ref("FixtureLevel"), map[string]any{"type": "null"}}}, props["level"])
	require.Equal(t, map[string]any{"type": "string", "x-binding": "startswith=x"}, props["note"])
	require.Equal(t, map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": float64(3)}, props["tags"])
	require.Equal(t, map[string]any{}, props["extra"])
	require.Equal(t, map[string]any{"type": "array", "items": ref("FixtureSpecRequest"), "x-binding": "dive,required"}, props["specs"],
		"dive,required 的元素不可為 null")
	require.Equal(t, map[string]any{"anyOf": []any{map[string]any{"type": "string", "enum": []any{"a", "b"}}, map[string]any{"type": "null"}}}, props["status"],
		"有 enum 的可 null 欄位要讓 null 通過")
	require.NotContains(t, props, "internal")
	require.Equal(t, map[string]any{"type": []any{"string", "null"}, "pattern": "^[0-9]{1,4}$"}, props["code"], "contract tag 的 pattern 原樣輸出")
	require.Equal(t, map[string]any{"type": []any{"integer", "null"}, "format": "int64", "minimum": float64(1), "maximum": float64(6), "description": "只有一般項目會檢查"},
		props["count"], "可為 null 的數字也套用上下限")
	require.Equal(t, map[string]any{"type": "array", "items": map[string]any{"type": "integer", "format": "int32"}, "minItems": float64(1), "maxItems": float64(64)}, props["ids"])
	require.Equal(t, map[string]any{"type": "string", "maxLength": float64(2000), "pattern": "^[^,]*$"}, props["body"], "pattern 放最後，regex 可以含逗號")

	require.Equal(t, map[string]any{"type": "string", "enum": []any{"open", "closed"}}, schema(t, doc, "FixtureKind"))
	require.Equal(t, map[string]any{"type": "integer", "format": "int32", "enum": []any{float64(1), float64(2)}}, schema(t, doc, "FixtureLevel"))
	require.Contains(t, warnings, "fixture.Loose 找不到具型別常數，只輸出底層型別")

	update := schema(t, doc, "FixtureUpdateRequest")
	require.NotContains(t, update, "required", "opt.Optional 不列為必填")
	require.Equal(t, map[string]any{"type": []any{"string", "null"}}, at(t, update, "properties", "name"))
	require.Equal(t, map[string]any{"type": "string", "minLength": float64(1), "maxLength": float64(64), "description": "去掉前後空白後不能是空的"},
		at(t, update, "properties", "title"), "contract:\"nonnull\" 的 opt.Optional 不可為 null，上下限與說明寫在同一層")

	item := schema(t, doc, "FixtureItemResponse")
	require.Equal(t, []any{"anonymous", "big_id", "created_at", "id", "kind", "labels", "loose", "name", "owner"}, item["required"],
		"回應中沒有 omitempty／omitzero 的欄位必填，嵌入欄位攤平")
	ip := item["properties"].(map[string]any)
	require.Equal(t, map[string]any{"type": "string", "description": "顯示名稱"}, ip["name"], "回應欄位也輸出說明")
	require.Equal(t, map[string]any{"$ref": "#/components/schemas/FixtureKind", "description": "項目種類"}, ip["kind"], "引用型別的說明與 $ref 並列")
	require.Equal(t, map[string]any{"type": "string", "format": "uuid"}, ip["id"])
	require.Equal(t, map[string]any{"type": "string", "format": "date-time"}, ip["created_at"])
	require.Equal(t, map[string]any{"type": "string"}, ip["loose"])
	require.Equal(t, map[string]any{"anyOf": []any{ref("FixtureOwnerResponse"), map[string]any{"type": "null"}}}, ip["owner"])
	require.Equal(t, map[string]any{"type": []any{"string", "null"}}, ip["note"])
	require.Equal(t, map[string]any{"type": "string"}, ip["big_id"], ",string 選項輸出字串")
	require.Equal(t, map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}}, ip["labels"])
	require.NotContains(t, ip, "Skipped")
	require.NotContains(t, ip, "-")
	require.Equal(t, map[string]any{"type": "object", "required": []any{"count"}, "properties": map[string]any{"count": map[string]any{"type": "integer", "format": "int64"}}}, ip["anonymous"])

	pg := schema(t, doc, "PageFixtureItemResponse")
	require.Equal(t, map[string]any{"type": "array", "items": ref("FixtureItemResponse")}, at(t, pg, "properties", "items"))

	conflict := schema(t, doc, "FixtureConflictProblem")
	require.Contains(t, conflict["properties"], "code", "嵌入的 Problem 欄位攤平")
	require.Equal(t, ref("ErrorCode"), at(t, conflict, "properties", "code"))
	require.Equal(t, ref("ErrorCode"), at(t, schema(t, doc, "Problem"), "properties", "code"))
	require.Equal(t, map[string]any{"type": "string", "enum": []any{"ACCESS_SESSION_REQUIRED", "PARTY_NOT_FOUND"}}, schema(t, doc, "ErrorCode"))
}

func TestRealtime(t *testing.T) {
	doc, _ := buildJSON(t, fixtureInput())

	ev := schema(t, doc, "RealtimeEvent")
	require.Equal(t, "type", at(t, ev, "discriminator", "propertyName"))
	require.Equal(t, map[string]any{
		"item.updated":     "#/components/schemas/ItemUpdatedEvent",
		"system.refreshed": "#/components/schemas/SystemRefreshedEvent",
	}, at(t, ev, "discriminator", "mapping"))
	require.Equal(t, []any{ref("ItemUpdatedEvent"), ref("SystemRefreshedEvent")}, ev["oneOf"])
	v := schema(t, doc, "ItemUpdatedEvent")
	require.Equal(t, []any{"data", "id", "room", "ts", "type"}, v["required"])
	require.Equal(t, map[string]any{"type": "string", "const": "item.updated"}, at(t, v, "properties", "type"))
	require.Equal(t, ref("FixtureItemUpdated"), at(t, v, "properties", "data"))
	data := schema(t, doc, "FixtureItemUpdated")["properties"].(map[string]any)
	require.Equal(t, ref("FixtureKind"), data["state"], "登記的字串欄位引用列舉元件")
	require.Equal(t, map[string]any{"anyOf": []any{ref("FixtureKind"), map[string]any{"type": "null"}}}, data["previous"], "指標欄位仍可為 null")
	require.Equal(t, map[string]any{"type": "object", "properties": map[string]any{}}, at(t, schema(t, doc, "SystemRefreshedEvent"), "properties", "data"))

	op := schema(t, doc, "RealtimeClientOp")
	require.Equal(t, "op", at(t, op, "discriminator", "propertyName"))
	require.Equal(t, []any{ref("RealtimeItemSendOp"), ref("RealtimeSubscribeOp"), ref("RealtimeUnsubscribeOp")}, op["oneOf"])
	send := schema(t, doc, "RealtimeItemSendOp")["allOf"].([]any)
	require.Equal(t, ref("RealtimeClientFrame"), send[0])
	require.Equal(t, ref("FixtureSendRequest"), send[1])
	require.Equal(t, map[string]any{"type": "string", "const": "item.send"}, at(t, send[2], "properties", "op"))
	ack := schema(t, doc, "RealtimeItemSendAck")["allOf"].([]any)
	require.Equal(t, ref("RealtimeAckFrame"), ack[0])
	require.Equal(t, ref("FixtureSendAck"), at(t, ack[1], "properties", "data"))
	require.NotContains(t, ack[1], "required", "操作沒有結果時 ack 不帶 data")
	require.Equal(t, ref("ErrorCode"), at(t, schema(t, doc, "RealtimeErrorFrame"), "properties", "code"))
}

func TestBuildFailures(t *testing.T) {
	route := func(r httpx.Route) input {
		in := fixtureInput()
		r.Handler = fixtureHandler()
		r.Access = httpx.AccessPublic
		in.Groups = []app.ContractRouteGroup{{Routes: []httpx.Route{r}, Mounted: true}}
		return in
	}
	noAck := fixtureInput()
	noAck.Ops = []realtime.ClientOpHandler{noAckOp{}}
	collide := fixtureInput()
	collide.Events = map[string]any{"fixture.ping": fixture.PingEvent{}}
	type uriOnly struct {
		ID string `uri:"id"`
	}
	type withMarshaler struct {
		T marshaler `json:"t"`
	}
	type withMode struct {
		M fixture.Mode `json:"m"`
	}
	type shared struct {
		A string `json:"a"`
	}
	type twoKinds struct {
		A fixture.Kind    `json:"a"`
		B subfixture.Kind `json:"b"`
	}
	type withOptional struct {
		O opt.Optional[string] `json:"o"`
	}
	type optionalQuery struct {
		O opt.Optional[string] `form:"o"`
	}
	type badContractTag struct {
		A string `json:"a" contract:"bogus"`
	}
	type nonNullPointer struct {
		A *string `json:"a" contract:"nonnull"`
	}
	type patternOnInt struct {
		A int `json:"a" contract:"pattern=^1$"`
	}
	type unusedPayload struct {
		State string `json:"state"`
	}
	enums := func(ref fieldRef, target reflect.Type) input {
		in := fixtureInput()
		in.FieldEnums = map[fieldRef]reflect.Type{ref: target}
		return in
	}
	type notice struct {
		Type fixture.Kind    `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	type noticeWithoutData struct {
		Type fixture.Kind `json:"type"`
	}
	type noticeWithoutEnum struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	union := func(r httpx.Route, t reflect.Type, types ...string) input {
		in := route(r)
		payloads := map[string]any{}
		for _, typ := range types {
			payloads[typ] = fixture.PingEvent{}
		}
		in.DataUnions = map[reflect.Type]map[string]any{t: payloads}
		return in
	}
	get := func(response any) httpx.Route {
		return httpx.Route{Method: http.MethodGet, Path: "/x", Response: response}
	}
	kind := reflect.TypeFor[fixture.Kind]()
	item := reflect.TypeFor[fixture.ItemUpdated]()
	cases := map[string]struct {
		in   input
		want string
	}{
		"缺 Response":                 {route(httpx.Route{Method: http.MethodGet, Path: "/x"}), "未宣告 Response"},
		"POST 缺 Request":             {route(httpx.Route{Method: http.MethodPost, Path: "/x", Response: httpx.NoContent{}}), "未宣告 Request"},
		"GET 宣告 Request":             {route(httpx.Route{Method: http.MethodGet, Path: "/x", Request: httpx.NoBody{}, Response: httpx.NoContent{}}), "不宣告 Request"},
		"URI 欄位不在路徑":                 {route(httpx.Route{Method: http.MethodGet, Path: "/x", URI: uriOnly{}, Response: httpx.NoContent{}}), "URI 欄位 id 不在路徑中"},
		"未登記的 Marshaler":             {route(httpx.Route{Method: http.MethodGet, Path: "/x", Response: withMarshaler{}}), "有自訂 JSON 編碼"},
		"專案外的具名型別":                   {route(httpx.Route{Method: http.MethodGet, Path: "/x", Response: http.Cookie{}}), "不在本專案"},
		"Status 與 Statuses":          {route(httpx.Route{Method: http.MethodGet, Path: "/x", Response: httpx.NoContent{}, Status: 200, Statuses: []int{200}}), "只能擇一"},
		"換發條件未宣告身分變更":                {route(httpx.Route{Method: http.MethodGet, Path: "/x", Response: httpx.NoContent{}, SessionChangedStatus: 204}), "須啟用 SessionChanged"},
		"封禁未宣告身分變更":                  {route(httpx.Route{Method: http.MethodGet, Path: "/x", Response: httpx.NoContent{}, SessionClearedOnForbidden: true}), "須啟用 SessionChanged"},
		"封禁回應重複":                     {route(httpx.Route{Method: http.MethodGet, Path: "/x", Response: httpx.NoContent{}, SessionChanged: true, SessionClearedOnForbidden: true, Errors: map[int]any{403: httpx.Problem{}}}), "不能另外宣告 403"},
		"換發條件不在成功回應":                 {route(httpx.Route{Method: http.MethodGet, Path: "/x", Response: httpx.NoContent{}, SessionChanged: true, SessionChangedStatus: 200}), "須指定已宣告的成功狀態碼"},
		"WebSocket 操作未宣告 ack":        {noAck, "未宣告 ack 型別"},
		"iota 列舉":                    {route(httpx.Route{Method: http.MethodGet, Path: "/x", Response: withMode{}}), "iota"},
		"成功狀態碼不在 2xx":                {route(httpx.Route{Method: http.MethodGet, Path: "/x", Response: httpx.NoContent{}, Status: 302}), "不在 2xx"},
		"錯誤回應狀態碼小於 400":              {route(httpx.Route{Method: http.MethodGet, Path: "/x", Response: httpx.NoContent{}, Errors: map[int]any{302: httpx.Problem{}}}), "不是錯誤狀態碼"},
		"兩個型別同名":                     {route(httpx.Route{Method: http.MethodGet, Path: "/x", Response: twoKinds{}}), "同時對應"},
		"回應使用 opt.Optional":          {route(httpx.Route{Method: http.MethodGet, Path: "/x", Response: withOptional{}}), "opt.Optional 只能用在請求 body"},
		"查詢參數使用 opt.Optional":        {route(httpx.Route{Method: http.MethodGet, Path: "/x", Query: optionalQuery{}, Response: httpx.NoContent{}}), "opt.Optional 只能用在請求 body"},
		"同一型別用於請求與回應":                {route(httpx.Route{Method: http.MethodPost, Path: "/x", Request: shared{}, Response: shared{}}), "同時用於請求與回應"},
		"組出的名稱與型別同名":                 {collide, "FixturePingEvent"},
		"不認得的 contract tag":          {route(httpx.Route{Method: http.MethodGet, Path: "/x", Response: badContractTag{}}), "contract tag"},
		"nonnull 用在 opt.Optional 以外": {route(httpx.Route{Method: http.MethodPost, Path: "/x", Request: nonNullPointer{}, Response: httpx.NoContent{}}), "nonnull 只能用在 opt.Optional"},
		"pattern 用在字串以外":             {route(httpx.Route{Method: http.MethodGet, Path: "/x", Response: patternOnInt{}}), "pattern 只能用在字串"},
		"登記的欄位不存在":                   {enums(fieldRef{item, "Missing"}, kind), "找不到欄位 Missing"},
		"登記的欄位沒有輸出":                  {enums(fieldRef{reflect.TypeFor[unusedPayload](), "State"}, kind), "沒有輸出到契約"},
		"登記的列舉底層型別不同":                {enums(fieldRef{item, "Revision"}, kind), "底層型別不同"},
		"登記的目標不是具名列舉":                {enums(fieldRef{item, "State"}, reflect.TypeFor[string]()), "不是具名的字串或整數型別"},
		"聯集漏登記一個類型":                  {union(get(notice{}), reflect.TypeFor[notice](), "open"), "類型 closed 沒有登記 data"},
		"聯集登記了不存在的類型":                {union(get(notice{}), reflect.TypeFor[notice](), "open", "closed", "other"), "other 不是 type 的列舉值"},
		"聯集的 type 不是列舉":              {union(get(noticeWithoutEnum{}), reflect.TypeFor[noticeWithoutEnum](), "open"), "type 欄位不是列舉"},
		"聯集沒有 data 欄位":               {union(get(noticeWithoutData{}), reflect.TypeFor[noticeWithoutData](), "open", "closed"), "沒有 data 欄位"},
		"聯集登記的型別沒有輸出":                {union(get(httpx.NoContent{}), reflect.TypeFor[notice](), "open", "closed"), "沒有輸出到契約"},
		"聯集用在請求": {union(httpx.Route{Method: http.MethodPost, Path: "/x", Request: notice{}, Response: httpx.NoContent{}},
			reflect.TypeFor[notice](), "open", "closed"), "只能用在回應"},
	}
	for name, c := range cases {
		_, _, err := build(c.in)
		require.ErrorContains(t, err, c.want, name)
	}

	dupOp := fixtureInput()
	m := &fixture.Module{}
	dupOp.Groups = append(dupOp.Groups, app.ContractRouteGroup{Routes: m.Routes()[:1], Mounted: true})
	_, _, err := build(dupOp)
	require.ErrorContains(t, err, "operationId fixtureListItems 重複", "同一個 handler 不能輸出兩次")

	dupPath := fixtureInput()
	hidden := m.HiddenRoutes()[0]
	hidden.Path = "/items"
	dupPath.Groups = []app.ContractRouteGroup{{Routes: m.Routes(), Mounted: true}, {Routes: []httpx.Route{hidden}}}
	_, _, err = build(dupPath)
	require.ErrorContains(t, err, "路由重複", "不同 handler 宣告相同的方法與路徑")
}

// 匯出器先組出某個名稱後，型別再產生同名 schema 也要失敗。
func TestComposedNameReserved(t *testing.T) {
	g := newGenerator(repoRoot)
	require.NoError(t, g.putSchema("FixtureKind", object{}))
	_, err := g.schema(reflect.TypeFor[fixture.Kind](), modeResponse)
	require.ErrorContains(t, err, "已被匯出器組出的 schema 使用")
}

type noAckOp struct{ fixture.SendOp }

func (noAckOp) Contract() (request, ack any) { return struct{}{}, nil }

type marshaler struct{}

func (marshaler) MarshalJSON() ([]byte, error) { return []byte(`1`), nil }

func fixtureHandler() httpx.HandlerFunc { return (&fixture.Module{}).Routes()[0].Handler }

// check 模式在契約檔過期或不存在時失敗，與程式碼一致時通過。
func TestRunCheck(t *testing.T) {
	out := filepath.Join(t.TempDir(), "openapi.json")
	require.ErrorContains(t, run(repoRoot, out, true), "先執行 make contract", "檔案不存在")
	require.NoError(t, run(repoRoot, out, false))
	require.NoError(t, run(repoRoot, out, true))
	require.NoError(t, os.WriteFile(out, []byte("{}\n"), 0o600))
	require.ErrorContains(t, run(repoRoot, out, true), "執行 make contract 後提交", "內容過期")
}

// TestProjectContract 以專案實際的路由、事件與錯誤碼產生契約：每條路由都要宣告型別，
// 並抽查即時事件、chat.send、錯誤回應、查詢參數、必填欄位與未掛載路由的輸出。
func TestProjectContract(t *testing.T) {
	in, err := projectInput(repoRoot)
	require.NoError(t, err)
	doc, _ := buildJSON(t, in)

	ev := schema(t, doc, "RealtimeEvent")
	mapping := at(t, ev, "discriminator", "mapping").(map[string]any)
	require.Contains(t, mapping, "system.resync")
	require.Contains(t, mapping, "subscription.revoked")
	require.Contains(t, schema(t, doc, "ErrorCode")["enum"], "SYSTEM_SHUTTING_DOWN")

	send := schema(t, doc, "RealtimeChatSendOp")["allOf"].([]any)
	req := schema(t, doc, "MessagingSendChatRequest")
	require.Equal(t, []any{"client_msg_id", "room"}, req["required"], "chat.send 一定要帶房間與識別碼")
	require.Equal(t, ref("MessagingSendChatRequest"), send[1])
	for _, f := range []string{"client_msg_id", "body", "body_html"} {
		require.Contains(t, req["properties"], f)
	}
	for _, name := range []string{"body", "body_html"} {
		field := at(t, req, "properties", name).(map[string]any)
		require.Equal(t, "string", field["type"])
		require.NotContains(t, field, "maxLength", "聊天長度依去除空白或清洗後的內容判斷，不能限制原字串")
	}
	require.Contains(t, at(t, req, "properties", "body", "description"), "去掉前後空白後最多 2000 字")
	htmlRule := at(t, req, "properties", "body_html", "description")
	require.Contains(t, htmlRule, "清洗後的 HTML 最多 20000 字")
	require.Contains(t, htmlRule, "可見文字 1–10000 字")
	ackData := at(t, schema(t, doc, "RealtimeChatSendAck")["allOf"].([]any)[1], "properties", "data")
	require.Equal(t, ref("MessagingMessageAck"), ackData)
	require.Contains(t, schema(t, doc, "MessagingMessageAck")["properties"], "message_id")
	require.Contains(t, schema(t, doc, "MessagingMessageAck")["properties"], "created_at")

	require.Equal(t, true, at(t, doc, "paths", "/dev/sessions", "post", "x-oneshort-dev"))
	require.Contains(t, schema(t, doc, "PartyKind"), "enum")
	require.Contains(t, schema(t, doc, "ErrorCode")["enum"], "IDENTITY_DISCORD_TAKEN")
	require.NotContains(t, at(t, doc, "paths"), "/media/previews")
	for _, name := range []string{"IdentityMeCurrentCharacter", "IdentityCharacterResponse"} {
		owner := schema(t, doc, name)
		for _, field := range []string{"icon_version", "player_code"} {
			require.Contains(t, owner["required"], field)
			require.ElementsMatch(t, []any{"string", "null"}, at(t, owner, "properties", field, "type"))
		}
	}
	quickReq := schema(t, doc, "IdentityQuickLoginRequest")
	require.ElementsMatch(t, []any{"intent", "account_name", "pin"}, quickReq["required"])
	require.Equal(t, "#/components/schemas/IdentityQuickLoginIntent", at(t, quickReq, "properties", "intent", "$ref"))
	require.ElementsMatch(t, []any{"register", "login"}, schema(t, doc, "IdentityQuickLoginIntent")["enum"])
	callback := at(t, doc, "paths", "/auth/discord/callback", "get", "responses")
	require.Contains(t, at(t, callback, "200", "headers"), httpx.SessionChangedHeader)
	require.NotContains(t, at(t, callback, "202"), "headers", "尚未完成升級，不應換發 session")
	confirm := at(t, doc, "paths", "/auth/discord/upgrade", "post")
	require.Contains(t, at(t, confirm, "responses", "200", "headers"), httpx.SessionChangedHeader)
	require.NotContains(t, confirm, "parameters", "確認升級不接受冪等重放")
	for _, responses := range []any{callback, at(t, confirm, "responses")} {
		require.Equal(t, "#/components/headers/SessionChanged", at(t, responses, "403", "headers", httpx.SessionChangedHeader, "$ref"))
		require.Equal(t, ref("Problem"), at(t, responses, "403", "content", "application/problem+json", "schema"))
	}
	var accountNameSchemas []string
	for key, value := range at(t, doc, "components", "schemas").(map[string]any) {
		component, _ := value.(map[string]any)
		fields, _ := component["properties"].(map[string]any)
		if _, ok := fields["account_name"]; ok {
			accountNameSchemas = append(accountNameSchemas, key)
		}
	}
	require.ElementsMatch(t, []string{
		"IdentityQuickLoginRequest", "IdentityQuickLoginStatusResponse", "IdentityUpdatePINRequest",
		"IdentityDevSessionRequest", "IdentityOwnAccount",
	}, accountNameSchemas, "註冊帳號只供輸入與本人查看")
	for _, name := range []string{
		"IdentityCharacterItem", "IdentityOnlineCharacter",
		"PartyLeaderResponse", "PartyMemberCharacterResponse", "PartyPreviewMember", "PartyGuildScheduleItem",
		"GuildMemberResponse", "GuildPendingRequestItem", "GuildCharacterPreference", "GuildMatchCandidate",
		"MessagingActorProfile", "EventsChatSender", "EventsNotificationActor", "EventsCharacterUpdated",
	} {
		character := schema(t, doc, name)
		require.Contains(t, character["required"], "player_code", name)
		require.ElementsMatch(t, []any{"string", "null"}, at(t, character, "properties", "player_code", "type"), name)
	}
	require.NotContains(t, schema(t, doc, "ErrorCode")["enum"], "IDENTITY_MERGE_REQUIRED")
	require.NotContains(t, at(t, doc, "paths"), "/me/account-merges")
	require.Equal(t, false, at(t, doc, "paths", "/stats/summary", "get", "x-oneshort-mounted"))
	require.Equal(t, ref("ErrorCode"), at(t, schema(t, doc, "Problem"), "properties", "code"),
		"錯誤回應的 code 一律引用錯誤碼列舉")

	var names []any
	for _, p := range at(t, doc, "paths", "/parties", "get", "parameters").([]any) {
		names = append(names, p.(map[string]any)["name"])
	}
	require.ElementsMatch(t, []any{"limit", "cursor", "mine", "guild_id", "status", "kind", "type", "time_scope", "target", "job_class_id", "level"}, names,
		"GET /parties 的查詢參數名與 form tag 一致")
	require.Equal(t, []any{"kind", "leader_character_id", "scope", "type"}, schema(t, doc, "PartyCreatePartyRequest")["required"],
		"建立隊伍請求只有 binding:\"required\" 的欄位必填")
}

// TestProjectContract_NotificationData 確認通知列表項目與 notification.created 都依 type 區分 data，
// 每種通知的欄位、必填與列舉值符合對外約定，名稱欄位是選填。
func TestProjectContract_NotificationData(t *testing.T) {
	in, err := projectInput(repoRoot)
	require.NoError(t, err)
	doc, _ := buildJSON(t, in)

	id := map[string]any{"type": "string", "format": "uuid"}
	ids := map[string]any{"type": "array", "items": id}
	enum := func(values ...any) map[string]any { return map[string]any{"type": "string", "enum": values} }
	cancelReasons := enum("ACCEPTED_ELSEWHERE", "NO_COMPATIBLE_SLOT", "REMOVED_BY_EDIT", "SETTINGS_CHANGED", "PARTY_CLOSED", "GUILD_LEFT")
	leaveReasons := enum("LEFT", "KICKED", "REMOVED_BY_EDIT", "GUILD_LEFT", "GUEST_EXPIRED")
	application := map[string]any{"party_id": id, "application_id": id}
	want := map[string]map[string]any{
		"party.application_created":        application,
		"party.application_accepted":       application,
		"party.application_rejected":       application,
		"party.application_auto_cancelled": {"party_id": id, "application_id": id, "reason": cancelReasons},
		"party.member_joined":              {"party_id": id, "character_id": id},
		"party.member_kicked":              {"party_id": id, "character_id": id},
		"party.member_left":                {"party_id": id, "character_ids": ids, "reason": leaveReasons},
		"party.member_removed":             {"party_id": id, "character_ids": ids, "reason": enum("REMOVED_BY_EDIT")},
		"party.closed":                     {"party_id": id, "close_reason": schema(t, doc, "PartyCloseReason")},
		"party.idle_warning":               {"party_id": id, "stage": schema(t, doc, "PartyIdleStage")},
		"guild.join_request_reviewed": {
			"guild_id": id, "request_id": id, "status": schema(t, doc, "GuildJoinRequestDecision"), "reason": map[string]any{"type": []any{"string", "null"}},
		},
	}
	// resolved 展開 $ref 並去掉說明，讓欄位可以直接比對內容。
	resolved := func(v any) map[string]any {
		s := maps.Clone(v.(map[string]any))
		if name, ok := s["$ref"].(string); ok {
			s = maps.Clone(schema(t, doc, strings.TrimPrefix(name, "#/components/schemas/")))
		}
		delete(s, "description")
		return s
	}

	for union, fixed := range map[string][]any{
		"MessagingNotificationItem": {"actor", "created_at", "data", "id", "read_at", "type"},
		"EventsNotificationCreated": {"actor", "created_at", "data", "notification_id", "type"},
	} {
		s := schema(t, doc, union)
		require.Equal(t, "type", at(t, s, "discriminator", "propertyName"), union)
		mapping := at(t, s, "discriminator", "mapping").(map[string]any)
		require.ElementsMatch(t, slices.Collect(maps.Keys(want)), slices.Collect(maps.Keys(mapping)), union)
		require.Len(t, s["oneOf"], len(want), union)
		for typ, fields := range want {
			name := strings.TrimPrefix(mapping[typ].(string), "#/components/schemas/")
			require.Contains(t, s["oneOf"], ref(name), typ)
			variant := schema(t, doc, name)
			require.Equal(t, fixed, variant["required"], typ)
			require.Equal(t, map[string]any{"type": "string", "const": typ}, at(t, variant, "properties", "type"), typ)

			data := resolved(at(t, variant, "properties", "data"))
			require.ElementsMatch(t, slices.Collect(maps.Keys(fields)), data["required"], "%s 除名稱外都必填", typ)
			title := "party_title"
			if typ == "guild.join_request_reviewed" {
				title = "guild_name"
			}
			got := data["properties"].(map[string]any)
			require.Len(t, got, len(fields)+1, typ)
			require.Equal(t, map[string]any{"type": "string"}, resolved(got[title]), typ)
			for field, expected := range fields {
				require.Equal(t, expected, resolved(got[field]), "%s.%s", typ, field)
			}
		}
	}

	require.Equal(t, ref("EventsNotificationCreated"), at(t, schema(t, doc, "NotificationCreatedEvent"), "properties", "data"))
	require.Equal(t, ref("MessagingNotificationItem"),
		at(t, doc, "paths", "/me/notifications/{notificationId}", "patch", "responses", "200", "content", "application/json", "schema"))
	require.ElementsMatch(t, slices.Collect(maps.Keys(want)), schema(t, doc, "MessagingNotificationType")["enum"])
	require.NotContains(t, schema(t, doc, "EventsGuildJoinRequestReviewed")["properties"], "guild_name", "帳號房間事件的內容不變")
}
