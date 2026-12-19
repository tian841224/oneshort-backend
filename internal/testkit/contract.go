// 用途：HTTP 整合測試用的 API 契約核對器。以已提交的 api/openapi.json 驗證實際回應，並回報綁定與路由宣告不一致；
// 只支援契約匯出器會產生的 JSON Schema 關鍵字，遇到其他關鍵字直接回報，不默默略過。

package testkit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

// EnvContractCoverage 指定輸出檔：設定時，整合測試結束後把契約中沒有被任何測試打到的路由寫入該檔。
const EnvContractCoverage = "ONESHORT_CONTRACT_COVERAGE"

// ContractChecker 把每次請求的核對結果回報到所屬的測試。
type ContractChecker struct {
	t   testing.TB
	doc *contractDoc
}

// NewContractChecker 載入 api/openapi.json；檔案是否與程式碼一致由 check-contract 保證。
func NewContractChecker(t testing.TB) *ContractChecker {
	t.Helper()
	doc, err := loadContract()
	if err != nil {
		t.Fatalf("testkit: 載入 API 契約失敗：%v", err)
	}
	return &ContractChecker{t: t, doc: doc}
}

// CheckContract 實作 httpx.ContractChecker：綁定或回應不符時讓目前的測試失敗，不改變回應本身。
func (c *ContractChecker) CheckContract(e httpx.ContractExchange) {
	markCovered(e.Route)
	problems := append(e.BindingProblems(), c.doc.check(e)...)
	for _, p := range problems {
		c.t.Errorf("API 契約不符 %s %s（%d）：%s", e.Route.Method, e.Route.Path, e.Status, p)
	}
}

// WriteUncoveredRoutes 把契約中這次執行沒有打到的路由寫入 path，每行一條，依路徑排序。
func WriteUncoveredRoutes(path string) error {
	doc, err := loadContract()
	if err != nil {
		return err
	}
	coveredMu.Lock()
	hit := maps.Clone(covered)
	coveredMu.Unlock()
	lines := doc.uncovered(hit)
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
}

var (
	coveredMu sync.Mutex
	covered   = map[string]bool{}

	contractOnce sync.Once
	contractVal  *contractDoc
	contractErr  error
)

func markCovered(rt httpx.Route) {
	coveredMu.Lock()
	covered[routeKey(rt.Method, openAPIPath(rt.Path))] = true
	coveredMu.Unlock()
}

func loadContract() (*contractDoc, error) {
	contractOnce.Do(func() {
		_, file, _, ok := runtime.Caller(0)
		if !ok {
			contractErr = fmt.Errorf("無法取得 testkit 路徑")
			return
		}
		var b []byte
		b, contractErr = os.ReadFile(filepath.Join(filepath.Dir(file), "..", "..", "api", "openapi.json"))
		if contractErr == nil {
			contractVal, contractErr = parseContract(b)
		}
	})
	return contractVal, contractErr
}

type contractDoc struct {
	paths     map[string]any
	schemas   map[string]any
	responses map[string]any
	headers   map[string]any
}

func parseContract(b []byte) (*contractDoc, error) {
	var raw map[string]any
	if err := decodeJSON(b, &raw); err != nil {
		return nil, err
	}
	paths, _ := raw["paths"].(map[string]any)
	components, _ := raw["components"].(map[string]any)
	schemas, _ := components["schemas"].(map[string]any)
	if paths == nil || schemas == nil {
		return nil, fmt.Errorf("契約缺少 paths 或 components.schemas")
	}
	responses, _ := components["responses"].(map[string]any)
	headers, _ := components["headers"].(map[string]any)
	return &contractDoc{paths: paths, schemas: schemas, responses: responses, headers: headers}, nil
}

func decodeJSON(b []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.More() {
		return fmt.Errorf("含有多份 JSON")
	}
	return nil
}

var ginParam = regexp.MustCompile(`:([A-Za-z0-9_]+)`)

func openAPIPath(ginPath string) string { return ginParam.ReplaceAllString(ginPath, "{$1}") }

func routeKey(method, path string) string { return strings.ToUpper(method) + " " + path }

// uncovered 列出契約中不在 hit 裡的路由。
func (d *contractDoc) uncovered(hit map[string]bool) []string {
	var out []string
	for path, ops := range d.paths {
		for method := range ops.(map[string]any) {
			if k := routeKey(method, path); !hit[k] {
				out = append(out, k)
			}
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		_, pa, _ := strings.Cut(a, " ")
		_, pb, _ := strings.Cut(b, " ")
		if pa != pb {
			return strings.Compare(pa, pb)
		}
		return strings.Compare(a, b)
	})
	return out
}

// check 依路由與狀態碼找出契約中的回應定義並驗證 body。
func (d *contractDoc) check(e httpx.ContractExchange) []string {
	path := openAPIPath(e.Route.Path)
	ops, _ := d.paths[path].(map[string]any)
	op, _ := ops[strings.ToLower(e.Route.Method)].(map[string]any)
	if op == nil {
		return []string{fmt.Sprintf("契約沒有 %s", routeKey(e.Route.Method, path))}
	}
	responses, _ := op["responses"].(map[string]any)
	resp, ok := responses[strconv.Itoa(e.Status)].(map[string]any)
	if !ok {
		if e.Status >= 200 && e.Status < 300 {
			return []string{fmt.Sprintf("成功狀態碼 %d 不在契約宣告內", e.Status)}
		}
		resp, _ = responses["default"].(map[string]any)
	}
	resp, err := d.resolve(resp, "responses")
	if err != nil {
		return []string{err.Error()}
	}
	return append(d.checkHeaders(resp, e.Header), d.checkBody(resp, e)...)
}

func (d *contractDoc) checkBody(resp map[string]any, e httpx.ContractExchange) []string {
	content, _ := resp["content"].(map[string]any)
	if len(content) == 0 {
		if len(bytes.TrimSpace(e.Body)) > 0 {
			return []string{"契約定義為無內容，回應卻有 body"}
		}
		return nil
	}
	mediaType, _, _ := mime.ParseMediaType(e.Header.Get("Content-Type"))
	media, ok := content[mediaType].(map[string]any)
	if !ok {
		return []string{fmt.Sprintf("回應的 Content-Type %q 不在契約內", mediaType)}
	}
	if s, _ := media["schema"].(map[string]any); s["format"] == "binary" {
		if len(e.Body) == 0 {
			return []string{"圖片回應的 body 是空的"}
		}
		return nil
	}
	var body any
	if err := decodeJSON(e.Body, &body); err != nil {
		return []string{fmt.Sprintf("回應不是合法的 JSON：%v", err)}
	}
	return d.validate(media["schema"], body, "$")
}

// managedHeaders 是契約會宣告的回應標頭：回應帶了，對應的狀態碼就必須宣告，值也要符合宣告。
var managedHeaders = []string{httpx.SessionChangedHeader, httpx.IdempotentReplayedHeader, httpx.RetryAfterHeader}

func (d *contractDoc) checkHeaders(resp map[string]any, h http.Header) []string {
	declared, _ := resp["headers"].(map[string]any)
	var out []string
	for _, name := range managedHeaders {
		v := h.Get(name)
		if v == "" {
			continue
		}
		def, ok := declared[name]
		if !ok {
			out = append(out, fmt.Sprintf("回應帶了契約沒宣告的標頭 %s", name))
			continue
		}
		obj, err := d.resolve(def, "headers")
		if err != nil {
			out = append(out, err.Error())
			continue
		}
		out = append(out, d.validate(obj["schema"], headerValue(obj["schema"], v), "標頭 "+name)...)
	}
	return out
}

// headerValue 把標頭文字轉成 schema 驗證用的值：數字型別當成 JSON 數字，其餘維持字串。
func headerValue(schemaVal any, v string) any {
	s, _ := schemaVal.(map[string]any)
	if t := s["type"]; t == "integer" || t == "number" {
		return json.Number(v)
	}
	return v
}

// resolve 解開指向 components 下 kind 區段的 $ref；不是 $ref 時原樣回傳。
func (d *contractDoc) resolve(v any, kind string) (map[string]any, error) {
	m, _ := v.(map[string]any)
	ref, ok := m["$ref"].(string)
	if !ok {
		return m, nil
	}
	section := map[string]map[string]any{"responses": d.responses, "headers": d.headers}[kind]
	target, ok := section[strings.TrimPrefix(ref, "#/components/"+kind+"/")].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("找不到 %s", ref)
	}
	return target, nil
}

// 回應 schema 不影響驗證的註記。
var annotations = map[string]bool{"description": true, "title": true, "discriminator": true, "contentEncoding": true, "x-binding": true}

// validate 以 JSON Schema 的子集驗證 v，回傳所有不符之處（at 是 JSON 路徑）。
func (d *contractDoc) validate(schemaVal, v any, at string) []string {
	s, ok := schemaVal.(map[string]any)
	if !ok {
		return []string{fmt.Sprintf("%s：schema 不是物件", at)}
	}
	for k := range s {
		if !annotations[k] && !supported[k] {
			return []string{fmt.Sprintf("%s：不支援的 schema 關鍵字 %q", at, k)}
		}
	}
	if ref, ok := s["$ref"].(string); ok {
		for k := range s {
			if k != "$ref" && !annotations[k] {
				return []string{fmt.Sprintf("%s：不支援和 $ref 並列的關鍵字 %q", at, k)}
			}
		}
		name := strings.TrimPrefix(ref, "#/components/schemas/")
		target, ok := d.schemas[name]
		if !ok {
			return []string{fmt.Sprintf("%s：找不到 schema %s", at, ref)}
		}
		return d.validate(target, v, at)
	}
	if alts, ok := s["anyOf"].([]any); ok {
		var best []string
		for i, alt := range alts {
			errs := d.validate(alt, v, at)
			if len(errs) == 0 {
				return nil
			}
			if i == 0 || len(errs) < len(best) {
				best = errs
			}
		}
		return append([]string{fmt.Sprintf("%s：不符合 anyOf 的任一選項，最接近的選項：", at)}, best...)
	}
	if alts, ok := s["oneOf"].([]any); ok {
		matched := 0
		for _, alt := range alts {
			if len(d.validate(alt, v, at)) == 0 {
				matched++
			}
		}
		if matched != 1 {
			return []string{fmt.Sprintf("%s：符合 oneOf 的 %d 個選項，必須恰好一個", at, matched)}
		}
		return nil
	}
	if c, ok := s["const"]; ok && !reflect.DeepEqual(c, v) {
		return []string{fmt.Sprintf("%s：值 %v 不等於 %v", at, v, c)}
	}
	if enum, ok := s["enum"].([]any); ok && !slices.ContainsFunc(enum, func(e any) bool { return reflect.DeepEqual(e, v) }) {
		return []string{fmt.Sprintf("%s：值 %v 不在列舉 %v 內", at, v, enum)}
	}
	if f, ok := s["format"]; ok && !formats[fmt.Sprint(f)] {
		return []string{fmt.Sprintf("%s：不支援的 format %q", at, f)}
	}
	if typ, ok := s["type"]; ok {
		if !matchesType(typ, v) {
			return []string{fmt.Sprintf("%s：型別應為 %v，實際為 %s", at, typ, jsonType(v))}
		}
	}
	switch x := v.(type) {
	case string:
		return validateString(s, x, at)
	case json.Number:
		return validateNumber(s, x, at)
	case []any:
		return d.validateArray(s, x, at)
	case map[string]any:
		return d.validateObject(s, x, at)
	}
	return nil
}

// formats 是匯出器輸出、驗證器認得的格式；int32、int64 只是整數寬度的註記。
var formats = map[string]bool{"uuid": true, "date-time": true, "int32": true, "int64": true}

var supported = map[string]bool{
	"$ref": true, "anyOf": true, "oneOf": true, "const": true, "enum": true, "type": true, "format": true, "pattern": true,
	"minLength": true, "maxLength": true, "minimum": true, "maximum": true, "exclusiveMinimum": true, "exclusiveMaximum": true,
	"items": true, "minItems": true, "maxItems": true, "properties": true, "required": true, "additionalProperties": true,
}

func matchesType(typ, v any) bool {
	switch t := typ.(type) {
	case string:
		return isType(t, v)
	case []any:
		return slices.ContainsFunc(t, func(one any) bool { s, _ := one.(string); return isType(s, v) })
	}
	return false
}

func isType(t string, v any) bool {
	switch t {
	case "null":
		return v == nil
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "string":
		_, ok := v.(string)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "number":
		_, ok := v.(json.Number)
		return ok
	case "integer":
		n, ok := v.(json.Number)
		if !ok {
			return false
		}
		_, err := strconv.ParseInt(n.String(), 10, 64)
		return err == nil
	}
	return false
}

func jsonType(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case json.Number:
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return fmt.Sprintf("%T", v)
}

func validateString(s map[string]any, v, at string) []string {
	var out []string
	n := utf8.RuneCountInString(v)
	if lim, ok := number(s["minLength"]); ok && float64(n) < lim {
		out = append(out, fmt.Sprintf("%s：長度 %d 小於 %v", at, n, lim))
	}
	if lim, ok := number(s["maxLength"]); ok && float64(n) > lim {
		out = append(out, fmt.Sprintf("%s：長度 %d 超過 %v", at, n, lim))
	}
	if p, ok := s["pattern"].(string); ok {
		re, err := regexp.Compile(p)
		switch {
		case err != nil:
			out = append(out, fmt.Sprintf("%s：pattern %q 無法編譯", at, p))
		case !re.MatchString(v):
			out = append(out, fmt.Sprintf("%s：%q 不符合 pattern %s", at, v, p))
		}
	}
	switch s["format"] {
	case "uuid":
		if _, err := uuid.Parse(v); err != nil {
			out = append(out, fmt.Sprintf("%s：%q 不是 uuid", at, v))
		}
	case "date-time":
		if _, err := time.Parse(time.RFC3339Nano, v); err != nil {
			out = append(out, fmt.Sprintf("%s：%q 不是 date-time", at, v))
		}
	}
	return out
}

func validateNumber(s map[string]any, v json.Number, at string) []string {
	f, err := v.Float64()
	if err != nil {
		return []string{fmt.Sprintf("%s：%s 不是數字", at, v)}
	}
	var out []string
	if lim, ok := number(s["minimum"]); ok && f < lim {
		out = append(out, fmt.Sprintf("%s：%v 小於下限 %v", at, v, lim))
	}
	if lim, ok := number(s["maximum"]); ok && f > lim {
		out = append(out, fmt.Sprintf("%s：%v 超過上限 %v", at, v, lim))
	}
	if lim, ok := number(s["exclusiveMinimum"]); ok && f <= lim {
		out = append(out, fmt.Sprintf("%s：%v 必須大於 %v", at, v, lim))
	}
	if lim, ok := number(s["exclusiveMaximum"]); ok && f >= lim {
		out = append(out, fmt.Sprintf("%s：%v 必須小於 %v", at, v, lim))
	}
	return out
}

func (d *contractDoc) validateArray(s map[string]any, v []any, at string) []string {
	var out []string
	if lim, ok := number(s["minItems"]); ok && float64(len(v)) < lim {
		out = append(out, fmt.Sprintf("%s：%d 個元素少於 %v", at, len(v), lim))
	}
	if lim, ok := number(s["maxItems"]); ok && float64(len(v)) > lim {
		out = append(out, fmt.Sprintf("%s：%d 個元素超過 %v", at, len(v), lim))
	}
	if items, ok := s["items"]; ok {
		for i, item := range v {
			out = append(out, d.validate(items, item, fmt.Sprintf("%s[%d]", at, i))...)
		}
	}
	return out
}

// validateObject 在宣告了 properties、又沒有 additionalProperties 時拒絕未宣告的欄位；
// 沒有 properties 的 schema（例如任意 JSON 值）不限制欄位。
func (d *contractDoc) validateObject(s map[string]any, v map[string]any, at string) []string {
	var out []string
	props, closed := s["properties"].(map[string]any)
	if required, ok := s["required"].([]any); ok {
		for _, r := range required {
			if name, _ := r.(string); name != "" {
				if _, present := v[name]; !present {
					out = append(out, fmt.Sprintf("%s.%s：缺少必填欄位", at, name))
				}
			}
		}
	}
	extra, hasExtra := s["additionalProperties"]
	for _, name := range slices.Sorted(maps.Keys(v)) {
		child := at + "." + name
		if ps, ok := props[name]; ok {
			out = append(out, d.validate(ps, v[name], child)...)
			continue
		}
		switch {
		case !hasExtra && !closed:
		case !hasExtra:
			out = append(out, fmt.Sprintf("%s：契約沒有宣告這個欄位", child))
		case extra == false:
			out = append(out, fmt.Sprintf("%s：契約不允許其他欄位", child))
		case extra == true:
		default:
			out = append(out, d.validate(extra, v[name], child)...)
		}
	}
	return out
}

func number(v any) (float64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := n.Float64()
	return f, err == nil
}
