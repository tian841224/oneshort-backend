// 用途：管理者查看隊伍待審申請的唯讀查詢；申請人的顯示資料讀取當下的最新值。

package party

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// PendingApplication 是待審申請與申請角色的最新顯示資料。
type PendingApplication struct {
	ID              uuid.UUID
	PreferredSlotID *uuid.UUID
	CreatedAt       time.Time
	Character       MemberCharacter
}

// ListApplications 依申請先後列出隊伍的待審申請；只有能管理這支隊伍的人看得到。
func (m *Module) ListApplications(ctx context.Context, p principal.Principal, partyID uuid.UUID, req page.Request[ListCursor]) (page.Page[PendingApplication], error) {
	if !p.HasSession() {
		return page.Page[PendingApplication]{}, apperr.ErrSessionRequired
	}
	q := sqlcgen.New(m.pool)
	pre, err := q.GetPartyForApply(ctx, partyID)
	if db.IsNoRows(err) {
		return page.Page[PendingApplication]{}, ErrNotFound
	}
	if err != nil {
		return page.Page[PendingApplication]{}, fmt.Errorf("party.ListApplications: 查詢隊伍失敗: %w", err)
	}
	policy := policyOf(pre.Kind, pre.Scope, pre.Timing)
	if !policy.Supported() {
		return page.Page[PendingApplication]{}, ErrNotFound
	}
	isLeader, err := q.IsPartyLeaderAccount(ctx, sqlcgen.IsPartyLeaderAccountParams{PartyID: partyID, AccountID: p.AccountID})
	if err != nil {
		return page.Page[PendingApplication]{}, fmt.Errorf("party.ListApplications: 查詢隊長失敗: %w", err)
	}
	if !policy.CanManage(isLeader, false) {
		return page.Page[PendingApplication]{}, apperr.ErrForbidden
	}
	params := sqlcgen.ListPendingApplicationsPageParams{PartyID: partyID, RowLimit: int32(req.Limit + 1)} //nolint:gosec // limit 已由 page.NewRequest 限制在 1–100
	if req.After != nil {
		params.AfterCreatedAt, params.AfterID = &req.After.CreatedAt, &req.After.ID
	}
	rows, err := q.ListPendingApplicationsPage(ctx, params)
	if err != nil {
		return page.Page[PendingApplication]{}, fmt.Errorf("party.ListApplications: 查詢待審申請失敗: %w", err)
	}
	items := make([]PendingApplication, len(rows))
	for i, r := range rows {
		items[i] = PendingApplication{
			ID: r.ID, PreferredSlotID: r.PreferredSlotID, CreatedAt: r.CreatedAt,
			Character: MemberCharacter{ID: r.CharacterID, Code: r.CharacterCode, Name: r.CharacterName, JobClassID: r.CharacterJobClassID, Level: r.CharacterLevel},
		}
	}
	return page.Build(items, req.Limit, func(a PendingApplication) ListCursor { return ListCursor{CreatedAt: a.CreatedAt, ID: a.ID} })
}
