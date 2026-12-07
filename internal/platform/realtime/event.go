// 用途：定義即時推播事件的共用結構、Redis 頻道名稱與需要特殊派送語意的事件類型常數。

package realtime

import (
	"encoding/json"
	"time"
)

// EventsChannel 是即時事件推播用的 Redis Pub/Sub 頻道。
const EventsChannel = "rt:events"

// EventSubscriptionRevoked 表示使用者的房間訂閱資格已失效。
// 派送者對這類事件不套用過期丟棄規則，會持續重試直到送達。
const EventSubscriptionRevoked = "subscription.revoked"

// Event 是待寫入 outbox 並推送到指定房間的即時事件。
type Event struct {
	Room string
	Type string
	Data any
}

// WireEvent 是發布到 rt:events 並轉送給 WebSocket 客戶端的 JSON 訊息格式。
type WireEvent struct {
	ID   string          `json:"id"`
	Room string          `json:"room"`
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
	TS   time.Time       `json:"ts"`
}
