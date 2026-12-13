// 用途：訪客退出後，依原本席位順序決定是否交接隊長或關團。

package domain

import "github.com/google/uuid"

// GuestDeparture 的 SuccessorID 是接手隊長的成員 ID；無人接手時改走全隊關閉流程。
type GuestDeparture struct {
	Departure
	SuccessorID uuid.UUID
	Close       bool
}

// PlanGuestDeparture 接受依席位順序排列的在隊名單，手動佔位不能接任隊長。
func (p Policy) PlanGuestDeparture(guest uuid.UUID, roster []DepartureMember) (GuestDeparture, error) {
	if guest == uuid.Nil || !p.GuestsMayParticipate() {
		return GuestDeparture{}, ErrInvalid
	}
	var plan GuestDeparture
	var firstOther uuid.UUID
	for _, member := range roster {
		if member.CharacterID == nil || member.AccountID == nil {
			continue
		}
		if member.Leader {
			plan.LeaderID = *member.AccountID
			plan.LeaderCharacterID = *member.CharacterID
		}
		if *member.AccountID == guest {
			plan.MemberIDs = append(plan.MemberIDs, member.ID)
			plan.CharacterIDs = append(plan.CharacterIDs, *member.CharacterID)
		} else if firstOther == uuid.Nil {
			firstOther = member.ID
		}
	}
	if len(plan.MemberIDs) == 0 {
		return GuestDeparture{}, ErrMemberNotFound
	}
	plan.Reason = "GUEST_EXPIRED"
	plan.AccountID = guest
	plan.Revoke = true
	// 隊長席位可能已隨帳號刪除，此時也要按席位順序補交接。
	if plan.LeaderID == guest || plan.LeaderID == uuid.Nil {
		plan.SuccessorID = firstOther
		plan.Close = firstOther == uuid.Nil
	}
	return plan, nil
}
