// 用途：把路由群組、WebSocket 操作、即時事件與錯誤碼組成 OpenAPI 文件。
// 路由缺少型別宣告、型別無法對應或名稱衝突時一律失敗，不猜測。

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

// input 是產生契約需要的全部資料。Root 是 repo 根目錄，用來掃描具名型別的常數。
type input struct {
	Groups     []app.ContractRouteGroup
	Ops        []realtime.ClientOpHandler
	Events     map[string]any
	ErrorCodes []string
	// FieldEnums 指定以 string 表示、但值屬於某個具名列舉的欄位，契約改引用該列舉。
	// 用於無法引用業務模組型別的即時事件與通知 payload。
	FieldEnums map[fieldRef]reflect.Type
	// DataUnions 指定 data 內容由 type 決定的回應型別：每個 type 值對應一種 data 型別，契約輸出成聯集。
	DataUnions map[reflect.Type]map[string]any
	Root       string
}

// object 是 JSON 物件；encoding/json 依鍵排序輸出，所以結果固定。
type object = map[string]any

func refTo(name string) object { return object{"$ref": "#/components/schemas/" + name} }

func refComponent(kind, name string) object {
	return object{"$ref": "#/components/" + kind + "/" + name}
}

func sharedResponseName(name string, idempotent bool) string {
	if idempotent {
		return "Idempotent" + name
	}
	return name
}

// replayHeader 回傳接受冪等鍵的路由在每個回應都要宣告的重放標頭：中介層只要交易 commit 就存下回應，
// 錯誤回應也會重放。
func replayHeader(idempotent bool) object {
	if !idempotent {
		return nil
	}
	return object{httpx.IdempotentReplayedHeader: refComponent("headers", "IdempotentReplayed")}
}

// sharedErrorStatuses 是每條路由都可能回的錯誤：限流回 429，身分驗證尚未完成等暫時性狀況回 503，
// 兩者都在能估計等待時間時附 Retry-After，所以用共用回應宣告。接受冪等鍵的路由改引用
// 名稱加上 Idempotent 前綴、另宣告 Idempotent-Replayed 的版本。
var sharedErrorStatuses = map[int]string{
	http.StatusTooManyRequests:    "TooManyRequests",
	http.StatusServiceUnavailable: "ServiceUnavailable",
}

// headerComponents 是契約宣告的標頭；description 給使用端看，依慣例用繁體中文。
func headerComponents() (parameters, headers, responses object) {
	parameters = object{
		"IdempotencyKey": object{
			"name": httpx.IdempotencyKeyHeader, "in": "header", "required": false,
			"description": "有 session 時才生效。同一個帳號以同一個鍵重送相同請求，24 小時內回傳第一次的結果，不重複執行。" +
				"鍵用於不同請求回 409 IDEMPOTENCY_KEY_MISMATCH，第一次的請求還在處理回 409 REQUEST_IN_PROGRESS。",
			"schema": object{"type": "string", "format": "uuid"},
		},
	}
	headers = object{
		"IdempotentReplayed": object{
			"description": "這是同一個 Idempotency-Key 先前請求的結果重放。交易已完成的請求不論成功或錯誤都會重放，" +
				"只還原狀態碼與內容，不含 Set-Cookie 與其他標頭。",
			"schema": object{"type": "string", "enum": []any{"true"}},
		},
		"SessionChanged": object{
			"description": "session 已換發或清除，前端要重建 WebSocket 連線。冪等重放的回應不帶。",
			"schema":      object{"type": "string", "enum": []any{"changed"}},
		},
		"RetryAfter": object{
			"description": "建議等待的秒數，伺服器能估計等待時間時才附上。",
			"schema":      object{"type": "integer", "minimum": 1},
		},
	}
	responses = object{}
	for st, name := range sharedErrorStatuses {
		for _, idem := range []bool{false, true} {
			h := object{httpx.RetryAfterHeader: refComponent("headers", "RetryAfter")}
			maps.Copy(h, replayHeader(idem))
			responses[sharedResponseName(name, idem)] = object{
				"description": statusDescriptions[st],
				"headers":     h,
				"content":     object{"application/problem+json": object{"schema": refTo("Problem")}},
			}
		}
	}
	return parameters, headers, responses
}

// build 產生 OpenAPI 文件，回傳文件、警告與錯誤。
func build(in input) (object, []string, error) {
	g := newGenerator(in.Root)
	g.names[reflect.TypeFor[httpx.Problem]()] = "Problem"
	if err := g.setFieldEnums(in.FieldEnums); err != nil {
		return nil, nil, err
	}
	g.dataUnions = in.DataUnions

	paths := object{}
	opIDs := map[string]string{}
	var routeErrs []error
	for _, group := range in.Groups {
		for _, r := range group.Routes {
			if err := g.addRoute(paths, opIDs, r, group); err != nil {
				module, _, _ := handlerName(r.Handler)
				routeErrs = append(routeErrs, fmt.Errorf("[%s] %s %s：%w", module, r.Method, r.Path, err))
			}
		}
	}
	if len(routeErrs) > 0 {
		return nil, nil, errors.Join(routeErrs...)
	}
	if err := g.addRealtime(in.Events, in.Ops); err != nil {
		return nil, nil, err
	}
	if _, err := g.schema(reflect.TypeFor[httpx.Problem](), modeResponse); err != nil {
		return nil, nil, err
	}
	if err := g.checkFieldEnumsUsed(); err != nil {
		return nil, nil, err
	}
	if err := g.checkDataUnionsUsed(); err != nil {
		return nil, nil, err
	}
	codes := slices.Sorted(slices.Values(in.ErrorCodes))
	g.schemas["ErrorCode"] = object{"type": "string", "enum": codes}
	// Problem、WebSocket 錯誤回覆與路由宣告的錯誤回應，code 都引用錯誤碼列舉。
	g.errTypes[reflect.TypeFor[httpx.Problem]()] = true
	g.errTypes[reflect.TypeFor[realtime.ErrorFrame]()] = true
	for t := range g.errTypes {
		props, _ := g.schemas[g.names[t]].(object)["properties"].(object)
		if _, ok := props["code"]; !ok {
			return nil, nil, fmt.Errorf("錯誤回應 %s 沒有 code 欄位", t)
		}
		props["code"] = refTo("ErrorCode")
	}

	parameters, headers, responses := headerComponents()
	doc := object{
		"openapi": "3.1.0",
		"info": object{
			"title":   "OneShort API",
			"version": "v3",
		},
		"servers":    []any{object{"url": app.APIPrefix}},
		"paths":      paths,
		"components": object{"schemas": g.schemas, "parameters": parameters, "headers": headers, "responses": responses},
	}
	return doc, g.warnings, nil
}

// render 輸出縮排的 JSON，結尾換行；不跳脫 HTML 字元，保持檔案可讀。
func render(doc object) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

var pathParam = regexp.MustCompile(`:([A-Za-z0-9_]+)`)

func (g *generator) addRoute(paths object, opIDs map[string]string, r httpx.Route, group app.ContractRouteGroup) error {
	if r.Response == nil {
		return fmt.Errorf("未宣告 Response（無內容時填 httpx.NoContent{}）")
	}
	write := r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch
	if write && r.Request == nil {
		return fmt.Errorf("寫入路由未宣告 Request（不讀 body 時填 httpx.NoBody{}）")
	}
	if !write && r.Request != nil {
		return fmt.Errorf("%s 路由不讀 body，不宣告 Request", r.Method)
	}
	module, method, err := handlerName(r.Handler)
	if err != nil {
		return err
	}
	opID := module + pascal(strings.TrimPrefix(method, "handle"))
	if prev, dup := opIDs[opID]; dup {
		return fmt.Errorf("operationId %s 重複（另一條是 %s）", opID, prev)
	}
	opIDs[opID] = r.Method + " " + r.Path

	op := object{
		"operationId": opID,
		"tags":        []any{module},
		"x-access":    string(r.Access),
	}
	if !group.Mounted {
		op["x-oneshort-mounted"] = false
	}
	if group.Dev {
		op["x-oneshort-dev"] = true
	}

	params, err := g.pathParams(r)
	if err != nil {
		return err
	}
	if r.Query != nil {
		qs, err := g.params(reflect.TypeOf(r.Query), "query", "form")
		if err != nil {
			return err
		}
		params = append(params, qs...)
	}
	if r.AcceptsIdempotencyKey() {
		params = append(params, refComponent("parameters", "IdempotencyKey"))
	}
	if len(params) > 0 {
		op["parameters"] = params
	}

	if r.Request != nil {
		if _, none := r.Request.(httpx.NoBody); !none {
			s, err := g.schema(reflect.TypeOf(r.Request), modeRequest)
			if err != nil {
				return err
			}
			op["requestBody"] = object{"required": true, "content": object{"application/json": object{"schema": s}}}
		}
	}

	responses, err := g.responses(r)
	if err != nil {
		return err
	}
	op["responses"] = responses

	path := pathParam.ReplaceAllString(r.Path, "{$1}")
	item, _ := paths[path].(object)
	if item == nil {
		item = object{}
		paths[path] = item
	}
	key := strings.ToLower(r.Method)
	if _, dup := item[key]; dup {
		return fmt.Errorf("路由重複")
	}
	item[key] = op
	return nil
}

func (g *generator) responses(r httpx.Route) (object, error) {
	_, noContent := r.Response.(httpx.NoContent)
	statuses := r.Statuses
	if len(statuses) == 0 {
		switch {
		case r.Status != 0:
			statuses = []int{r.Status}
		case noContent:
			statuses = []int{http.StatusNoContent}
		default:
			statuses = []int{http.StatusOK}
		}
	} else if r.Status != 0 {
		return nil, fmt.Errorf("路由同時填了 Status 與 Statuses，只能擇一")
	}

	if r.SessionChangedStatus != 0 {
		if !r.SessionChanged {
			return nil, fmt.Errorf("指定 SessionChangedStatus 時須啟用 SessionChanged")
		}
		if !slices.Contains(statuses, r.SessionChangedStatus) {
			return nil, fmt.Errorf("SessionChangedStatus 須指定已宣告的成功狀態碼")
		}
	}

	idem := r.AcceptsIdempotencyKey()
	out := object{
		"default": withHeaders(object{
			"description": "錯誤",
			"content":     object{"application/problem+json": object{"schema": refTo("Problem")}},
		}, replayHeader(idem)),
	}
	for _, st := range statuses {
		if st < 200 || st > 299 {
			return nil, fmt.Errorf("成功狀態碼 %d 不在 2xx", st)
		}
		desc, err := statusText(st)
		if err != nil {
			return nil, err
		}
		resp := withHeaders(object{"description": desc}, successHeaders(r, st))
		if _, img := r.Response.(httpx.Image); img {
			resp["content"] = imageContent()
		} else if !noContent {
			s, err := g.schema(reflect.TypeOf(r.Response), modeResponse)
			if err != nil {
				return nil, err
			}
			resp["content"] = object{"application/json": object{"schema": s}}
		}
		out[fmt.Sprint(st)] = resp
	}
	for st, name := range sharedErrorStatuses {
		if _, dup := r.Errors[st]; dup {
			return nil, fmt.Errorf("錯誤回應 %d 由共用回應宣告，不能另外宣告", st)
		}
		out[fmt.Sprint(st)] = refComponent("responses", sharedResponseName(name, idem))
	}
	for _, st := range slices.Sorted(maps.Keys(r.Errors)) {
		if st < 400 {
			return nil, fmt.Errorf("錯誤回應宣告的狀態碼 %d 不是錯誤狀態碼", st)
		}
		et := reflect.TypeOf(r.Errors[st])
		s, err := g.schema(et, modeResponse)
		if err != nil {
			return nil, err
		}
		if _, ok := g.names[et]; !ok || et.Kind() != reflect.Struct {
			return nil, fmt.Errorf("錯誤回應 %d 必須是具名 struct", st)
		}
		g.errTypes[et] = true
		desc, err := statusText(st)
		if err != nil {
			return nil, err
		}
		out[fmt.Sprint(st)] = withHeaders(object{
			"description": desc,
			// 宣告的型別多帶欄位，也同時符合 Problem，所以用 anyOf 而非 oneOf。
			"content": object{"application/problem+json": object{"schema": object{"anyOf": []any{refTo("Problem"), s}}}},
		}, replayHeader(idem))
	}
	if r.SessionClearedOnForbidden {
		if !r.SessionChanged {
			return nil, fmt.Errorf("指定 SessionClearedOnForbidden 時須啟用 SessionChanged")
		}
		key := fmt.Sprint(http.StatusForbidden)
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("指定 SessionClearedOnForbidden 時不能另外宣告 403")
		}
		h := object{httpx.SessionChangedHeader: refComponent("headers", "SessionChanged")}
		maps.Copy(h, replayHeader(idem))
		out[key] = withHeaders(object{
			"description": "拒絕請求。只有封禁導致原訪客身分結束時，才清除 session 和升級授權 cookie 並帶 X-Oneshort-Session: changed。",
			"content":     object{"application/problem+json": object{"schema": refTo("Problem")}},
		}, h)
	}
	return out, nil
}

// imageContent 是回傳圖片原始內容的 content，媒體型別與 httpx.Image 可能回傳的格式一致。
func imageContent() object {
	out := object{}
	for _, mt := range []string{"image/png", "image/jpeg", "image/gif", "image/webp"} {
		out[mt] = object{"schema": object{"type": "string", "format": "binary"}}
	}
	return out
}

// withHeaders 有標頭時寫進回應物件的 headers。
func withHeaders(resp, h object) object {
	if len(h) > 0 {
		resp["headers"] = h
	}
	return resp
}

// successHeaders 回傳成功回應可能帶的標頭。
func successHeaders(r httpx.Route, status int) object {
	h := replayHeader(r.AcceptsIdempotencyKey())
	if h == nil {
		h = object{}
	}
	if r.SessionChanged && (r.SessionChangedStatus == 0 || r.SessionChangedStatus == status) {
		h[httpx.SessionChangedHeader] = refComponent("headers", "SessionChanged")
	}
	return h
}

// statusDescriptions 是回應說明（OpenAPI description 依慣例用繁體中文）；用到新的狀態碼時補上。
var statusDescriptions = map[int]string{
	http.StatusOK:                    "成功",
	http.StatusAccepted:              "已受理，等待確認",
	http.StatusCreated:               "已建立",
	http.StatusNoContent:             "成功，無內容",
	http.StatusBadRequest:            "請求不合法",
	http.StatusUnauthorized:          "未登入",
	http.StatusForbidden:             "沒有權限",
	http.StatusNotFound:              "找不到",
	http.StatusConflict:              "衝突",
	http.StatusRequestEntityTooLarge: "內容過大",
	http.StatusTooManyRequests:       "請求過於頻繁",
	http.StatusServiceUnavailable:    "暫時無法服務",
}

func statusText(st int) (string, error) {
	desc, ok := statusDescriptions[st]
	if !ok {
		return "", fmt.Errorf("狀態碼 %d 沒有回應說明，請補進 statusDescriptions", st)
	}
	return desc, nil
}

// pathParams 依 Path 的 :name 輸出路徑參數；有 URI struct 時取其型別與 binding 規則。
func (g *generator) pathParams(r httpx.Route) ([]any, error) {
	names := pathParam.FindAllStringSubmatch(r.Path, -1)
	declared := map[string]object{}
	if r.URI != nil {
		ps, err := g.params(reflect.TypeOf(r.URI), "path", "uri")
		if err != nil {
			return nil, err
		}
		for _, p := range ps {
			declared[p.(object)["name"].(string)] = p.(object)
		}
	}
	var out []any
	for _, m := range names {
		p, ok := declared[m[1]]
		if !ok {
			p = object{"name": m[1], "in": "path", "schema": object{"type": "string"}}
		}
		p["required"] = true
		delete(declared, m[1])
		out = append(out, p)
	}
	for name := range declared {
		return nil, fmt.Errorf("URI 欄位 %s 不在路徑中", name)
	}
	return out, nil
}

// params 把查詢或路徑參數 struct 的每個欄位轉成一個參數。
func (g *generator) params(t reflect.Type, in, tag string) ([]any, error) {
	if t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("%s 參數必須是 struct，實際是 %s", in, t)
	}
	fields, err := structFields(t, tag)
	if err != nil {
		return nil, err
	}
	var out []any
	for _, f := range fields {
		s, required, err := g.fieldSchema(f, modeParam)
		if err != nil {
			return nil, fmt.Errorf("%s.%s：%w", t, f.goName, err)
		}
		out = append(out, object{"name": f.name, "in": in, "required": required, "schema": s})
	}
	return out, nil
}

// handlerName 從 handler 的方法值取出模組目錄名與方法名稱。
func handlerName(h httpx.HandlerFunc) (module, method string, err error) {
	if h == nil {
		return "", "", fmt.Errorf("未設定 Handler")
	}
	full := runtime.FuncForPC(reflect.ValueOf(h).Pointer()).Name()
	// 例如 github.com/.../internal/party.(*Module).handleCreateParty-fm
	pkgPath, rest, ok := strings.Cut(full, ".(*Module).")
	if !ok {
		return "", "", fmt.Errorf("handler %s 不是模組的方法", full)
	}
	return moduleDir(pkgPath), strings.TrimSuffix(rest, "-fm"), nil
}
