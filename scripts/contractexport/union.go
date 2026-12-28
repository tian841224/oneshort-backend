// 用途：輸出以 type 區分 data 內容的聯集，供即時事件與通知共用；通知的登記也在這裡。

package main

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/messaging"
)

// notificationUnions 讓通知列表項目與 notification.created 依通知類型輸出各自的 data。
func notificationUnions() map[reflect.Type]map[string]any {
	payloads := make(map[string]any, len(messaging.NotificationData))
	for typ, data := range messaging.NotificationData {
		payloads[string(typ)] = data
	}
	return map[reflect.Type]map[string]any{
		reflect.TypeFor[messaging.NotificationItem](): payloads,
		reflect.TypeFor[events.NotificationCreated](): payloads,
	}
}

// unionByType 為 payloads 的每個 type 值輸出一個變體：其他欄位取自 t，type 固定為該值，data 換成對應的
// payload。回傳以 type 為 discriminator 的聯集。
func (g *generator) unionByType(t reflect.Type, payloads map[string]any, name func(typ string) string) (object, error) {
	var variants []any
	mapping := object{}
	for _, typ := range slices.Sorted(maps.Keys(payloads)) {
		v, err := g.object(t, modeResponse)
		if err != nil {
			return nil, err
		}
		data, err := g.schema(reflect.TypeOf(payloads[typ]), modeResponse)
		if err != nil {
			return nil, fmt.Errorf("%s：%w", typ, err)
		}
		props := v["properties"].(object)
		props["type"] = constString(typ)
		props["data"] = data
		variant := name(typ)
		if err := g.putSchema(variant, v); err != nil {
			return nil, err
		}
		variants = append(variants, refTo(variant))
		mapping[typ] = "#/components/schemas/" + variant
	}
	return object{
		"oneOf":         variants,
		"discriminator": object{"propertyName": "type", "mapping": mapping},
	}, nil
}

// dataUnion 輸出登記在 DataUnions 的型別。登記的類型必須與 type 欄位的列舉值完全相同，
// 否則新增的類型會漏掉 data 的型別。
func (g *generator) dataUnion(t reflect.Type, m mode, name string, payloads map[string]any) (object, error) {
	if m != modeResponse {
		return nil, fmt.Errorf("聯集登記 %s：只能用在回應", t)
	}
	base, err := g.object(t, m)
	if err != nil {
		return nil, err
	}
	props := base["properties"].(object)
	if _, ok := props["data"]; !ok {
		return nil, fmt.Errorf("聯集登記 %s：沒有 data 欄位", t)
	}
	typ, _ := props["type"].(object)
	target, _ := typ["$ref"].(string)
	enum, _ := g.schemas[strings.TrimPrefix(target, "#/components/schemas/")].(object)
	values, ok := enum["enum"].([]any)
	if !ok {
		return nil, fmt.Errorf("聯集登記 %s：type 欄位不是列舉", t)
	}
	known := map[string]bool{}
	for _, v := range values {
		typ, _ := v.(string)
		known[typ] = true
		if _, ok := payloads[typ]; !ok {
			return nil, fmt.Errorf("聯集登記 %s：類型 %v 沒有登記 data", t, v)
		}
	}
	for typ := range payloads {
		if !known[typ] {
			return nil, fmt.Errorf("聯集登記 %s：%s 不是 type 的列舉值", t, typ)
		}
	}
	return g.unionByType(t, payloads, func(typ string) string { return name + pascal(typ) })
}

// checkDataUnionsUsed 確認每個登記的型別都有輸出，避免型別不再使用後登記失效。
func (g *generator) checkDataUnionsUsed() error {
	for t := range g.dataUnions {
		if _, ok := g.done[t]; !ok {
			return fmt.Errorf("聯集登記 %s：沒有輸出到契約", t)
		}
	}
	return nil
}
