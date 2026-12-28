// 用途：以鎖定後的隊伍成員決定可移出的角色及帳號是否失去訂閱資格。

package domain

import (
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

// LeaveReason 是成員離隊的原因。隨隊伍關閉而結束的成員由關團流程處理，不在其中。
type LeaveReason string

const (
	LeaveByMember      LeaveReason = "LEFT"
	LeaveKicked        LeaveReason = "KICKED"
	LeaveRemovedByEdit LeaveReason = "REMOVED_BY_EDIT"
	LeaveGuildLeft     LeaveReason = "GUILD_LEFT"
	LeaveGuestExpired  LeaveReason = "GUEST_EXPIRED"
)

// DepartureMember 是仍在隊上的成員；手動佔位沒有角色與帳號。
type DepartureMember struct {
	ID          uuid.UUID
	CharacterID *uuid.UUID
	AccountID   *uuid.UUID
	Leader      bool
}

// DepartureRequest 僅能指定自行離隊的角色、全部離隊或踢出的成員之一。
type DepartureRequest struct {
	CharacterID *uuid.UUID
	All         bool
	KickID      *uuid.UUID
}

// Departure 包含同一帳號本次移出的角色，或一批沒有帳號的手動佔位。
type Departure struct {
	MemberIDs         []uuid.UUID
	CharacterIDs      []uuid.UUID
	AccountID         uuid.UUID
	LeaderID          uuid.UUID
	LeaderCharacterID uuid.UUID
	ActorAccountID    uuid.UUID
	ActorCharacterID  *uuid.UUID
	Reason            LeaveReason
	Revoke            bool
}

// PlanDeparture 保護隊長角色，最後一個角色離隊時才標記帳號需重新判斷訂閱資格。
func (p Policy) PlanDeparture(actor uuid.UUID, guildOfficer bool, roster []DepartureMember, req DepartureRequest) (Departure, error) {
	var plan Departure
	if req.KickID != nil {
		if req.All || req.CharacterID != nil {
			return Departure{}, ErrInvalid
		}
	} else if req.All == (req.CharacterID != nil) {
		return Departure{}, ErrInvalid
	}
	for _, m := range roster {
		if m.Leader && m.AccountID != nil && m.CharacterID != nil {
			plan.LeaderID = *m.AccountID
			plan.LeaderCharacterID = *m.CharacterID
		}
	}
	if actor == uuid.Nil || plan.LeaderID == uuid.Nil {
		return Departure{}, apperr.ErrForbidden
	}
	if req.KickID != nil && !p.CanManage(actor == plan.LeaderID, guildOfficer) {
		return Departure{}, apperr.ErrForbidden
	}
	plan.Reason = LeaveByMember
	for _, m := range roster {
		if req.KickID != nil {
			if m.ID != *req.KickID {
				continue
			}
			if m.Leader {
				return Departure{}, ErrLeaderCannotLeave
			}
			if m.CharacterID == nil {
				plan.MemberIDs = []uuid.UUID{m.ID}
				plan.Reason = LeaveRemovedByEdit
				return plan, nil
			}
			if m.AccountID == nil || *m.AccountID == actor {
				return Departure{}, apperr.ErrForbidden
			}
			plan.Reason = LeaveKicked
		} else {
			if m.AccountID == nil || *m.AccountID != actor || m.CharacterID == nil {
				continue
			}
			if req.CharacterID != nil && *req.CharacterID != *m.CharacterID {
				continue
			}
			if m.Leader {
				continue
			}
		}
		plan.AccountID = *m.AccountID
		plan.MemberIDs = append(plan.MemberIDs, m.ID)
		plan.CharacterIDs = append(plan.CharacterIDs, *m.CharacterID)
	}
	if len(plan.MemberIDs) == 0 {
		if actor == plan.LeaderID && (req.All || (req.CharacterID != nil && *req.CharacterID == plan.LeaderCharacterID)) {
			return Departure{}, ErrLeaderCannotLeave
		}
		return Departure{}, ErrMemberNotFound
	}
	count := 0
	for _, m := range roster {
		if m.AccountID != nil && *m.AccountID == plan.AccountID {
			count++
		}
	}
	plan.Revoke = count == len(plan.MemberIDs)
	return plan, nil
}
