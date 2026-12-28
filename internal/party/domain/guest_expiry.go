// 用途：帳號失去參與資格後，依原本席位順序決定是否交接隊長或關團。

package domain

import "github.com/google/uuid"

// AccountDeparture 的 SuccessorID 是接手隊長的成員 ID；無人接手時改走全隊關閉流程。
type AccountDeparture struct {
	Departure
	SuccessorID uuid.UUID
	Close       bool
}

// PlanGuestDeparture 接受依席位順序排列的在隊名單，手動佔位不能接任隊長。
func (p Policy) PlanGuestDeparture(guest uuid.UUID, roster []DepartureMember) (AccountDeparture, error) {
	if guest == uuid.Nil || !p.GuestsMayParticipate() {
		return AccountDeparture{}, ErrInvalid
	}
	return planAccountDeparture(guest, roster, LeaveGuestExpired)
}

// PlanGuildDeparture 一次移除離會帳號的所有角色，同帳號的其他角色不可接任。
func (p Policy) PlanGuildDeparture(accountID uuid.UUID, roster []DepartureMember) (AccountDeparture, error) {
	if accountID == uuid.Nil || !p.RequiresGuild() || !p.Supported() {
		return AccountDeparture{}, ErrInvalid
	}
	return planAccountDeparture(accountID, roster, LeaveGuildLeft)
}

func planAccountDeparture(accountID uuid.UUID, roster []DepartureMember, reason LeaveReason) (AccountDeparture, error) {
	var plan AccountDeparture
	var firstOther uuid.UUID
	for _, member := range roster {
		if member.CharacterID == nil || member.AccountID == nil {
			continue
		}
		if member.Leader {
			plan.LeaderID = *member.AccountID
			plan.LeaderCharacterID = *member.CharacterID
		}
		if *member.AccountID == accountID {
			plan.MemberIDs = append(plan.MemberIDs, member.ID)
			plan.CharacterIDs = append(plan.CharacterIDs, *member.CharacterID)
		} else if firstOther == uuid.Nil {
			firstOther = member.ID
		}
	}
	if len(plan.MemberIDs) == 0 {
		return AccountDeparture{}, ErrMemberNotFound
	}
	plan.Reason = reason
	plan.AccountID = accountID
	plan.Revoke = true
	// 隊長席位可能已隨帳號刪除，此時也要按席位順序補交接。
	if plan.LeaderID == accountID || plan.LeaderID == uuid.Nil {
		plan.SuccessorID = firstOther
		plan.Close = firstOther == uuid.Nil
	}
	return plan, nil
}
