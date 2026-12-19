// 用途：catalog 的三個公開參照資料 API：路由、Gin handler 與回應 JSON 結構。
// handler 只做「綁定請求、呼叫查詢、轉換輸出、寫回應」，不做業務判斷。
// 回應欄位在這裡另外定義，只輸出前端需要的欄位（例如不輸出地圖的 game_map_id）。
// 列表一律包成 {items, next_cursor}；參照資料一次回完，next_cursor 永遠是 null。

package catalog

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

// cacheControl 只有 catalog 使用：參照資料可以公開快取 5 分鐘。
const cacheControl = "public, max-age=300"

// Routes 是 catalog 的全部路由，組裝根掛在 /api/v3 下。
func (m *Module) Routes() []httpx.Route {
	return []httpx.Route{
		{
			Method: http.MethodGet, Path: "/catalog/maps", Access: httpx.AccessPublic, Handler: m.handleListMaps,
			Response: list[mapItem]{},
		},
		{
			Method: http.MethodGet, Path: "/catalog/raid-targets", Access: httpx.AccessPublic, Handler: m.handleListRaidTargets,
			Query: listRaidTargetsQuery{}, Response: list[raidTargetItem]{},
		},
		{
			Method: http.MethodGet, Path: "/catalog/job-classes", Access: httpx.AccessPublic, Handler: m.handleListJobClasses,
			Response: list[jobClassItem]{},
		},
	}
}

// listRaidTargetsQuery 只驗證傳輸格式；kind 的合法值由 ParseRaidTargetKind 驗證。
type listRaidTargetsQuery struct {
	Kind *RaidTargetKind `form:"kind"`
}

type mapItem struct {
	ID     int32  `json:"id"`
	Code   string `json:"code"`
	Region string `json:"region"`
	Name   string `json:"name"`
}

type raidTargetItem struct {
	ID        uuid.UUID      `json:"id"`
	Kind      RaidTargetKind `json:"kind"`
	Name      string         `json:"name"`
	SortOrder int16          `json:"sort_order"`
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

// handleListMaps 處理 GET /catalog/maps。
func (m *Module) handleListMaps(c *gin.Context) error {
	maps, err := m.ListMaps(c.Request.Context())
	if err != nil {
		return err
	}
	writeList(c, maps, func(mp Map) mapItem {
		return mapItem{ID: mp.ID, Code: mp.Code, Region: mp.Region, Name: mp.Name}
	})
	return nil
}

// handleListRaidTargets 處理 GET /catalog/raid-targets?kind=BOSS|GROUP。
func (m *Module) handleListRaidTargets(c *gin.Context) error {
	var q listRaidTargetsQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		return err
	}
	var kind *RaidTargetKind
	if q.Kind != nil {
		k, err := ParseRaidTargetKind(string(*q.Kind))
		if err != nil {
			return err
		}
		kind = &k
	}
	targets, err := m.ListRaidTargets(c.Request.Context(), kind)
	if err != nil {
		return err
	}
	writeList(c, targets, func(t RaidTarget) raidTargetItem {
		return raidTargetItem{ID: t.ID, Kind: t.Kind, Name: t.Name, SortOrder: t.SortOrder}
	})
	return nil
}

// handleListJobClasses 處理 GET /catalog/job-classes。
func (m *Module) handleListJobClasses(c *gin.Context) error {
	jobs, err := m.ListJobClasses(c.Request.Context(), m.pool)
	if err != nil {
		return err
	}
	writeList(c, jobs, func(j JobClass) jobClassItem { return jobClassItem(j) })
	return nil
}

// writeList 把查詢結果轉成回應項目，加上快取標頭後寫出。
func writeList[T, I any](c *gin.Context, rows []T, toItem func(T) I) {
	c.Header("Cache-Control", cacheControl)
	c.JSON(http.StatusOK, list[I]{Items: convert(rows, toItem)})
}
