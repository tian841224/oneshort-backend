// 用途：隊伍詳情與即時訂閱共用帳號在隊伍中的身分判斷。

package party

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

// partyAccess 讓詳情、待審申請與即時房間以同一份公會資格和隊伍資料判斷權限。
func partyAccess(ctx context.Context, q *sqlcgen.Queries, partyID uuid.UUID, p principal.Principal) (sqlcgen.GetPartyAccessRow, error) {
	a, err := q.GetPartyAccess(ctx, sqlcgen.GetPartyAccessParams{PartyID: partyID, AccountID: p.AccountID})
	if db.IsNoRows(err) {
		return sqlcgen.GetPartyAccessRow{}, ErrNotFound
	}
	if err != nil {
		return sqlcgen.GetPartyAccessRow{}, fmt.Errorf("party: 查詢隊伍身分失敗: %w", err)
	}
	if !policyOf(a.Kind, a.Scope, a.Timing).CanView(a.GuildID, p.IsMember() && a.GuildRole != "") {
		return sqlcgen.GetPartyAccessRow{}, ErrNotFound
	}
	return a, nil
}

func viewerOf(a sqlcgen.GetPartyAccessRow) Viewer {
	if domain.Status(a.Status) == domain.StatusClosed {
		return Viewer{}
	}
	policy := policyOf(a.Kind, a.Scope, a.Timing)
	// 同帳號有其他角色在隊，仍可依成員身分訂閱。只有待審申請時只能接收個人通知。
	chat := realtime.RoomAccess{Allowed: policy.CanChat(domain.Status(a.Status), a.IsMember), AfterID: a.ChatAfterID}
	if !a.IsMember && !a.Pending && a.VisitChat && joinable(a.Status) && policy.VisitorChatAllowed(a.RequiresApproval) &&
		(!a.RequiresPassword || a.QuickVerified) {
		chat = realtime.RoomAccess{Allowed: true, AfterID: a.VisitChatAfterID}
	}
	return Viewer{
		chat:     chat,
		IsMember: a.IsMember, IsManager: policy.CanManage(a.IsLeader, policy.GuildOfficer(a.GuildRole)),
		HasPendingApplication: !a.IsMember && a.Pending,
		IsVisitor: policy.VisitorsAllowed() && joinable(a.Status) && !a.IsMember && !a.Pending &&
			a.Visited && (!a.RequiresPassword || a.QuickVerified),
	}
}

// 編輯回應可能包含頻道與名冊，重放前以目前的隊長與公會職務重驗管理權。
func (m *Module) authorizeManagementReplay(ctx context.Context, p principal.Principal, partyID uuid.UUID) error {
	_, err := precheckManagement(ctx, sqlcgen.New(m.pool), partyID, p, manageParty)
	return err
}

// GetMemberCapabilities 以呼叫端的連線或交易查詢目前身分，已關閉隊伍不再提供即時訂閱。
func (m *Module) GetMemberCapabilities(ctx context.Context, q db.Querier, partyID uuid.UUID, p principal.Principal) (Viewer, error) {
	if !p.HasSession() {
		return Viewer{}, nil
	}
	access, err := partyAccess(ctx, sqlcgen.New(q), partyID, p)
	if errors.Is(err, ErrNotFound) {
		return Viewer{}, nil
	}
	if err != nil {
		return Viewer{}, err
	}
	return viewerOf(access), nil
}

// HasMember 回報帳號是否仍有角色在未關閉的隊伍裡，看房者不算。供其他人發言時判斷通知對象，不需要對方的登入工作階段。
func (m *Module) HasMember(ctx context.Context, q db.Querier, partyID, accountID uuid.UUID, kind principal.Kind) (bool, error) {
	v, err := m.GetMemberCapabilities(ctx, q, partyID, principal.Principal{AccountID: accountID, Kind: kind})
	return v.IsMember, err
}

// GetChatAfterID 回傳本次連續在房內可聊天期間的訊息下界，不含該編號。
func (m *Module) GetChatAfterID(ctx context.Context, q db.Querier, partyID uuid.UUID, p principal.Principal) (int64, error) {
	v, err := m.GetMemberCapabilities(ctx, q, partyID, p)
	if err != nil {
		return 0, err
	}
	if !v.chat.Allowed {
		return 0, ErrNotFound
	}
	return v.chat.AfterID, nil
}

// LockChatSender 在帳號鎖之後核對目前角色，並讓踢人、離隊或關團等到發言交易結束。
func (m *Module) LockChatSender(ctx context.Context, tx db.Tx, partyID, accountID, characterID uuid.UUID) error {
	ch, err := m.identity.LockCharacterShared(ctx, tx, characterID)
	if err != nil {
		return err
	}
	if !ch.IsActive || ch.AccountID != accountID {
		return apperr.ErrForbidden
	}
	if _, _, err := m.lockPartyGuild(ctx, tx, partyID, accountID); err != nil {
		if errors.Is(err, ErrNotFound) {
			return apperr.ErrForbidden
		}
		return err
	}
	q := sqlcgen.New(tx)
	row, err := q.LockPartyChatSender(ctx, sqlcgen.LockPartyChatSenderParams{PartyID: partyID, CharacterID: &characterID})
	if db.IsNoRows(err) {
		return lockVisitorChatSender(ctx, q, partyID, characterID)
	}
	if err != nil {
		return fmt.Errorf("party.LockChatSender: 鎖定發言者失敗: %w", err)
	}
	if !policyOf(row.Kind, row.Scope, row.Timing).CanChat(domain.Status(row.Status), true) {
		return apperr.ErrForbidden
	}
	return nil
}

// lockVisitorChatSender 讓發言者是看房者時，移除資格的交易等到訊息提交才繼續。
func lockVisitorChatSender(ctx context.Context, q *sqlcgen.Queries, partyID, characterID uuid.UUID) error {
	row, err := q.LockPartyVisitorChatSender(ctx, sqlcgen.LockPartyVisitorChatSenderParams{PartyID: partyID, CharacterID: characterID})
	if db.IsNoRows(err) {
		return apperr.ErrForbidden
	}
	if err != nil {
		return fmt.Errorf("party.LockChatSender: 鎖定看房發言者失敗: %w", err)
	}
	policy := policyOf(row.Kind, row.Scope, row.Timing)
	if !joinable(row.Status) || !policy.VisitorChatAllowed(row.RequiresApproval) || (row.RequiresPassword && !row.PasswordVerified) {
		return apperr.ErrForbidden
	}
	return nil
}

// 入隊交易已持有隊伍鎖。等已取得成員或看房者共享鎖的發言提交後，才讀取起點並新增席位。
func insertMember(ctx context.Context, q *sqlcgen.Queries, in sqlcgen.InsertMemberParams) error {
	if err := lockChatSenders(ctx, q, in.PartyID); err != nil {
		return err
	}
	return q.InsertMember(ctx, in)
}

// Rooms 提供由隊伍模組授權的即時房間。
func (m *Module) Rooms() []realtime.RoomAuthorizer { return []realtime.RoomAuthorizer{m} }

// Prefix 回傳隊伍房間前綴。
func (m *Module) Prefix() string { return realtime.RoomPrefixParty }

// Authorize 只接受標準 UUID。狀態與聊天各自依同一份成員資料判斷。
func (m *Module) Authorize(ctx context.Context, p principal.Principal, roomID string) (realtime.RoomAccess, error) {
	roomID, chat := strings.CutSuffix(roomID, ":chat")
	id, err := uuid.Parse(roomID)
	if err != nil || id == uuid.Nil || id.String() != roomID {
		return realtime.RoomAccess{}, nil
	}
	v, err := m.GetMemberCapabilities(ctx, m.pool, id, p)
	if err != nil {
		return realtime.RoomAccess{}, err
	}
	if chat {
		return v.chat, nil
	}
	return realtime.RoomAccess{Allowed: v.IsMember || v.IsManager || v.IsVisitor}, nil
}
