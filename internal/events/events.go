// Package events 集中定義全系統推送給 WebSocket 客戶端的即時事件類型與 payload 結構。
//
// 用途：作為即時事件契約的唯一來源，供發送端組裝事件與後續匯出前端型別時反射讀取。
package events

import "github.com/google/uuid"

// 即時事件類型常數。
const (
	TypeSystemOnlineCount = "system.online_count"
	TypeCharacterUpdated  = "character.updated"
)

// SystemOnlineCount 是 system.online_count 的 payload，由排程定期推送至 broadcast 房間。
type SystemOnlineCount struct {
	OnlineCount int64 `json:"online_count"`
}

// CharacterUpdated 是 character.updated 的 payload，角色更新或停用時推送至對應帳號的個人房間。
type CharacterUpdated struct {
	CharacterID uuid.UUID `json:"character_id"`
	Code        *string   `json:"code"`
	Name        string    `json:"name"`
	JobClassID  int16     `json:"job_class_id"`
	Level       int16     `json:"level"`
	IsActive    bool      `json:"is_active"`
}

// All 登記所有已定義的即時事件類型與其對應的 payload 結構範例。
var All = map[string]any{
	TypeSystemOnlineCount: SystemOnlineCount{},
	TypeCharacterUpdated:  CharacterUpdated{},
}
