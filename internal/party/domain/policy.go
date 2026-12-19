// 用途：PartyPolicy——所有「因隊伍種類而異」的規則唯一放在這裡（純函式，不碰 I/O）。
// 用例與 handler 不得自行判斷 kind／scope／timing。

package domain

import "github.com/google/uuid"

// Policy 是一支隊伍的種類組合，規則都由它推導。
type Policy struct {
	Kind   Kind
	Scope  Scope
	Timing Timing
}

// GuestsMayParticipate 回報是否開放訪客參與（也是訪客能否建立）：只有公開且即時的隊伍。
func (p Policy) GuestsMayParticipate() bool {
	return p.Scope == ScopePublic && p.Timing == TimingImmediate
}

// ApplicantIdentity 是持有帳號鎖時取得的參與者身分。
type ApplicantIdentity struct {
	Guest         bool
	DiscordLinked bool
}

// CheckApplicant 檢查申請及入隊資格。進房看狀態不要求綁定 Discord。
func (p Policy) CheckApplicant(actor ApplicantIdentity, allowUnlinked bool) error {
	if actor.Guest && !p.GuestsMayParticipate() {
		return ErrGuestNotAllowed
	}
	if !allowUnlinked && (actor.Guest || !actor.DiscordLinked) {
		return ErrUnlinkedNotAllowed
	}
	return nil
}

// VisitorsAllowed 回報是否能以自己的角色進房看隊伍狀態，不占用席位：公開的一般與快速隊伍。
func (p Policy) VisitorsAllowed() bool { return p.Scope == ScopePublic }

// VisitorChatAllowed 回報看房者能否收發隊聊：只有公開隊伍的開放房與密碼房，審核房只給在隊者。
func (p Policy) VisitorChatAllowed(requiresApproval bool) bool {
	return p.VisitorsAllowed() && !requiresApproval
}

// SlotConditionsAllowed 回報席位能否設職業、等級與必填條件：只有一般隊伍；快速隊伍的條件會被清除。
func (p Policy) SlotConditionsAllowed() bool { return p.Kind == KindStandard }

// Exclusive 回報加入是否佔用活動排他：即時隊伍（含快速）一律佔用，預約隊伍不佔用。
func (p Policy) Exclusive() bool { return p.Timing == TimingImmediate }

// InPublicList 回報是否出現在公開列表：公會隊伍只出現在公會列表。
func (p Policy) InPublicList() bool { return p.Scope == ScopePublic }

// CanManage 回報操作者能否管理隊伍（審核、踢人、改設定、關閉）：隊長；公會隊伍另加公會會長與幹部。
// 管理員只能強制關閉，不在這裡判斷。
func (p Policy) CanManage(isLeader, isGuildOfficer bool) bool {
	return isLeader || (p.RequiresGuild() && isGuildOfficer)
}

// Supported 公會只開放一般隊伍。
func (p Policy) Supported() bool {
	return (p.InPublicList() && p.Kind.Valid()) || (p.RequiresGuild() && p.Kind == KindStandard)
}

// RequiresGuild 表示參與和管理都需具備現任會員資格。
func (p Policy) RequiresGuild() bool { return p.Scope == ScopeGuild }

// 公會配對只能建立預約的一般公會隊伍。
func (p Policy) canMatch() bool {
	return p.Kind == KindStandard && p.RequiresGuild() && p.Timing == TimingScheduled
}

// GuildOfficer 只有所屬公會的會長與幹部具有管理權。
func (p Policy) GuildOfficer(role string) bool {
	return p.RequiresGuild() && (role == "LEADER" || role == "OFFICER")
}

// ValidGuildID 檢查種類、範圍與公會 ID 是否一致。
func (p Policy) ValidGuildID(guildID *uuid.UUID) bool {
	if !p.Supported() {
		return false
	}
	if p.RequiresGuild() {
		return guildID != nil && *guildID != uuid.Nil
	}
	return guildID == nil
}

// CanView 檢查範圍與會員資格。隱藏、密碼與關閉後的限制由檢視規則另行判斷。
func (p Policy) CanView(guildID *uuid.UUID, isMember bool) bool {
	return p.ValidGuildID(guildID) && (!p.RequiresGuild() || isMember)
}

// CanPlaceCharacter 直接放入自己的角色是隊長專屬權限。
func (p Policy) CanPlaceCharacter(isLeader bool) bool { return isLeader }

// CanToggleSlotOpen 切換未佔用席位的招募開關是房主專屬權限。
func (p Policy) CanToggleSlotOpen(isLeader bool) bool { return isLeader }

// CanConfirmLiveness 限制快速隊伍僅能由房主確認，一般隊伍則開放給在隊成員。
func (p Policy) CanConfirmLiveness(member, leader bool) bool {
	return p.Supported() && member && (!p.LeaderOnlyIdle() || leader)
}

// CanChat 只依仍在隊的成員資格授權。讀取看整個帳號，發言只看目前角色。
func (p Policy) CanChat(status Status, member bool) bool {
	return p.Supported() && member && (status == StatusRecruiting || status == StatusActive || status == StatusHidden)
}

// SchedulingAllowed 回報能否預約開始時間：快速隊伍一律即時。
func (p Policy) SchedulingAllowed() bool { return p.Kind != KindQuick }

// OpenRoomChannelPublic 回報詳情是否公開遊戲頻道，只有快速開放房適用。
func (p Policy) OpenRoomChannelPublic(requiresPassword, requiresApproval bool) bool {
	return p.Kind == KindQuick && !requiresPassword && !requiresApproval
}

// CardChannelPublic 只讓公開列表可見的開放房在卡片顯示頻道。
func (p Policy) CardChannelPublic(status Status, requiresPassword, requiresApproval bool) bool {
	return p.InPublicList() && (status == StatusRecruiting || status == StatusActive) && !requiresPassword && !requiresApproval
}

// QuickJoinAllowed 僅允許公開列表可見的即時開放房參與跨房快速加入。
func (p Policy) QuickJoinAllowed(status Status, requiresPassword, requiresApproval bool) bool {
	return p.Supported() && p.Exclusive() && p.CardChannelPublic(status, requiresPassword, requiresApproval)
}

// DirectJoinAllowed 回報這種隊伍能否直接加入（免申請）：開放房與密碼房（免審核）皆可，審核房不行。
func (p Policy) DirectJoinAllowed(requiresApproval bool) bool {
	return !requiresApproval
}

// ApplicationAllowed 回報這種隊伍能否用申請加入：一般隊伍可走申請（免審核時同一交易內自動接受）；
// 快速隊伍免審核時只能直接加入，需要審核才走申請。
func (p Policy) ApplicationAllowed(requiresApproval bool) bool {
	return p.Kind == KindStandard || requiresApproval
}

// PasswordExempt 回報隊長帳號在進房、申請或加入時的密碼豁免。
func (p Policy) PasswordExempt(isLeader bool) bool { return isLeader }
