// 用途：逐筆解析公會配對清單，避免在驗證失敗時累積整批欄位錯誤。

package guild

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

// 配對批次沒有固定隊數上限。每筆通過格式驗證後才保留，內層席位則先限制數量再逐欄驗證。
type matchList[T string | bossOverrideRequest | partyOverrideRequest | bossConfigItemRequest] []T

func (l *matchList[T]) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	field, rule := "overrides", ""
	var zero T
	switch any(zero).(type) {
	case string:
		field, rule = "boss_ids", "uuid"
	case bossConfigItemRequest:
		field = "items"
	default:
		dec.DisallowUnknownFields()
	}
	start, err := dec.Token()
	if err != nil {
		return err
	}
	if start == nil {
		*l = nil
		return nil
	}
	if start != json.Delim('[') {
		return errors.New("配對清單必須為陣列")
	}
	items := make(matchList[T], 0)
	for dec.More() {
		var item T
		if err := httpx.DecodeJSONItem(dec, field, len(items), &item, rule); err != nil {
			return err
		}
		items = append(items, item)
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	*l = items
	return nil
}
