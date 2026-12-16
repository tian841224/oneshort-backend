// 用途：查詢目前帳號名下所有角色的待審申請，附上不含公開預覽的隊伍摘要。

package party

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// MyApplication 是本人一個角色的待審申請及其隊伍摘要。
type MyApplication struct {
	Application
	Party Summary
}

// ListMyApplications 依申請時間由新到舊列出待審申請，可指定單一隊伍。
func (m *Module) ListMyApplications(ctx context.Context, p principal.Principal, partyID *uuid.UUID, req page.Request[ListCursor]) (page.Page[MyApplication], error) {
	if !p.HasSession() {
		return page.Page[MyApplication]{}, apperr.ErrSessionRequired
	}
	params := sqlcgen.ListMyApplicationsParams{
		AccountID: p.AccountID, PartyID: partyID,
		PageLimit: int32(req.Limit + 1), //nolint:gosec // page.NewRequest 已限制每頁 1–100 筆
	}
	if req.After != nil {
		params.AfterCreatedAt, params.AfterID = &req.After.CreatedAt, &req.After.ID
	}
	rows, err := sqlcgen.New(m.pool).ListMyApplications(ctx, params)
	if err != nil {
		return page.Page[MyApplication]{}, fmt.Errorf("party.ListMyApplications: 查詢我的待審申請失敗: %w", err)
	}
	items := make([]MyApplication, len(rows))
	for i, r := range rows {
		items[i] = MyApplication{
			Application: Application{
				ID: r.ID, PartyID: r.PartyID, CharacterID: r.CharacterID, PreferredSlotID: r.PreferredSlotID,
				Status: r.Status, CreatedAt: r.CreatedAt, DecidedAt: r.DecidedAt,
			},
			Party: summaryFromRow(sqlcgen.ListMemberPartiesRow{
				ID: r.PartyID, Kind: r.Kind, Scope: r.Scope, GuildID: r.GuildID, Timing: r.Timing, ScheduledAt: r.ScheduledAt,
				Type: r.Type, TargetName: r.TargetName, Title: r.Title, Channel: r.Channel,
				RequiresPassword: r.RequiresPassword, RequiresApproval: r.RequiresApproval, AllowUnlinked: r.AllowUnlinked,
				ShowChannelOnCard: r.ShowChannelOnCard && domain.Status(r.PartyStatus) != domain.StatusHidden,
				Status:            r.PartyStatus, ActiveUntil: r.ActiveUntil, Revision: r.Revision, CreatedAt: r.PartyCreatedAt,
				SlotCount: r.SlotCount, MemberCount: r.MemberCount,
				LeaderID: r.LeaderID, LeaderName: r.LeaderName, LeaderJobClassID: r.LeaderJobClassID, LeaderLevel: r.LeaderLevel,
			}),
		}
	}
	return page.Build(items, req.Limit, func(a MyApplication) ListCursor {
		return ListCursor{CreatedAt: a.CreatedAt, ID: a.ID}
	})
}
