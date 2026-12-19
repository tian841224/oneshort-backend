// 用途：提供全站管理員使用的隊伍摘要與強制關團，沿用管理模組完成授權的交易。

package party

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// CountActiveParties 統計全站尚未關閉的隊伍，包含隱藏與公會隊。
func (m *Module) CountActiveParties(ctx context.Context, q db.Querier) (int64, error) {
	count, err := sqlcgen.New(q).CountActiveParties(ctx)
	if err != nil {
		return 0, fmt.Errorf("party.CountActiveParties: 統計進行中隊伍數失敗: %w", err)
	}
	return count, nil
}

// AdminFilter 的兩個條件均可省略，未指定狀態時包含隱藏與已關閉的隊伍。
type AdminFilter struct {
	Status  *domain.Status
	GuildID *uuid.UUID
}

// Status 是隊伍狀態，讓其他模組的請求型別不必引用 party 的領域子套件。
type Status = domain.Status

// ParseAdminFilter 讓管理端沿用隊伍狀態的解析規則。
func ParseAdminFilter(status *Status, guildID *uuid.UUID) (AdminFilter, error) {
	filter := AdminFilter{GuildID: guildID}
	if status != nil {
		value, err := domain.ParseStatus(string(*status))
		if err != nil {
			return AdminFilter{}, err
		}
		filter.Status = &value
	}
	return filter, nil
}

// AdminSummary 只提供管理清單所需的隊伍資料，不含成員、頻道與密碼。
type AdminSummary struct {
	ID          uuid.UUID           `json:"id"`
	Title       string              `json:"title"`
	Kind        domain.Kind         `json:"kind"`
	Type        domain.Type         `json:"type"`
	TargetName  string              `json:"target_name"`
	Scope       domain.Scope        `json:"scope"`
	GuildID     *uuid.UUID          `json:"guild_id"`
	Status      domain.Status       `json:"status"`
	CreatedAt   time.Time           `json:"created_at"`
	ClosedAt    *time.Time          `json:"closed_at"`
	CloseReason *domain.CloseReason `json:"close_reason"`
}

// ListForAdmin 與呼叫端的管理資格檢查共用同一份唯讀快照。
func (m *Module) ListForAdmin(ctx context.Context, q db.Querier, filter AdminFilter, req page.Request[ListCursor]) (page.Page[AdminSummary], error) {
	if filter.Status != nil && !filter.Status.Valid() {
		return page.Page[AdminSummary]{}, domain.ErrInvalid
	}
	params := sqlcgen.ListAdminPartiesParams{
		Status: ptrString(filter.Status), GuildID: filter.GuildID,
		PageLimit: int32(req.Limit + 1), //nolint:gosec // page.NewRequest 限制每頁 1–100 筆
	}
	if req.After != nil {
		params.AfterCreatedAt, params.AfterID = &req.After.CreatedAt, &req.After.ID
	}
	rows, err := sqlcgen.New(q).ListAdminParties(ctx, params)
	if err != nil {
		return page.Page[AdminSummary]{}, fmt.Errorf("party.ListForAdmin: 查詢管理列表失敗: %w", err)
	}
	items := make([]AdminSummary, len(rows))
	for i, r := range rows {
		if r.ClosedAt != nil {
			*r.ClosedAt = r.ClosedAt.UTC()
		}
		items[i] = AdminSummary{
			ID: r.ID, Title: r.Title, Kind: domain.Kind(r.Kind), Type: domain.Type(r.Type), TargetName: r.TargetName,
			Scope: domain.Scope(r.Scope), GuildID: r.GuildID, Status: domain.Status(r.Status),
			CreatedAt: r.CreatedAt.UTC(), ClosedAt: r.ClosedAt, CloseReason: ptrAs[domain.CloseReason](r.CloseReason),
		}
	}
	return page.Build(items, req.Limit, func(s AdminSummary) ListCursor {
		return ListCursor{CreatedAt: s.CreatedAt, ID: s.ID}
	})
}

// ForceClose 由呼叫端在同一交易中鎖定並核對管理員，不要求操作者具備公會職務或在隊資格。
func (m *Module) ForceClose(ctx context.Context, tx db.Tx, partyID, adminAccountID uuid.UUID) error {
	if tx == nil || adminAccountID == uuid.Nil {
		return domain.ErrInvalid
	}
	q := sqlcgen.New(tx)
	initial, err := q.GetPartyForApply(ctx, partyID)
	if db.IsNoRows(err) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("party.ForceClose: 查詢隊伍歸屬失敗: %w", err)
	}
	before := policyOf(initial.Kind, initial.Scope, initial.Timing)
	if !before.ValidGuildID(initial.GuildID) || initial.Status == string(domain.StatusClosed) {
		return ErrNotFound
	}
	if before.RequiresGuild() {
		// 與職務變更互斥，讓關團取得的幹部退訂名單維持到提交。全站管理員不必加入公會。
		if _, err := m.guild.LockMemberRole(ctx, tx, *initial.GuildID); err != nil {
			return err
		}
	}
	rows, err := q.LockParties(ctx, []uuid.UUID{partyID})
	if err != nil {
		return fmt.Errorf("party.ForceClose: 鎖定隊伍失敗: %w", err)
	}
	if len(rows) == 0 {
		return ErrNotFound
	}
	row := rows[0]
	policy := policyOf(row.Kind, row.Scope, row.Timing)
	if !policy.ValidGuildID(row.GuildID) || row.Status == string(domain.StatusClosed) {
		return ErrNotFound
	}
	if policy.RequiresGuild() != before.RequiresGuild() || (policy.RequiresGuild() && *row.GuildID != *initial.GuildID) {
		return ErrNotFound
	}
	party := lockedParty{ID: row.ID, Policy: policy, GuildID: row.GuildID, Status: row.Status, HiddenReason: row.HiddenReason}
	_, err = m.closeLockedParty(ctx, tx, party, domain.CloseAdmin, principal.Principal{AccountID: adminAccountID})
	return err
}
