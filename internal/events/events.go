// Package events 定義即時事件（WebSocket 推給前端的訊息）`data` 欄位的 Go 型別，全部手寫。
//
// 用途：後端要推送即時事件時用這裡的型別。api/events.yaml 是給前端看的同一份內容，
// 本套件的測試會比對兩邊，不一致就失敗，所以改事件時兩邊要一起改。
//
// 規則（docs/design/05 §2.3）：只放 ID、revision，以及前端不呼叫 REST 就無法顯示的最少欄位；
// 不放敏感資料。JSON 欄位名用 snake_case。沒有 omitempty 的欄位在 api/events.yaml 中必須列為 required。
package events

// SystemResync（system.resync）：要求前端重新訂閱，並透過 REST 重新載入目前畫面。
type SystemResync struct{}

// All 是「事件類型 → payload 型別」的對照表。每個新事件都要加到這裡。
var All = map[string]any{
	"system.resync": SystemResync{},
}
