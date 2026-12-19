// 用途：列出路由請求型別中 contract tag 宣告的上下限與 pattern，以及 binding tag 的上下限規則，供各模組的測試核對數值與領域層實際驗證的常數一致。

package testkit

import (
	"reflect"
	"slices"
	"strings"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

const optionalPkg = "github.com/tian841224/oneshort-backend/internal/kernel/opt"

// ContractLimitTags 走訪 routes 的 Request、Query、URI 型別與 extra 型別（含巢狀的 struct、指標、陣列與 opt.Optional），
// 列出 contract tag 除了 nonnull 之外還有內容的欄位。鍵是「型別名.欄位名」，值是 tag 原文。
func ContractLimitTags(routes []httpx.Route, extra ...any) map[string]string {
	return fieldTags(routes, extra, func(f reflect.StructField) (string, bool) {
		tag := f.Tag.Get("contract")
		return tag, tag != "" && tag != "nonnull"
	})
}

// BindingLimitTags 與 ContractLimitTags 走訪相同的型別，列出 binding tag 含上下限規則（min、max、len、gt、gte、lt、lte）的欄位，
// 值是 binding tag 原文。契約的上下限有一部分直接來自 binding，模組測試以此核對這些數字與領域常數一致。
func BindingLimitTags(routes []httpx.Route, extra ...any) map[string]string {
	return fieldTags(routes, extra, func(f reflect.StructField) (string, bool) {
		tag := f.Tag.Get("binding")
		for rule := range strings.SplitSeq(tag, ",") {
			key, _, ok := strings.Cut(rule, "=")
			if ok && slices.Contains([]string{"min", "max", "len", "gt", "gte", "lt", "lte"}, key) {
				return tag, true
			}
		}
		return "", false
	})
}

func fieldTags(routes []httpx.Route, extra []any, pick func(reflect.StructField) (string, bool)) map[string]string {
	out := map[string]string{}
	seen := map[reflect.Type]bool{}
	var walk func(t reflect.Type)
	walk = func(t reflect.Type) {
		for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct || seen[t] {
			return
		}
		seen[t] = true
		if t.PkgPath() == optionalPkg && strings.HasPrefix(t.Name(), "Optional[") {
			if f, ok := t.FieldByName("v"); ok {
				walk(f.Type)
			}
			return
		}
		for i := range t.NumField() {
			f := t.Field(i)
			if !f.IsExported() && !f.Anonymous {
				continue
			}
			if tag, ok := pick(f); ok {
				out[t.Name()+"."+f.Name] = tag
			}
			walk(f.Type)
		}
	}
	for _, r := range routes {
		for _, v := range []any{r.Request, r.Query, r.URI} {
			if v != nil {
				walk(reflect.TypeOf(v))
			}
		}
	}
	for _, v := range extra {
		walk(reflect.TypeOf(v))
	}
	return out
}
