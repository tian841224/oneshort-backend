// 用途：輸出即時事件聯集 RealtimeEvent，以及 WebSocket 客戶端操作與回覆的 schema。

package main

import (
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

// 每條連線都能使用的訂閱操作，由 Gateway 自行處理，沒有 ClientOpHandler。
var subscriptionOps = []string{"subscribe", "unsubscribe"}

func (g *generator) addRealtime(events map[string]any, ops []realtime.ClientOpHandler) error {
	if err := g.addEvents(events); err != nil {
		return err
	}
	return g.addClientOps(ops)
}

func constString(v string) object { return object{"type": "string", "const": v} }

// putSchema 寫入匯出器自行組出的 schema；與已有的 schema 或型別產生的名稱衝突時失敗。
func (g *generator) putSchema(name string, s object) error {
	_, dup := g.schemas[name]
	if owner, ok := g.owners[name]; dup || ok {
		return fmt.Errorf("schema 名稱 %s 重複（型別 %v）", name, owner)
	}
	g.schemas[name] = s
	g.composed[name] = true
	return nil
}

// addEvents 輸出每種事件的 {id, room, type, data, ts} 變體，以 type 為 discriminator。
func (g *generator) addEvents(events map[string]any) error {
	var variants []any
	mapping := object{}
	for _, typ := range slices.Sorted(maps.Keys(events)) {
		v, err := g.object(reflect.TypeFor[realtime.WireEvent](), modeResponse)
		if err != nil {
			return err
		}
		data, err := g.schema(reflect.TypeOf(events[typ]), modeResponse)
		if err != nil {
			return fmt.Errorf("即時事件 %s：%w", typ, err)
		}
		props := v["properties"].(object)
		props["type"] = constString(typ)
		props["data"] = data
		name := pascal(typ) + "Event"
		if err := g.putSchema(name, v); err != nil {
			return err
		}
		variants = append(variants, refTo(name))
		mapping[typ] = "#/components/schemas/" + name
	}
	return g.putSchema("RealtimeEvent", object{
		"oneOf":         variants,
		"discriminator": object{"propertyName": "type", "mapping": mapping},
	})
}

// addClientOps 輸出客戶端操作聯集 RealtimeClientOp（以 op 為 discriminator），以及各操作的 ack。
func (g *generator) addClientOps(handlers []realtime.ClientOpHandler) error {
	frame, err := g.schema(reflect.TypeFor[realtime.ClientFrame](), modeRequest)
	if err != nil {
		return err
	}
	ackFrame, err := g.schema(reflect.TypeFor[realtime.AckFrame](), modeResponse)
	if err != nil {
		return err
	}
	if _, err := g.schema(reflect.TypeFor[realtime.ErrorFrame](), modeResponse); err != nil {
		return err
	}

	variants := map[string]object{}
	mapping := object{}
	add := func(op string, s object) error {
		name := "Realtime" + pascal(op) + "Op"
		if err := g.putSchema(name, s); err != nil {
			return err
		}
		variants[name] = refTo(name)
		mapping[op] = "#/components/schemas/" + name
		return nil
	}
	for _, op := range subscriptionOps {
		if err := add(op, object{"allOf": []any{frame, object{
			"type": "object", "required": []any{"op", "room"}, "properties": object{"op": constString(op)},
		}}}); err != nil {
			return err
		}
	}
	for _, h := range handlers {
		op := h.Op()
		req, ack := h.Contract()
		if req == nil {
			return fmt.Errorf("WebSocket 操作 %s 未宣告請求型別", op)
		}
		reqSchema, err := g.schema(reflect.TypeOf(req), modeRequest)
		if err != nil {
			return fmt.Errorf("WebSocket 操作 %s：%w", op, err)
		}
		if err := add(op, object{"allOf": []any{frame, reqSchema, object{
			"type": "object", "required": []any{"op"}, "properties": object{"op": constString(op)},
		}}}); err != nil {
			return err
		}
		if ack == nil {
			return fmt.Errorf("WebSocket 操作 %s 未宣告 ack 型別", op)
		}
		data, err := g.schema(reflect.TypeOf(ack), modeResponse)
		if err != nil {
			return fmt.Errorf("WebSocket 操作 %s 的 ack：%w", op, err)
		}
		// 操作沒有結果時（例如送出空白訊息被略過）ack 不帶 data，所以 data 不是必填。
		if err := g.putSchema("Realtime"+pascal(op)+"Ack", object{"allOf": []any{ackFrame, object{
			"type": "object", "properties": object{"data": data},
		}}}); err != nil {
			return err
		}
	}
	var oneOf []any
	for _, name := range slices.Sorted(maps.Keys(variants)) {
		oneOf = append(oneOf, variants[name])
	}
	return g.putSchema("RealtimeClientOp", object{
		"oneOf":         oneOf,
		"discriminator": object{"propertyName": "op", "mapping": mapping},
	})
}
