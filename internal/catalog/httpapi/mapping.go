// 用途：catalog API 的請求／回應 JSON 結構，以及和 app 型別之間的轉換。
// 列表一律包成 {items, next_cursor}；參照資料一次回完，next_cursor 永遠是 null（docs/framework/05 §4）。

package httpapi

import (
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/catalog/app"
)

type listRaidTargetsQuery struct {
	Kind *string `form:"kind" binding:"omitempty,oneof=BOSS GROUP"`
}

type mapItem struct {
	ID       int32  `json:"id"`
	Code     string `json:"code"`
	Region   string `json:"region"`
	Name     string `json:"name"`
	IsHidden bool   `json:"is_hidden"`
}

type raidTargetItem struct {
	ID        uuid.UUID `json:"id"`
	Kind      string    `json:"kind"`
	Name      string    `json:"name"`
	SortOrder int16     `json:"sort_order"`
}

type jobClassItem struct {
	ID   int16  `json:"id"`
	Name string `json:"name"`
}

// list 是所有列表回應的外層。
type list[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"`
}

func listRaidTargetsInputFrom(q listRaidTargetsQuery) app.ListRaidTargetsInput {
	return app.ListRaidTargetsInput{Kind: q.Kind}
}

func toMapList(maps []app.MapView) list[mapItem] {
	items := make([]mapItem, len(maps))
	for i, m := range maps {
		items[i] = mapItem{ID: m.ID, Code: m.Code, Region: m.Region, Name: m.Name, IsHidden: m.IsHidden}
	}
	return list[mapItem]{Items: items}
}

func toRaidTargetList(targets []app.RaidTargetView) list[raidTargetItem] {
	items := make([]raidTargetItem, len(targets))
	for i, t := range targets {
		items[i] = raidTargetItem{ID: t.ID, Kind: t.Kind, Name: t.Name, SortOrder: t.SortOrder}
	}
	return list[raidTargetItem]{Items: items}
}

func toJobClassList(jobs []app.JobClassView) list[jobClassItem] {
	items := make([]jobClassItem, len(jobs))
	for i, j := range jobs {
		items[i] = jobClassItem{ID: j.ID, Name: j.Name}
	}
	return list[jobClassItem]{Items: items}
}
