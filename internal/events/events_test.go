// 用途：確保 api/events.yaml（給前端的事件文件）和本套件的 Go 型別一致。

package events_test

import (
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// TestPayloadsMatchEventsDoc 檢查 api/events.yaml 與 Go 型別一致：每個有 x-event 的
// schema 都在 events.All 有對應型別（反之亦然），且欄位名稱與必填清單相同。
func TestPayloadsMatchEventsDoc(t *testing.T) {
	doc := testkit.EventsDoc(t)

	documented := map[string]string{} // 事件類型 → schema 名稱
	for name, ref := range doc.Components.Schemas {
		if ev, ok := ref.Value.Extensions["x-event"].(string); ok {
			documented[ev] = name
		}
	}
	for ev := range events.All {
		_, ok := documented[ev]
		require.True(t, ok, "%s has a payload type but no schema with x-event in api/events.yaml", ev)
	}
	for ev, name := range documented {
		payload, ok := events.All[ev]
		require.True(t, ok, "%s is documented in api/events.yaml but missing from events.All", ev)

		typ := reflect.TypeOf(payload)
		require.Equal(t, name, typ.Name(), "schema name of %s", ev)
		props, required := jsonFields(typ)
		schema := doc.Components.Schemas[name].Value
		docProps := []string{}
		for p := range schema.Properties {
			docProps = append(docProps, p)
		}
		docRequired := append([]string{}, schema.Required...)
		sort.Strings(docProps)
		sort.Strings(docRequired)
		require.Equal(t, props, docProps, "properties of %s", ev)
		require.Equal(t, required, docRequired, "required properties of %s", ev)
	}
}

// jsonFields 從 struct 的 json tag 取出所有欄位名稱，以及沒有 omitempty／omitzero 的必填欄位。
func jsonFields(typ reflect.Type) (props, required []string) {
	props, required = []string{}, []string{}
	for f := range typ.Fields() {
		if !f.IsExported() {
			continue
		}
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		props = append(props, name)
		if !strings.Contains(opts, "omitempty") && !strings.Contains(opts, "omitzero") {
			required = append(required, name)
		}
	}
	sort.Strings(props)
	sort.Strings(required)
	return props, required
}
