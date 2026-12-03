// Package catalog 是 catalog 模組對其他模組公開的介面（唯讀參照資料：地圖、BOSS／組隊任務目標、職業）。
//
// 用途：其他模組（identity、party、guild、guide）要確認「這個地圖／目標／職業存在嗎」時，
// 只能 import 這個套件；實作在 internal/catalog/module，由組裝根注入。
package catalog

import (
	"context"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// API 是 catalog 提供給其他模組的全部能力。新增方法就是新增跨模組契約，要登記在 docs/design/06 §1。
//
// 查詢規則（docs/framework/13 §3）：Find… 回傳 (值, found, err)，查不到是正常結果，
// 由呼叫方決定回哪個錯誤碼；err 只代表非預期的失敗。q 可以是連線池或呼叫方的交易。
type API interface {
	FindRaidTarget(ctx context.Context, q db.Querier, id uuid.UUID) (RaidTarget, bool, error)
	FindRaidTargetByName(ctx context.Context, q db.Querier, name string) (RaidTarget, bool, error)
	FindMap(ctx context.Context, q db.Querier, id int32) (Map, bool, error)
	FindMapByName(ctx context.Context, q db.Querier, name string) (Map, bool, error)
	HasJobClass(ctx context.Context, q db.Querier, id int16) (bool, error)
}

// RaidTargetKind 是目標種類：BOSS 或 GROUP（組隊任務）。
type RaidTargetKind string

// 目標種類。
const (
	RaidTargetBoss  RaidTargetKind = "BOSS"
	RaidTargetGroup RaidTargetKind = "GROUP"
)

// RaidTarget 是 BOSS 或組隊任務目標。IsEnabled 為 false 表示已下架，呼叫方決定能不能用。
type RaidTarget struct {
	ID        uuid.UUID
	Kind      RaidTargetKind
	Name      string
	IsEnabled bool
}

// Map 是練功隊伍的目標地圖。
type Map struct {
	ID       int32
	Code     string
	Region   string
	Name     string
	IsHidden bool
}
