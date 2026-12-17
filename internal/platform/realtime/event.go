// 用途：定義即時推播事件的共用結構、房間名稱輔助函式、Redis 頻道名稱與需要特殊派送語意的事件類型常數。

package realtime

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
)

// EventsChannel 是即時事件推播用的 Redis Pub/Sub 頻道。
const EventsChannel = "rt:events"

// 具特殊派送或控制語意的即時事件類型。
const (
	// EventSubscriptionRevoked 表示使用者的房間訂閱資格已失效。
	// 派送者對這類事件不套用過期丟棄規則，會持續重試直到送達；gateway 收到後會先移除訂閱再轉送給該帳號。
	EventSubscriptionRevoked = "subscription.revoked"
	// EventSystemResync 要求客戶端重新訂閱私密房間並以 REST 重新讀取目前畫面資料。
	EventSystemResync = "system.resync"
)

// 內建公開房間名稱。
const (
	RoomBroadcast     = "broadcast"
	RoomLobby         = "lobby"
	RoomPartiesPublic = "parties:public"
)

// 房間名稱前綴。
const (
	RoomPrefixAccount = "account"
	RoomPrefixParty   = "party"
	RoomPrefixGuild   = "guild"
)

// AccountRoom 回傳帳號的個人房間名稱。
func AccountRoom(accountID uuid.UUID) string {
	return RoomPrefixAccount + ":" + accountID.String()
}

// PartyRoom 回傳隊伍狀態房間名稱（不含聊天）。
func PartyRoom(partyID uuid.UUID) string {
	return RoomPrefixParty + ":" + partyID.String()
}

// PartyChatRoom 回傳隊伍聊天房間名稱。
func PartyChatRoom(partyID uuid.UUID) string {
	return RoomPrefixParty + ":" + partyID.String() + ":chat"
}

// GuildRoom 回傳公會成員房間名稱。
func GuildRoom(guildID uuid.UUID) string {
	return RoomPrefixGuild + ":" + guildID.String()
}

// ParseGuildRoom 只接受公會成員房間的標準名稱，排除幹部房間。
func ParseGuildRoom(room string) (uuid.UUID, bool) {
	raw, ok := strings.CutPrefix(room, RoomPrefixGuild+":")
	if !ok {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil || id.String() != raw {
		return uuid.Nil, false
	}
	return id, true
}

// GuildOfficersRoom 回傳公會幹部房間名稱。
func GuildOfficersRoom(guildID uuid.UUID) string {
	return RoomPrefixGuild + ":" + guildID.String() + ":officers"
}

// IsPublicRoom 回報 room 是否為不需授權的內建公開房間。
func IsPublicRoom(room string) bool {
	return room == RoomBroadcast || room == RoomLobby || room == RoomPartiesPublic
}

// ParseAccountRoom 解析 account:{uuid} 格式的房間並回傳帳號 ID。
func ParseAccountRoom(room string) (uuid.UUID, bool) {
	rest, ok := strings.CutPrefix(room, RoomPrefixAccount+":")
	if !ok {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(rest)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, false
	}
	return id, true
}

// SplitRoom 依第一個冒號切分房間前綴與房間識別部分（例如 "party:<id>:chat" → "party", "<id>:chat"）。
func SplitRoom(room string) (prefix, roomID string, ok bool) {
	prefix, roomID, ok = strings.Cut(room, ":")
	if !ok || prefix == "" || roomID == "" {
		return "", "", false
	}
	return prefix, roomID, true
}

// Event 是待寫入 outbox 並推送到指定房間的即時事件。
type Event struct {
	Room string
	Type string
	Data any
}

// ToRoom 建立送往指定房間的即時事件。
func ToRoom(room, eventType string, data any) Event {
	return Event{
		Room: room,
		Type: eventType,
		Data: data,
	}
}

// ContractEvents 回傳平台層直接送給客戶端的事件類型與 payload 型別零值，
// 供契約匯出器與 events.All 一起輸出。system.resync 的 data 固定是空物件。
func ContractEvents() map[string]any {
	return map[string]any{
		EventSystemResync:        struct{}{},
		EventSubscriptionRevoked: SubscriptionRevoked{},
	}
}

// SubscriptionRevoked 是 subscription.revoked 事件的 payload。
// 支援指定單一房間、多個房間，或依前綴進行範圍撤銷（例如公會成員異動時撤銷該公會與相關隊伍房間）。
type SubscriptionRevoked struct {
	Room         string   `json:"room,omitempty"`
	Rooms        []string `json:"rooms,omitempty"`
	RoomPrefixes []string `json:"room_prefixes,omitempty"`
}

// Matches 回報 targetRoom 是否命中本次撤銷條件。
func (r SubscriptionRevoked) Matches(targetRoom string) bool {
	if r.Room != "" && targetRoom == r.Room {
		return true
	}
	for _, rm := range r.Rooms {
		if rm != "" && targetRoom == rm {
			return true
		}
	}
	for _, p := range r.RoomPrefixes {
		if p != "" && strings.HasPrefix(targetRoom, p) {
			return true
		}
	}
	return false
}

// RevokeSubscriptions 建立送往指定帳號的 subscription.revoked 控制事件。
func RevokeSubscriptions(accountID uuid.UUID, payload SubscriptionRevoked) Event {
	return Event{
		Room: AccountRoom(accountID),
		Type: EventSubscriptionRevoked,
		Data: payload,
	}
}

// WireEvent 是發布到 rt:events 並轉送給 WebSocket 客戶端的 JSON 訊息格式。
type WireEvent struct {
	ID   string          `json:"id"`
	Room string          `json:"room"`
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
	TS   time.Time       `json:"ts"`
}
