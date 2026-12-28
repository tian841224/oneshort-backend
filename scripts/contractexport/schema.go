// 用途：把 Go 型別轉成 JSON Schema，處理元件命名、必填、可 null、binding 規則與列舉值；
// 無法對應的型別一律回傳錯誤，不猜測。

package main

import (
	"encoding"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
)

const modulePath = "github.com/tian841224/oneshort-backend"

// mode 決定欄位的必填規則：回應以 omitempty／omitzero 判斷，請求與參數以 binding:"required" 判斷。
// 查詢與路徑參數無法表達 JSON null，所以 modeParam 的指標欄位不可為 null。
type mode int

const (
	modeResponse mode = iota
	modeRequest
	modeParam
)

type generator struct {
	root     string
	schemas  object
	names    map[reflect.Type]string // 型別 → schema 名稱（含預先指定的名稱）
	done     map[reflect.Type]mode   // 已輸出的 struct schema 與其必填規則
	owners   map[string]reflect.Type // schema 名稱 → 型別，用來偵測同名
	composed map[string]bool         // 匯出器自行組出、不對應型別的 schema 名稱
	errTypes map[reflect.Type]bool   // 宣告為錯誤回應的型別，code 欄位改用 ErrorCode
	enums    map[string]constScan
	warned   map[reflect.Type]bool
	warnings []string

	fieldEnums map[fieldRef]reflect.Type
	usedEnums  map[fieldRef]bool
	dataUnions map[reflect.Type]map[string]any
}

// fieldRef 指向 struct 的一個欄位（Go 欄位名）。
type fieldRef struct {
	Struct reflect.Type
	Field  string
}

func (r fieldRef) String() string { return r.Struct.String() + "." + r.Field }

// setFieldEnums 登記欄位的列舉來源；欄位必須存在、目標必須是與欄位底層型別相同的具名字串或整數型別。
func (g *generator) setFieldEnums(m map[fieldRef]reflect.Type) error {
	for ref, target := range m {
		sf, ok := ref.Struct.FieldByName(ref.Field)
		if !ok {
			return fmt.Errorf("列舉登記 %s：%s 找不到欄位 %s", ref, ref.Struct, ref.Field)
		}
		ft := sf.Type
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		switch target.Kind() {
		case reflect.String, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		default:
			return fmt.Errorf("列舉登記 %s：%s 不是具名的字串或整數型別", ref, target)
		}
		if target.Name() == "" || target.PkgPath() == "" {
			return fmt.Errorf("列舉登記 %s：%s 不是具名的字串或整數型別", ref, target)
		}
		if ft.Kind() != target.Kind() {
			return fmt.Errorf("列舉登記 %s：欄位 %s 與 %s 的底層型別不同", ref, ft, target)
		}
	}
	g.fieldEnums = m
	g.usedEnums = map[fieldRef]bool{}
	return nil
}

// checkFieldEnumsUsed 確認每個登記的欄位都有輸出，避免欄位或 payload 改名後登記失效。
func (g *generator) checkFieldEnumsUsed() error {
	var missing []string
	for ref := range g.fieldEnums {
		if !g.usedEnums[ref] {
			missing = append(missing, ref.String())
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return fmt.Errorf("列舉登記的欄位沒有輸出到契約：%s", strings.Join(missing, "、"))
	}
	return nil
}

func newGenerator(root string) *generator {
	return &generator{
		root:     root,
		schemas:  object{},
		names:    map[reflect.Type]string{},
		done:     map[reflect.Type]mode{},
		owners:   map[string]reflect.Type{},
		composed: map[string]bool{},
		errTypes: map[reflect.Type]bool{},
		enums:    map[string]constScan{},
		warned:   map[reflect.Type]bool{},
	}
}

var (
	marshalerType       = reflect.TypeFor[json.Marshaler]()
	unmarshalerType     = reflect.TypeFor[json.Unmarshaler]()
	textMarshalerType   = reflect.TypeFor[encoding.TextMarshaler]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
	optionalPkg         = reflect.TypeFor[opt.Optional[int]]().PkgPath()
)

// special 是有自訂 JSON 編碼、以固定 schema 輸出的型別。
func special(t reflect.Type) (object, bool) {
	switch t {
	case reflect.TypeFor[time.Time]():
		return object{"type": "string", "format": "date-time"}, true
	case reflect.TypeFor[uuid.UUID]():
		return object{"type": "string", "format": "uuid"}, true
	case reflect.TypeFor[json.RawMessage]():
		return object{}, true
	}
	return nil, false
}

// optionalElem 回傳 opt.Optional[T] 的 T。
func optionalElem(t reflect.Type) (reflect.Type, bool) {
	if t.Kind() != reflect.Struct || t.PkgPath() != optionalPkg || !strings.HasPrefix(t.Name(), "Optional[") {
		return nil, false
	}
	f, _ := t.FieldByName("v")
	return f.Type, true
}

// plainJSON 是有自訂 JSON 解碼、但線上格式與欄位或底層型別相同的型別，照一般型別輸出。
// 鍵是套件路徑加型別名（泛型不含型別參數）。新增時說明為何格式不變。
var plainJSON = map[string]bool{
	modulePath + "/internal/guild.matchList":          true, // []T；逐筆驗證的 uuid 格式、拒絕未知欄位與接受 null 未輸出到契約
	modulePath + "/internal/guild.runMatchRequest":    true, // 只是拒絕未知欄位
	modulePath + "/internal/guild.generateRunRequest": true, // 只是拒絕未知欄位
}

func customJSON(t reflect.Type) bool {
	base, _, _ := strings.Cut(t.Name(), "[")
	if plainJSON[t.PkgPath()+"."+base] {
		return false
	}
	p := reflect.PointerTo(t)
	return t.Implements(marshalerType) || t.Implements(textMarshalerType) ||
		p.Implements(unmarshalerType) || p.Implements(textUnmarshalerType)
}

// schema 回傳型別 t 的 schema；具名 struct 與列舉輸出到 components 並回傳 $ref。
func (g *generator) schema(t reflect.Type, m mode) (object, error) {
	if s, ok := special(t); ok {
		return s, nil
	}
	if t.Kind() == reflect.Pointer {
		s, err := g.schema(t.Elem(), m)
		if err != nil {
			return nil, err
		}
		return nullable(s), nil
	}
	if elem, ok := optionalElem(t); ok {
		s, err := g.schema(elem, m)
		if err != nil {
			return nil, err
		}
		return nullable(s), nil
	}
	if customJSON(t) {
		return nil, fmt.Errorf("%s 有自訂 JSON 編碼，須在匯出器登記對應方式", t)
	}
	switch t.Kind() {
	case reflect.Struct:
		if t.Name() == "" {
			return g.object(t, m)
		}
		return g.structComponent(t, m)
	case reflect.String, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if t.Name() != "" && t.PkgPath() != "" {
			return g.enumComponent(t)
		}
		return primitive(t), nil
	case reflect.Bool, reflect.Float32, reflect.Float64:
		return primitive(t), nil
	case reflect.Slice, reflect.Array:
		// encoding/json 只把 []byte 編成 base64；[N]byte 照一般陣列輸出。
		if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
			return object{"type": "string", "contentEncoding": "base64"}, nil
		}
		items, err := g.schema(t.Elem(), m)
		if err != nil {
			return nil, err
		}
		return object{"type": "array", "items": items}, nil
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return nil, fmt.Errorf("%s 的鍵不是字串", t)
		}
		v, err := g.schema(t.Elem(), m)
		if err != nil {
			return nil, err
		}
		return object{"type": "object", "additionalProperties": v}, nil
	case reflect.Interface:
		return object{}, nil
	}
	return nil, fmt.Errorf("不支援的型別 %s", t)
}

func primitive(t reflect.Type) object {
	switch t.Kind() {
	case reflect.String:
		return object{"type": "string"}
	case reflect.Bool:
		return object{"type": "boolean"}
	case reflect.Float32, reflect.Float64:
		return object{"type": "number"}
	case reflect.Int8, reflect.Int16, reflect.Int32, reflect.Uint8, reflect.Uint16:
		return object{"type": "integer", "format": "int32"}
	}
	return object{"type": "integer", "format": "int64"}
}

func nullable(s object) object {
	if _, ok := s["$ref"]; ok {
		return object{"anyOf": []any{s, object{"type": "null"}}}
	}
	// 有 enum 時 null 不在列舉值內，只改 type 仍會拒絕 null，所以改包 anyOf。
	if typ, ok := s["type"].(string); ok && s["enum"] == nil {
		s["type"] = []any{typ, "null"}
		return s
	}
	if len(s) == 0 {
		return s // 任意值本來就可以是 null
	}
	return object{"anyOf": []any{s, object{"type": "null"}}}
}

// nonNull 移除 nullable 加上的 null。
func nonNull(s object) object {
	if alts, ok := s["anyOf"].([]any); ok && len(alts) == 2 {
		if n, ok := alts[1].(object); ok && len(n) == 1 && n["type"] == "null" {
			return alts[0].(object)
		}
	}
	if typ, ok := s["type"].([]any); ok && len(typ) == 2 && typ[1] == "null" {
		s["type"] = typ[0]
	}
	return s
}

// register 登記 schema 名稱；不同型別產生同名時失敗。
func (g *generator) register(t reflect.Type) (string, error) {
	name, ok := g.names[t]
	if !ok {
		var err error
		if name, err = schemaName(t.PkgPath(), t.Name()); err != nil {
			return "", fmt.Errorf("%s：%w", t, err)
		}
	}
	if prev, ok := g.owners[name]; ok && prev != t {
		return "", fmt.Errorf("schema 名稱 %s 同時對應 %s 與 %s", name, prev, t)
	}
	if g.composed[name] {
		return "", fmt.Errorf("schema 名稱 %s 已被匯出器組出的 schema 使用（型別 %s）", name, t)
	}
	g.owners[name] = t
	g.names[t] = name
	return name, nil
}

func (g *generator) structComponent(t reflect.Type, m mode) (object, error) {
	name, err := g.register(t)
	if err != nil {
		return nil, err
	}
	if prev, ok := g.done[t]; ok {
		if prev != m {
			return nil, fmt.Errorf("%s 同時用於請求與回應，必填規則不同；請拆成兩個型別", t)
		}
		return refTo(name), nil
	}
	g.done[t] = m
	var s object
	if payloads, ok := g.dataUnions[t]; ok {
		s, err = g.dataUnion(t, m, name, payloads)
	} else {
		s, err = g.object(t, m)
	}
	if err != nil {
		return nil, err
	}
	g.schemas[name] = s
	return refTo(name), nil
}

func (g *generator) enumComponent(t reflect.Type) (object, error) {
	values, err := g.enumValues(t)
	if err != nil {
		return nil, err
	}
	if len(values) == 0 {
		if !g.warned[t] {
			g.warned[t] = true
			g.warnings = append(g.warnings, t.String()+" 找不到具型別常數，只輸出底層型別")
		}
		return primitive(t), nil
	}
	name, err := g.register(t)
	if err != nil {
		return nil, err
	}
	s := primitive(t)
	s["enum"] = values
	g.schemas[name] = s
	return refTo(name), nil
}

// object 輸出 struct 的物件 schema，嵌入欄位依 encoding/json 規則攤平。
func (g *generator) object(t reflect.Type, m mode) (object, error) {
	fields, err := structFields(t, "json")
	if err != nil {
		return nil, err
	}
	props := object{}
	var required []string
	for _, f := range fields {
		ref := fieldRef{t, f.goName}
		if target, ok := g.fieldEnums[ref]; ok {
			g.usedEnums[ref] = true
			if f.typ.Kind() == reflect.Pointer {
				target = reflect.PointerTo(target)
			}
			f.typ = target
		}
		s, req, err := g.fieldSchema(f, m)
		if err != nil {
			return nil, fmt.Errorf("%s.%s：%w", t, f.goName, err)
		}
		props[f.name] = s
		if req {
			required = append(required, f.name)
		}
	}
	out := object{"type": "object", "properties": props}
	if len(required) > 0 {
		slices.Sort(required)
		out["required"] = required
	}
	return out, nil
}

// fieldSchema 回傳欄位的 schema 與是否必填。
func (g *generator) fieldSchema(f field, m mode) (object, bool, error) {
	rules := parseBinding(f.binding)
	extra, err := parseContract(f.contract)
	if err != nil {
		return nil, false, err
	}
	t := f.typ
	if elem, ok := optionalElem(t); ok {
		// opt.Optional 只實作解碼，放在回應會序列化成 {}；查詢與路徑參數也無法表達三態。
		if m != modeRequest {
			return nil, false, fmt.Errorf("opt.Optional 只能用在請求 body")
		}
		s, err := g.schema(elem, m)
		if err != nil {
			return nil, false, err
		}
		if err := rules.apply(s, elem); err != nil {
			return nil, false, err
		}
		if err := extra.apply(s, elem, rules); err != nil {
			return nil, false, err
		}
		if !extra.nonNull {
			s = nullable(s)
		}
		return withDoc(s, f.doc), false, nil
	}
	if extra.nonNull {
		return nil, false, fmt.Errorf("contract tag 的 nonnull 只能用在 opt.Optional")
	}
	isNullable := false
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
		isNullable = m == modeResponse || (m == modeRequest && !rules.required)
	}
	var s object
	if f.asString {
		switch t.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
			reflect.Float32, reflect.Float64, reflect.Bool, reflect.String:
			s = object{"type": "string"}
		default:
			return nil, false, fmt.Errorf(",string 選項不適用於 %s", t)
		}
	} else {
		var err error
		if s, err = g.schema(t, m); err != nil {
			return nil, false, err
		}
	}
	if err := rules.apply(s, t); err != nil {
		return nil, false, err
	}
	if err := extra.apply(s, t, rules); err != nil {
		return nil, false, err
	}
	if rules.elemRequired {
		items, ok := s["items"].(object)
		if !ok {
			return nil, false, fmt.Errorf("dive,required 只能用在陣列")
		}
		s["items"] = nonNull(items)
	}
	if isNullable {
		s = nullable(s)
	}
	s = withDoc(s, f.doc)
	required := rules.required
	if m == modeResponse {
		required = !f.omitempty && !f.omitzero
	}
	return s, required, nil
}

// withDoc 把 doc tag 寫成欄位的 description。
func withDoc(s object, doc string) object {
	if doc != "" {
		s["description"] = doc
	}
	return s
}

type field struct {
	name, goName string
	doc          string
	typ          reflect.Type
	omitempty    bool
	omitzero     bool
	asString     bool
	binding      string
	contract     string
	depth        int
}

// structFields 依 encoding/json 的規則列出 struct 會輸出的欄位：只取匯出欄位，嵌入且沒有指定名稱的
// struct 攤平，較淺層的同名欄位優先。tag 是欄位名稱來源（json、form 或 uri）。
func structFields(t reflect.Type, tag string) ([]field, error) {
	var all []field
	var walk func(t reflect.Type, depth int) error
	walk = func(t reflect.Type, depth int) error {
		for i := range t.NumField() {
			sf := t.Field(i)
			tagValue, hasTag := sf.Tag.Lookup(tag)
			name, opts, _ := strings.Cut(tagValue, ",")
			if name == "-" && opts == "" {
				continue
			}
			ft := sf.Type
			if sf.Anonymous && name == "" {
				et := ft
				if et.Kind() == reflect.Pointer {
					et = et.Elem()
				}
				if et.Kind() == reflect.Struct {
					if err := walk(et, depth+1); err != nil {
						return err
					}
					continue
				}
			}
			if !sf.IsExported() {
				continue
			}
			if name == "" || !hasTag {
				name = sf.Name
			}
			f := field{name: name, goName: sf.Name, typ: ft, binding: sf.Tag.Get("binding"), contract: sf.Tag.Get("contract"), doc: sf.Tag.Get("doc"), depth: depth}
			for o := range strings.SplitSeq(opts, ",") {
				switch o {
				case "omitempty":
					f.omitempty = true
				case "omitzero":
					f.omitzero = true
				case "string":
					f.asString = true
				}
			}
			all = append(all, f)
		}
		return nil
	}
	if err := walk(t, 0); err != nil {
		return nil, err
	}
	byName := map[string]field{}
	var order []string
	for _, f := range all {
		prev, ok := byName[f.name]
		switch {
		case !ok:
			byName[f.name] = f
			order = append(order, f.name)
		case f.depth < prev.depth:
			byName[f.name] = f
		case f.depth == prev.depth:
			return nil, fmt.Errorf("%s 在同一層有兩個欄位都輸出為 %q", t, f.name)
		}
	}
	out := make([]field, 0, len(order))
	for _, n := range order {
		out = append(out, byName[n])
	}
	return out, nil
}

// bindingRules 是 binding tag 中匯出器認得的規則；認不得的保留原文於 x-binding。
type bindingRules struct {
	required     bool
	elemRequired bool // dive 之後緊接 required：陣列元素不可為 null
	min, max     *float64
	exclMin      *float64
	exclMax      *float64
	length       *float64
	oneOf        []string
	format       string
	unknown      []string
}

func parseBinding(tag string) bindingRules {
	var r bindingRules
	if tag == "" {
		return r
	}
	for i, part := range strings.Split(tag, ",") {
		key, val, _ := strings.Cut(part, "=")
		num := func() *float64 {
			v, err := strconv.ParseFloat(val, 64)
			if err != nil {
				return nil
			}
			return &v
		}
		switch key {
		case "required":
			r.required = true
		case "omitempty":
		case "min", "gte":
			if r.min = num(); r.min == nil {
				r.unknown = append(r.unknown, part)
			}
		case "max", "lte":
			if r.max = num(); r.max == nil {
				r.unknown = append(r.unknown, part)
			}
		case "gt":
			if r.exclMin = num(); r.exclMin == nil {
				r.unknown = append(r.unknown, part)
			}
		case "lt":
			if r.exclMax = num(); r.exclMax == nil {
				r.unknown = append(r.unknown, part)
			}
		case "len":
			if r.length = num(); r.length == nil {
				r.unknown = append(r.unknown, part)
			}
		case "oneof":
			r.oneOf = strings.Fields(val)
		case "uuid", "uuid4":
			r.format = "uuid"
		case "email":
			r.format = "email"
		case "url":
			r.format = "uri"
		default:
			// dive 之後的規則作用在元素上，一併保留原文。
			if key == "dive" {
				rest := strings.Split(tag, ",")[i:]
				r.elemRequired = len(rest) > 1 && rest[1] == "required"
				r.unknown = append(r.unknown, strings.Join(rest, ","))
				return r
			}
			r.unknown = append(r.unknown, part)
		}
	}
	return r
}

// apply 把規則寫進型別 t 的 schema。
func (r bindingRules) apply(s object, t reflect.Type) error {
	lo, hi := "minimum", "maximum"
	switch t.Kind() {
	case reflect.String:
		lo, hi = "minLength", "maxLength"
	case reflect.Slice, reflect.Array, reflect.Map:
		lo, hi = "minItems", "maxItems"
	}
	if r.min != nil {
		s[lo] = *r.min
	}
	if r.max != nil {
		s[hi] = *r.max
	}
	if r.length != nil {
		s[lo], s[hi] = *r.length, *r.length
	}
	if r.exclMin != nil {
		s["exclusiveMinimum"] = *r.exclMin
	}
	if r.exclMax != nil {
		s["exclusiveMaximum"] = *r.exclMax
	}
	if len(r.oneOf) > 0 {
		values := make([]any, 0, len(r.oneOf))
		for _, v := range r.oneOf {
			if t.Kind() == reflect.String {
				values = append(values, v)
				continue
			}
			n, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return fmt.Errorf("oneof 值 %q 不是數字", v)
			}
			values = append(values, n)
		}
		s["enum"] = values
	}
	if r.format != "" {
		s["format"] = r.format
	}
	if len(r.unknown) > 0 {
		s["x-binding"] = strings.Join(r.unknown, ",")
	}
	return nil
}

// contractRules 是 contract tag 的規則：只給匯出器讀，補上 binding 無法表達、由用例或領域層驗證的限制。
// 鍵以逗號分隔：nonnull（opt.Optional 欄位拒絕 null）、上下限（boundKinds 列出的鍵，值是非負整數），
// pattern=<regex> 必須放最後，regex 取等號後的全部內容，所以可以含逗號。
type contractRules struct {
	nonNull bool
	pattern string
	bounds  map[string]int
}

// boundKinds 是 contract tag 可寫的上下限，值是適用的型別類別。
var boundKinds = map[string]string{
	"minLength": "string", "maxLength": "string",
	"minimum": "number", "maximum": "number",
	"minItems": "array", "maxItems": "array",
}

func parseContract(tag string) (contractRules, error) {
	var r contractRules
	for tag != "" {
		if p, ok := strings.CutPrefix(tag, "pattern="); ok {
			if p == "" {
				return contractRules{}, fmt.Errorf("contract tag 的 pattern 不能是空的")
			}
			r.pattern = p
			break
		}
		part, rest, more := strings.Cut(tag, ",")
		if more && rest == "" {
			return contractRules{}, fmt.Errorf("contract tag %q 結尾多了逗號", tag)
		}
		tag = rest
		if part == "nonnull" {
			r.nonNull = true
			continue
		}
		key, val, ok := strings.Cut(part, "=")
		n, err := strconv.Atoi(val)
		if _, known := boundKinds[key]; !ok || !known || err != nil || n < 0 {
			return contractRules{}, fmt.Errorf("不認得的 contract tag %q", part)
		}
		if _, dup := r.bounds[key]; dup {
			return contractRules{}, fmt.Errorf("contract tag 重複寫了 %s", key)
		}
		if r.bounds == nil {
			r.bounds = map[string]int{}
		}
		r.bounds[key] = n
	}
	return r, nil
}

// apply 把規則寫進型別 t 的 schema。同一個界線已由 binding 宣告時失敗，避免兩處的數字不一致；
// 引用型別的 schema 是共用的，不在 $ref 旁另加上下限。
func (r contractRules) apply(s object, t reflect.Type, binding bindingRules) error {
	if r.pattern != "" {
		if t.Kind() != reflect.String {
			return fmt.Errorf("contract tag 的 pattern 只能用在字串")
		}
		s["pattern"] = r.pattern
	}
	if len(r.bounds) == 0 {
		return nil
	}
	if _, ok := s["$ref"]; ok {
		return fmt.Errorf("contract tag 的上下限不能用在引用型別 %s", t)
	}
	kind := typeKind(t)
	for _, key := range slices.Sorted(maps.Keys(r.bounds)) {
		if boundKinds[key] != kind {
			return fmt.Errorf("contract tag 的 %s 不能用在 %s", key, t)
		}
		lower := strings.HasPrefix(key, "min")
		if (lower && (binding.min != nil || binding.exclMin != nil)) || (!lower && (binding.max != nil || binding.exclMax != nil)) || binding.length != nil {
			return fmt.Errorf("contract tag 的 %s 與 binding 的界線重複", key)
		}
		s[key] = float64(r.bounds[key])
	}
	return nil
}

// typeKind 回傳 contract tag 上下限用的型別類別。
func typeKind(t reflect.Type) string {
	switch t.Kind() {
	case reflect.String:
		return "string"
	case reflect.Slice, reflect.Array:
		return "array"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return "number"
	}
	return t.Kind().String()
}

// enumValues 以 go/parser 找出型別所在套件中該型別的具型別常數，依宣告順序回傳。
func (g *generator) enumValues(t reflect.Type) ([]any, error) {
	rel, ok := strings.CutPrefix(t.PkgPath(), modulePath+"/")
	if !ok {
		return nil, fmt.Errorf("%s 不是本專案的型別，須在匯出器登記對應方式", t)
	}
	scan, ok := g.enums[rel]
	if !ok {
		var err error
		if scan, err = scanConsts(filepath.Join(g.root, filepath.FromSlash(rel))); err != nil {
			return nil, err
		}
		g.enums[rel] = scan
	}
	if err := scan.invalid[t.Name()]; err != nil {
		return nil, err
	}
	return scan.values[t.Name()], nil
}

// constScan 是一個套件的具型別常數：values 是直接寫出常值的值，invalid 是常數用了 iota 等推導值的型別。
// 推導值只在該型別真的被輸出時才報錯，不影響同套件的其他型別。
type constScan struct {
	values  map[string][]any
	invalid map[string]error
}

// scanConsts 掃描目錄中每個具名型別的常數值。
func scanConsts(dir string) (constScan, error) {
	out := constScan{values: map[string][]any{}, invalid: map[string]error{}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out, err
	}
	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			return out, err
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			var lastType string
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				typeName := ""
				if id, ok := vs.Type.(*ast.Ident); ok {
					typeName = id.Name
				}
				if vs.Type == nil && len(vs.Values) == 0 {
					if lastType != "" {
						out.invalid[lastType] = fmt.Errorf("%s：型別 %s 的常數使用 iota 等推導值，匯出器只接受直接寫出的常值", fset.Position(vs.Pos()), lastType)
					}
					continue
				}
				lastType = typeName
				if typeName == "" {
					continue
				}
				for _, v := range vs.Values {
					lit, ok := v.(*ast.BasicLit)
					if !ok {
						out.invalid[typeName] = fmt.Errorf("%s：型別 %s 的常數不是常值", fset.Position(v.Pos()), typeName)
						continue
					}
					val, err := literal(lit)
					if err != nil {
						out.invalid[typeName] = err
						continue
					}
					out.values[typeName] = append(out.values[typeName], val)
				}
			}
		}
	}
	return out, nil
}

func literal(lit *ast.BasicLit) (any, error) {
	switch lit.Kind {
	case token.STRING:
		return strconv.Unquote(lit.Value)
	case token.INT:
		return strconv.ParseInt(lit.Value, 0, 64)
	}
	return nil, fmt.Errorf("不支援的常值 %s", lit.Value)
}

// schemaName 依「宣告型別的模組目錄名 + 型別名」產生 schema 名稱；泛型以外層型別名接上型別參數的名稱。
func schemaName(pkgPath, typeName string) (string, error) {
	base, args, generic := strings.Cut(typeName, "[")
	if !generic {
		prefix, err := pkgPrefix(pkgPath)
		if err != nil {
			return "", err
		}
		return prefix + pascal(typeName), nil
	}
	name := pascal(base)
	for _, a := range splitTopLevel(strings.TrimSuffix(args, "]")) {
		head := a
		if i := strings.Index(a, "["); i >= 0 {
			head = a[:i]
		}
		i := strings.LastIndex(head, ".")
		if i < 0 {
			name += pascal(a)
			continue
		}
		argName, err := schemaName(a[:i], a[i+1:])
		if err != nil {
			return "", err
		}
		name += argName
	}
	return name, nil
}

func splitTopLevel(s string) []string {
	var out []string
	depth, start := 0, 0
	for i, r := range s {
		switch r {
		case '[':
			depth++
		case ']':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

// pkgPrefix 回傳套件的名稱前綴：業務模組用模組目錄名（含 domain 等子套件），
// platform、kernel 與其他套件用最內層套件名。
func pkgPrefix(pkgPath string) (string, error) {
	rel, ok := strings.CutPrefix(pkgPath, modulePath+"/")
	if !ok {
		return "", fmt.Errorf("套件 %s 不在本專案，須在匯出器登記對應方式", pkgPath)
	}
	return pascal(moduleDir(modulePath + "/" + rel)), nil
}

// moduleDir 回傳套件所屬的模組目錄名（業務模組）或最內層套件名。
func moduleDir(pkgPath string) string {
	rel := strings.TrimPrefix(pkgPath, modulePath+"/")
	parts := strings.Split(rel, "/")
	if len(parts) >= 2 && parts[0] == "internal" {
		switch parts[1] {
		case "platform", "kernel":
		default:
			return parts[1]
		}
	}
	return parts[len(parts)-1]
}

// pascal 把以 . 或 _ 分隔的名稱轉成 PascalCase，例如 party.application_created → PartyApplicationCreated。
func pascal(s string) string {
	var b strings.Builder
	for part := range strings.FieldsFuncSeq(s, func(r rune) bool { return r == '.' || r == '_' }) {
		r := []rune(part)
		r[0] = unicode.ToUpper(r[0])
		b.WriteString(string(r))
	}
	return b.String()
}
