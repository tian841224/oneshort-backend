// 用途：公會成員與申請的狀態轉換，將審核、交接及撤銷資格所需的事實記在領域事件。

package domain

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// MaxReviewReasonLen 是駁回加入申請時理由的字元數上限。
const MaxReviewReasonLen = 500

type JoinStatus string

const (
	JoinPending   JoinStatus = "PENDING"
	JoinCompleted JoinStatus = "JOINED"
)

type ReviewAction string

const (
	ReviewAccept ReviewAction = "accept"
	ReviewReject ReviewAction = "reject"
)

func (a ReviewAction) Valid() bool { return a == ReviewAccept || a == ReviewReject }

func ParseReviewAction(raw string) (ReviewAction, error) {
	a := ReviewAction(raw)
	if !a.Valid() {
		return "", ErrInvalid
	}
	return a, nil
}

// JoinRequestDecision 是加入申請審核後的狀態。
type JoinRequestDecision string

const (
	JoinRequestAccepted JoinRequestDecision = "ACCEPTED"
	JoinRequestRejected JoinRequestDecision = "REJECTED"
)

// Decision 回傳審核後的申請狀態，入會 API 本身另以 JOINED 表示已加入。
func (a ReviewAction) Decision() JoinRequestDecision {
	switch a {
	case ReviewAccept:
		return JoinRequestAccepted
	case ReviewReject:
		return JoinRequestRejected
	default:
		return ""
	}
}

func ParseAssignableRole(raw string) (Role, error) {
	role := Role(raw)
	if !role.Assignable() {
		return "", ErrInvalid
	}
	return role, nil
}

// Assignable 只允許職務調整，會長必須透過轉讓或離會交接。
func (r Role) Assignable() bool { return r == RoleMember || r == RoleOfficer }

type JoinRequestCreated struct {
	GuildID, RequestID uuid.UUID
}

type JoinRequestReviewed struct {
	GuildID, RequestID, AccountID uuid.UUID
	Status                        JoinRequestDecision
	Reason                        *string
}

type MemberJoined struct {
	GuildID, AccountID uuid.UUID
}

type MemberLeft struct {
	GuildID, AccountID uuid.UUID
}

type MemberRoleChanged struct {
	GuildID, AccountID uuid.UUID
	Previous, Role     Role
}

// LostManagement 失去幹部資格時，公會與隊伍房間需依同一職務異動撤銷權限。
func (e MemberRoleChanged) LostManagement() bool {
	return e.Previous.IsOfficerOrHigher() && !e.Role.IsOfficerOrHigher()
}

func (JoinRequestCreated) isGuildEvent()  {}
func (JoinRequestReviewed) isGuildEvent() {}
func (MemberJoined) isGuildEvent()        {}
func (MemberLeft) isGuildEvent()          {}
func (MemberRoleChanged) isGuildEvent()   {}

// RequestJoin 待審不占名額，密碼比對結果必須來自目前鎖定的公會設定。
func (g *Guild) RequestJoin(accountID, requestID uuid.UUID, passwordVerified bool, memberCount int32) (JoinStatus, error) {
	if !g.s.IsActive {
		return "", ErrNotFound
	}
	switch g.s.JoinMode {
	case JoinModeApproval:
		g.events = append(g.events, JoinRequestCreated{GuildID: g.s.ID, RequestID: requestID})
		return JoinPending, nil
	case JoinModePassword:
		if !passwordVerified {
			return "", ErrPasswordIncorrect
		}
	case JoinModeOpen:
	default:
		return "", ErrJoinModeInvalid
	}
	if err := g.admit(accountID, memberCount); err != nil {
		return "", err
	}
	return JoinCompleted, nil
}

func (g *Guild) admit(accountID uuid.UUID, memberCount int32) error {
	if g.s.Capacity != nil && memberCount >= *g.s.Capacity {
		return ErrFull
	}
	g.events = append(g.events, MemberJoined{GuildID: g.s.ID, AccountID: accountID})
	return nil
}

// ReviewJoinRequest 既有待審申請在公會變更加入方式後仍可審核。只有核准時才檢查名額。
func (g *Guild) ReviewJoinRequest(requestID, applicantID uuid.UUID, action ReviewAction, reason *string, memberCount int32) error {
	if !g.s.IsActive {
		return ErrNotFound
	}
	if !action.Valid() {
		return ErrInvalid
	}
	if reason != nil {
		if action != ReviewReject || !utf8.ValidString(*reason) || strings.ContainsRune(*reason, '\x00') || utf8.RuneCountInString(*reason) > MaxReviewReasonLen {
			return ErrInvalid
		}
	}
	if action == ReviewAccept {
		if err := g.admit(applicantID, memberCount); err != nil {
			return err
		}
	}
	g.events = append(g.events, JoinRequestReviewed{
		GuildID: g.s.ID, RequestID: requestID, AccountID: applicantID, Status: action.Decision(), Reason: clonePtr(reason),
	})
	return nil
}

// ChangeRole 調整另一位成員的職務，重複指定現職不重送事件。
func (g *Guild) ChangeRole(actor Actor, caller Role, targetID uuid.UUID, current, next Role) error {
	if !next.Assignable() {
		return ErrInvalid
	}
	if err := canChangeRole(actor, g.s.IsActive, caller, current); err != nil {
		return err
	}
	if current != next {
		g.roleChanged(targetID, current, next)
	}
	return nil
}

// Transfer 原會長降為一般成員，新任會長同時取得管理權。
func (g *Guild) Transfer(actor Actor, callerID uuid.UUID, caller Role, targetID uuid.UUID, current Role) error {
	if err := canChangeRole(actor, g.s.IsActive, caller, current); err != nil {
		return err
	}
	g.roleChanged(callerID, RoleLeader, RoleMember)
	g.roleChanged(targetID, current, RoleLeader)
	return nil
}

func (g *Guild) roleChanged(id uuid.UUID, current, next Role) {
	g.events = append(g.events, MemberRoleChanged{GuildID: g.s.ID, AccountID: id, Previous: current, Role: next})
}

// Leave 會長離會時須由鎖定的接任者承接；沒有其他成員時解散公會。
func (g *Guild) Leave(actor Actor, callerID uuid.UUID, role Role, successorID uuid.UUID, successor Role, now time.Time) error {
	if err := RequireGuildMember(actor, role); err != nil {
		return err
	}
	if role == RoleLeader {
		if successorID == uuid.Nil {
			return g.Disband(now)
		}
		if !successor.Assignable() {
			return ErrMemberNotFound
		}
		g.roleChanged(successorID, successor, RoleLeader)
	}
	g.events = append(g.events, MemberLeft{GuildID: g.s.ID, AccountID: callerID})
	return nil
}

func (g *Guild) Kick(actor Actor, caller Role, targetID uuid.UUID, target Role) error {
	if err := CanKick(actor, caller, target); err != nil {
		return err
	}
	g.events = append(g.events, MemberLeft{GuildID: g.s.ID, AccountID: targetID})
	return nil
}

// AccountMembership 記錄同一帳號在指定公會的資格與尚未結案的申請。空職務代表未入會。
type AccountMembership struct {
	AccountID uuid.UUID
	Role      Role
	JoinedAt  time.Time
	RequestID uuid.UUID
}

// AccountMerge 僅在來源具會員資格時回傳要寫入目標的職務及入會時間。
type AccountMerge struct {
	Role              Role
	JoinedAt          time.Time
	TransferRequestID uuid.UUID
	CancelRequestIDs  []uuid.UUID
	Events            []Event
}

// MergeAccounts 保留較高職務及較早入會時間。合併既有資格不占新名額，也不構成審核決定。
func MergeAccounts(guildID uuid.UUID, source, target AccountMembership) AccountMerge {
	var result AccountMerge
	if source.Role.Valid() || target.Role.Valid() {
		for _, id := range []uuid.UUID{source.RequestID, target.RequestID} {
			if id != uuid.Nil {
				result.CancelRequestIDs = append(result.CancelRequestIDs, id)
			}
		}
	} else if source.RequestID != uuid.Nil {
		if target.RequestID == uuid.Nil {
			result.TransferRequestID = source.RequestID
		} else {
			result.CancelRequestIDs = []uuid.UUID{source.RequestID}
		}
	}
	if !source.Role.Valid() {
		return result
	}
	result.Role, result.JoinedAt = source.Role, source.JoinedAt
	result.Events = append(result.Events, MemberLeft{GuildID: guildID, AccountID: source.AccountID})
	if !target.Role.Valid() {
		result.Events = append(result.Events, MemberJoined{GuildID: guildID, AccountID: target.AccountID})
		return result
	}
	if target.JoinedAt.Before(result.JoinedAt) {
		result.JoinedAt = target.JoinedAt
	}
	if target.Role == RoleLeader || source.Role == RoleMember {
		result.Role = target.Role
	}
	if result.Role != target.Role {
		result.Events = append(result.Events, MemberRoleChanged{
			GuildID: guildID, AccountID: target.AccountID, Previous: target.Role, Role: result.Role,
		})
	}
	return result
}
