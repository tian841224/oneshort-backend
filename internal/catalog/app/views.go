// 用途：多個 catalog 用例共用、回給 httpapi 的輸出型別。

package app

import "github.com/google/uuid"

// MapView 是給前端看的地圖。
type MapView struct {
	ID       int32
	Code     string
	Region   string
	Name     string
	IsHidden bool
}

// RaidTargetView 是給前端看的 BOSS／組隊任務目標。
type RaidTargetView struct {
	ID        uuid.UUID
	Kind      string
	Name      string
	SortOrder int16
}

// JobClassView 是給前端看的職業。
type JobClassView struct {
	ID   int16
	Name string
}
