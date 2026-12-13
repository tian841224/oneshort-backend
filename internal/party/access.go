// 用途：隊伍詳情與即時訂閱共用帳號在隊伍中的身分判斷。

package party

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

func viewerOf(a sqlcgen.GetPartyAccessRow) Viewer {
	policy := policyOf(a.Kind, a.Scope, a.Timing)
	if !policy.Supported() {
		return Viewer{}
	}
	// 同帳號有其他角色在隊，仍可依成員身分訂閱。只有待審申請時只能接收個人通知。
	return Viewer{
		IsMember: a.IsMember, IsManager: policy.CanManage(a.IsLeader, false),
		HasPendingApplication: !a.IsMember && a.Pending,
		IsVisitor: policy.VisitorsAllowed() && joinable(a.Status) && !a.IsMember && !a.Pending &&
			a.Visited && (!a.RequiresPassword || a.QuickVerified),
	}
}

// GetMemberCapabilities 以呼叫端的連線或交易查詢目前身分，已關閉隊伍不再提供即時訂閱。
func (m *Module) GetMemberCapabilities(ctx context.Context, q db.Querier, partyID uuid.UUID, p principal.Principal) (Viewer, error) {
	if !p.HasSession() {
		return Viewer{}, nil
	}
	access, err := sqlcgen.New(q).GetPartyAccess(ctx, sqlcgen.GetPartyAccessParams{PartyID: partyID, AccountID: p.AccountID})
	if db.IsNoRows(err) {
		return Viewer{}, nil
	}
	if err != nil {
		return Viewer{}, fmt.Errorf("party.GetMemberCapabilities: 查詢隊伍身分失敗: %w", err)
	}
	if access.Status == string(domain.StatusClosed) {
		return Viewer{}, nil
	}
	return viewerOf(access), nil
}

// Rooms 提供由隊伍模組授權的即時房間。
func (m *Module) Rooms() []realtime.RoomAuthorizer { return []realtime.RoomAuthorizer{m} }

// Prefix 回傳隊伍房間前綴。
func (m *Module) Prefix() string { return realtime.RoomPrefixParty }

// Authorize 只接受以標準 UUID 命名的隊伍狀態房，其他用途的房間須另行授權。
func (m *Module) Authorize(ctx context.Context, p principal.Principal, roomID string) (bool, error) {
	id, err := uuid.Parse(roomID)
	if err != nil || id.String() != roomID {
		return false, nil
	}
	v, err := m.GetMemberCapabilities(ctx, m.pool, id, p)
	if err != nil {
		return false, err
	}
	return v.IsMember || v.IsManager || v.IsVisitor, nil
}
