// 用途：提供契約匯出器需要的路由清單與 WebSocket 操作。以零值模組取得，不連線資料庫，
// 所以各模組的 Routes() 與 ClientOps() 只能取方法值，不得使用依賴。

package app

import (
	"github.com/tian841224/oneshort-backend/internal/catalog"
	"github.com/tian841224/oneshort-backend/internal/guild"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/moderation"
	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/stats"
)

// ContractRouteGroup 是契約中的一組路由。Mounted 為 false 表示一般組裝不掛載、只在整合測試掛載；
// Dev 表示只在本機環境掛載的開發路由。
type ContractRouteGroup struct {
	Routes  []httpx.Route
	Mounted bool
	Dev     bool
}

// ContractRouteGroups 回傳要匯出到契約的全部路由群組。
func ContractRouteGroups() []ContractRouteGroup {
	c := contractContainer()
	return []ContractRouteGroup{
		{Routes: c.mountedRoutes(), Mounted: true},
		{Routes: c.Identity.DevRoutes(), Mounted: true, Dev: true},
		{Routes: c.Messaging.DirectRoutes()},
		{Routes: c.Moderation.AdminRoutes()},
		{Routes: c.Moderation.BugReportRoutes()},
		{Routes: c.Stats.OnlineCharacterRoutes()},
		{Routes: c.Stats.SummaryRoutes()},
	}
}

// ContractClientOps 回傳要匯出到契約的 WebSocket 客戶端操作，與 Gateway 註冊的相同。
func ContractClientOps() []realtime.ClientOpHandler {
	return contractContainer().clientOps()
}

// clientOps 是 Gateway 註冊的全部 WebSocket 客戶端操作。
func (c *Container) clientOps() []realtime.ClientOpHandler {
	return c.Messaging.ClientOps()
}

func contractContainer() *Container {
	return &Container{
		Catalog:    &catalog.Module{},
		Guild:      &guild.Module{},
		Identity:   &identity.Module{},
		Messaging:  &messaging.Module{},
		Moderation: &moderation.Module{},
		Party:      &party.Module{},
		Stats:      &stats.Module{},
	}
}
