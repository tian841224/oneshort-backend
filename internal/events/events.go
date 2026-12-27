// Package events 集中定義全系統推送給 WebSocket 客戶端的即時事件類型與 payload 結構。
//
// 用途：作為即時事件契約的唯一來源，供發送端組裝事件與後續匯出前端型別時反射讀取。
package events

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// 即時事件類型常數。
const (
	TypeSystemOnlineCount             = "system.online_count"
	TypeSystemOnlineCharactersChanged = "system.online_characters_changed"
	TypeDirectRoomChanged             = "direct.room_changed"
	TypeSystemAnnouncementsChanged    = "system.announcements.changed"
	TypeSystemNoticeUpdated           = "system.notice.updated"
	TypeCharacterUpdated              = "character.updated"
	TypeNotificationCreated           = "notification.created"
	TypeChatMessageCreated            = "chat.message_created"
	TypePartiesChanged                = "parties.changed"
	TypePartyApplicationCreated       = "party.application_created"
	TypePartyApplicationCancelled     = "party.application_cancelled"
	TypePartyMemberJoined             = "party.member_joined"
	TypePartyMemberLeft               = "party.member_left"
	TypePartyUpdated                  = "party.updated"
	TypePartyStatusChanged            = "party.status_changed"
	TypePartyIdleWarning              = "party.idle_warning"
	TypePartyClosed                   = "party.closed"
	TypeGuildCreated                  = "guild.created"
	TypeGuildUpdated                  = "guild.updated"
	TypeGuildDisbanded                = "guild.disbanded"
	TypeGuildMemberJoined             = "guild.member_joined"
	TypeGuildMemberLeft               = "guild.member_left"
	TypeGuildMemberRoleChanged        = "guild.member_role_changed"
	TypeGuildJoinRequestCreated       = "guild.join_request.created"
	TypeGuildJoinRequestReviewed      = "guild.join_request.reviewed"
	TypeGuildAnnouncementCreated      = "guild.announcement.created"
	TypeGuildAnnouncementUpdated      = "guild.announcement.updated"
	TypeGuildAnnouncementDeleted      = "guild.announcement.deleted"
	TypeGuildMatchCompleted           = "guild.match.completed"
	TypeGuildMatchAssigned            = "guild.match.assigned"
)

// SystemAnnouncementsChanged 通知所有連線重讀公開公告，不攜帶內容或作者。
type SystemAnnouncementsChanged struct{}

// SystemNoticeUpdated 通知所有連線重新取得跑馬燈，包含已清除的情況。
type SystemNoticeUpdated struct{}

// SystemOnlineCount 是 system.online_count 的 payload，由排程定期推送至 broadcast 房間。
type SystemOnlineCount struct {
	OnlineCount int64 `json:"online_count"`
}

// SystemOnlineCharactersChanged 通知大廳重新讀取線上名單，不揭露連線識別。
type SystemOnlineCharactersChanged struct{}

// DirectRoomChanged 提醒個人房間重讀私訊清單，不在清單通知傳遞原文。
type DirectRoomChanged struct {
	RoomID uuid.UUID `json:"room_id"`
}

// CharacterUpdated 是 character.updated 的 payload，角色更新或停用時推送至對應帳號的個人房間。
type CharacterUpdated struct {
	CharacterID uuid.UUID `json:"character_id"`
	PlayerCode  *string   `json:"player_code"`
	Name        string    `json:"name"`
	JobClassID  int16     `json:"job_class_id"`
	Level       int16     `json:"level"`
	IsActive    bool      `json:"is_active"`
}

// NotificationActor 是 notification.created 中觸發通知的角色顯示資訊。
type NotificationActor struct {
	ID         uuid.UUID `json:"id"`
	PlayerCode *string   `json:"player_code"`
	Name       string    `json:"name"`
	JobClassID int16     `json:"job_class_id"`
	Level      int16     `json:"level"`
}

// NotificationCreated 是 notification.created 的 payload，新通知寫入時推送至目標帳號的個人房間。
type NotificationCreated struct {
	NotificationID uuid.UUID          `json:"notification_id"`
	Type           string             `json:"type"`
	Data           json.RawMessage    `json:"data"`
	Actor          *NotificationActor `json:"actor"`
	CreatedAt      time.Time          `json:"created_at"`
}

// ChatSender 是聊天發送角色的顯示資料。
type ChatSender struct {
	ID         uuid.UUID `json:"id"`
	PlayerCode *string   `json:"player_code"`
	Name       string    `json:"name"`
	JobClassID int16     `json:"job_class_id"`
	Level      int16     `json:"level"`
}

// ChatMention 是聊天訊息 tag 的角色，名稱取讀取當下的資料。
type ChatMention struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// ChatMessageCreated 在大廳和隊伍傳送純文字，公會則只傳送清洗後的 HTML。
// Mention 只在大廳與隊伍聊天可能有值，沒有 tag 或 tag 不成立時是 null。
type ChatMessageCreated struct {
	MessageID string       `json:"message_id"`
	Body      string       `json:"body,omitempty"`
	BodyHTML  string       `json:"body_html,omitempty"`
	Sender    ChatSender   `json:"sender"`
	Mention   *ChatMention `json:"mention"`
	CreatedAt time.Time    `json:"created_at"`
}

// PartiesChanged 通知公開或所屬公會的隊伍列表有變動，客戶端依 revision 判斷是否重新讀取。
// 只送 ID 與版本，不帶任何隊伍內容（內容要靠 REST 依權限讀取）。
type PartiesChanged struct {
	PartyID  uuid.UUID `json:"party_id"`
	Revision int64     `json:"revision"`
}

// PartyApplicationCreated 是 party.application_created 的 payload：隊伍收到一筆待審申請（送隊伍房間，供管理者重讀申請列表）。
type PartyApplicationCreated struct {
	PartyID       uuid.UUID `json:"party_id"`
	ApplicationID uuid.UUID `json:"application_id"`
}

// PartyApplicationCancelled 是 party.application_cancelled 的 payload：申請人取消了待審申請（送隊伍房間）。
type PartyApplicationCancelled struct {
	PartyID       uuid.UUID `json:"party_id"`
	ApplicationID uuid.UUID `json:"application_id"`
}

// PartyMemberJoined 是 party.member_joined 的 payload：有成員加入隊伍（送隊伍房間），只帶 ID 與版本。
type PartyMemberJoined struct {
	PartyID  uuid.UUID `json:"party_id"`
	Revision int64     `json:"revision"`
}

// PartyMemberLeft 表示成員離隊或被移出，同一操作依離隊帳號各推送一次。
type PartyMemberLeft struct {
	PartyID  uuid.UUID `json:"party_id"`
	Revision int64     `json:"revision"`
}

// PartyUpdated 提醒隊伍房間的訂閱者依版本重新讀取詳情。
type PartyUpdated struct {
	PartyID  uuid.UUID `json:"party_id"`
	Revision int64     `json:"revision"`
}

// PartyStatusChanged 通知隊伍房間招募中、已滿員與隱藏之間的狀態切換。
type PartyStatusChanged struct {
	PartyID  uuid.UUID `json:"party_id"`
	Status   string    `json:"status"`
	Revision int64     `json:"revision"`
}

// PartyIdleWarning 提醒一般隊伍的成員可確認仍在。快速隊伍只發房主個人通知。
type PartyIdleWarning struct {
	PartyID  uuid.UUID `json:"party_id"`
	Revision int64     `json:"revision"`
	Stage    string    `json:"stage"`
}

// PartyClosed 通知隊伍房間關閉原因及最終版本。
type PartyClosed struct {
	PartyID     uuid.UUID `json:"party_id"`
	Revision    int64     `json:"revision"`
	CloseReason string    `json:"close_reason"`
}

// GuildCreated 是 guild.created 的 payload，通知公會房間已建立。
type GuildCreated struct {
	GuildID uuid.UUID `json:"guild_id"`
}

// GuildUpdated 是 guild.updated 的 payload，通知公會房間資料有變動。
type GuildUpdated struct {
	GuildID uuid.UUID `json:"guild_id"`
}

// GuildDisbanded 是 guild.disbanded 的 payload，通知公會房間與成員公會已解散。
type GuildDisbanded struct {
	GuildID uuid.UUID `json:"guild_id"`
}

type GuildMemberJoined struct {
	GuildID   uuid.UUID `json:"guild_id"`
	AccountID uuid.UUID `json:"account_id"`
}

type GuildMemberLeft struct {
	GuildID   uuid.UUID `json:"guild_id"`
	AccountID uuid.UUID `json:"account_id"`
}

type GuildMemberRoleChanged struct {
	GuildID   uuid.UUID `json:"guild_id"`
	AccountID uuid.UUID `json:"account_id"`
	Role      string    `json:"role"`
}

type GuildJoinRequestCreated struct {
	GuildID   uuid.UUID `json:"guild_id"`
	RequestID uuid.UUID `json:"request_id"`
}

// GuildJoinRequestReviewed 只送給申請人，拒絕理由保留原始純文字。
type GuildJoinRequestReviewed struct {
	GuildID   uuid.UUID `json:"guild_id"`
	RequestID uuid.UUID `json:"request_id"`
	Status    string    `json:"status"`
	Reason    *string   `json:"reason"`
}

// GuildAnnouncementChanged 通知公會成員重新讀取公告列表。
type GuildAnnouncementChanged struct {
	GuildID        uuid.UUID `json:"guild_id"`
	AnnouncementID uuid.UUID `json:"announcement_id"`
}

// GuildMatchCompleted 讓公會成員更新配對歷史，不包含個人入選資訊。
type GuildMatchCompleted struct {
	GuildID    uuid.UUID `json:"guild_id"`
	RunID      uuid.UUID `json:"run_id"`
	PartyCount int       `json:"party_count"`
}

// GuildMatchAssigned 每支隊伍只列出收件帳號自己的角色。
type GuildMatchAssigned struct {
	GuildID      uuid.UUID   `json:"guild_id"`
	RunID        uuid.UUID   `json:"run_id"`
	PartyID      uuid.UUID   `json:"party_id"`
	CharacterIDs []uuid.UUID `json:"character_ids"`
}

// All 登記所有已定義的即時事件類型與其對應的 payload 結構範例。
var All = map[string]any{
	TypeSystemOnlineCount:             SystemOnlineCount{},
	TypeSystemOnlineCharactersChanged: SystemOnlineCharactersChanged{},
	TypeDirectRoomChanged:             DirectRoomChanged{},
	TypeSystemAnnouncementsChanged:    SystemAnnouncementsChanged{},
	TypeSystemNoticeUpdated:           SystemNoticeUpdated{},
	TypeCharacterUpdated:              CharacterUpdated{},
	TypeNotificationCreated:           NotificationCreated{},
	TypeChatMessageCreated:            ChatMessageCreated{},
	TypePartiesChanged:                PartiesChanged{},
	TypePartyApplicationCreated:       PartyApplicationCreated{},
	TypePartyApplicationCancelled:     PartyApplicationCancelled{},
	TypePartyMemberJoined:             PartyMemberJoined{},
	TypePartyMemberLeft:               PartyMemberLeft{},
	TypePartyUpdated:                  PartyUpdated{},
	TypePartyStatusChanged:            PartyStatusChanged{},
	TypePartyIdleWarning:              PartyIdleWarning{},
	TypePartyClosed:                   PartyClosed{},
	TypeGuildCreated:                  GuildCreated{},
	TypeGuildUpdated:                  GuildUpdated{},
	TypeGuildDisbanded:                GuildDisbanded{},
	TypeGuildMemberJoined:             GuildMemberJoined{},
	TypeGuildMemberLeft:               GuildMemberLeft{},
	TypeGuildMemberRoleChanged:        GuildMemberRoleChanged{},
	TypeGuildJoinRequestCreated:       GuildJoinRequestCreated{},
	TypeGuildJoinRequestReviewed:      GuildJoinRequestReviewed{},
	TypeGuildAnnouncementCreated:      GuildAnnouncementChanged{},
	TypeGuildAnnouncementUpdated:      GuildAnnouncementChanged{},
	TypeGuildAnnouncementDeleted:      GuildAnnouncementChanged{},
	TypeGuildMatchCompleted:           GuildMatchCompleted{},
	TypeGuildMatchAssigned:            GuildMatchAssigned{},
}
