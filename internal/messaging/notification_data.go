// 用途：定義每種個人通知的 data 型別與登記表，API 契約依登記表輸出。

package messaging

import "github.com/google/uuid"

// NotificationData 登記每種通知的 data 型別。新增通知類型時要一併登記，否則契約匯出失敗。
var NotificationData = map[NotificationType]any{
	NotifyPartyApplicationCreated:       PartyApplicationData{},
	NotifyPartyApplicationAccepted:      PartyApplicationData{},
	NotifyPartyApplicationRejected:      PartyApplicationData{},
	NotifyPartyApplicationAutoCancelled: PartyApplicationCancelledData{},
	NotifyPartyMemberJoined:             PartyMemberData{},
	NotifyPartyMemberKicked:             PartyMemberData{},
	NotifyPartyMemberLeft:               PartyMemberLeftData{},
	NotifyPartyMemberRemoved:            PartyMemberRemovedData{},
	NotifyPartyClosed:                   PartyClosedData{},
	NotifyPartyIdleWarning:              PartyIdleWarningData{},
	NotifyGuildJoinRequestReviewed:      GuildJoinRequestReviewedData{},
}

// PartyRef 是隊伍通知共用的欄位。名稱在寫入通知時一定要有，選填只因為先前寫入的通知沒有。
type PartyRef struct {
	PartyID    uuid.UUID `json:"party_id"`
	PartyTitle string    `json:"party_title,omitempty" doc:"事件發生當下的隊伍名稱，之後改名不更新；較早的通知沒有這個欄位"`
}

// Ref 讓隊伍模組不分通知類型都能補上名稱。
func (r *PartyRef) Ref() *PartyRef { return r }

// PartyApplicationData 是新申請、申請獲准與申請遭拒的 data。
type PartyApplicationData struct {
	PartyRef
	ApplicationID uuid.UUID `json:"application_id"`
}

// PartyApplicationCancelledData 是申請由系統取消的 data。
type PartyApplicationCancelledData struct {
	PartyRef
	ApplicationID uuid.UUID `json:"application_id"`
	Reason        string    `json:"reason"`
}

// PartyMemberData 是成員加入與被踢出的 data。
type PartyMemberData struct {
	PartyRef
	CharacterID uuid.UUID `json:"character_id"`
}

// PartyMemberLeftData 是通知隊長有成員離隊的 data。
type PartyMemberLeftData struct {
	PartyRef
	CharacterIDs []uuid.UUID `json:"character_ids"`
	Reason       string      `json:"reason"`
}

// PartyRemovalReason 是通知本人被移出的原因。其他離隊原因不寄這種通知。
type PartyRemovalReason string

// PartyRemovedByEdit 表示隊長或公會管理者編輯隊伍時移出。
const PartyRemovedByEdit PartyRemovalReason = "REMOVED_BY_EDIT"

// PartyMemberRemovedData 是通知本人因隊伍編輯而被移出的 data。
type PartyMemberRemovedData struct {
	PartyRef
	CharacterIDs []uuid.UUID        `json:"character_ids"`
	Reason       PartyRemovalReason `json:"reason"`
}

// PartyClosedData 是隊伍關閉的 data。
type PartyClosedData struct {
	PartyRef
	CloseReason string `json:"close_reason"`
}

// PartyIdleWarningData 是閒置提醒的 data。
type PartyIdleWarningData struct {
	PartyRef
	Stage string `json:"stage"`
}

// GuildJoinRequestReviewedData 是入會申請審核結果的 data，拒絕理由保留原始純文字。
type GuildJoinRequestReviewedData struct {
	GuildID   uuid.UUID `json:"guild_id"`
	GuildName string    `json:"guild_name,omitempty" doc:"審核當下的公會名稱，之後改名不更新；較早的通知沒有這個欄位"`
	RequestID uuid.UUID `json:"request_id"`
	Status    string    `json:"status"`
	Reason    *string   `json:"reason"`
}
