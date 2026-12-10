// 用途：PartyPolicy——所有「因隊伍種類而異」的規則唯一放在這裡（純函式，不碰 I/O）。
// 用例與 handler 不得自行判斷 kind／scope／timing；規則來源是 design/03 §1.3 的矩陣。
// 只實作目前有呼叫端的規則，其餘規則（入隊方式、visitor、確認仍在等）隨第一個使用它的用例加入。

package domain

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

// SlotConditionsAllowed 回報席位能否設職業、等級與必填條件：只有一般隊伍；快速隊伍的條件會被清除。
func (p Policy) SlotConditionsAllowed() bool { return p.Kind == KindStandard }

// Exclusive 回報加入是否佔用活動排他：即時隊伍（含快速）一律佔用，預約隊伍不佔用。
func (p Policy) Exclusive() bool { return p.Timing == TimingImmediate }

// PasswordAndApprovalMayCoexist 回報密碼與審核能否同時開啟：快速隊伍不行。
func (p Policy) PasswordAndApprovalMayCoexist() bool { return p.Kind != KindQuick }

// InPublicList 回報是否出現在公開列表：公會隊伍只出現在公會列表。
func (p Policy) InPublicList() bool { return p.Scope == ScopePublic }

// CanManage 回報操作者能否管理隊伍（審核、踢人、改設定、關閉）：隊長；公會隊伍另加公會會長與幹部。
// 管理員只能強制關閉，不在這裡判斷。
func (p Policy) CanManage(isLeader, isGuildOfficer bool) bool {
	return isLeader || (p.Scope == ScopeGuild && isGuildOfficer)
}
