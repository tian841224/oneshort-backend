// 用途：以最新角色資料顯示會員與待審者，私有列表的資格與內容取自同一份資料庫快照。

package guild

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type myGuildItem struct {
	summaryResponse
	MyRole   domain.Role `json:"my_role"`
	JoinedAt time.Time   `json:"joined_at"`
}

type pendingRequestItem struct {
	ID          uuid.UUID `json:"id"`
	AccountID   uuid.UUID `json:"account_id"`
	DisplayName *string   `json:"display_name"`
	PlayerCode  *string   `json:"player_code" doc:"display_name 所屬角色的玩家代碼。尚未填寫時為 null。"`
	CreatedAt   time.Time `json:"created_at"`
}

func membershipPageKeys(req page.Request[ListCursor]) (*time.Time, *uuid.UUID, int32, error) {
	if req.Limit < 1 || req.Limit > page.MaxLimit {
		return nil, nil, 0, apperr.ErrValidation
	}
	limit := int32(req.Limit + 1)
	if req.After == nil {
		return nil, nil, limit, nil
	}
	return &req.After.CreatedAt, &req.After.ID, limit, nil
}

func (m *Module) listMyGuilds(ctx context.Context, p principal.Principal, req page.Request[ListCursor]) (page.Page[myGuildItem], error) {
	if err := domain.RequireMemberAccount(actorOf(p)); err != nil {
		return page.Page[myGuildItem]{}, err
	}
	at, id, limit, err := membershipPageKeys(req)
	if err != nil {
		return page.Page[myGuildItem]{}, err
	}
	rows, err := sqlcgen.New(m.pool).ListMyGuilds(ctx, sqlcgen.ListMyGuildsParams{AccountID: p.AccountID, AfterAt: at, AfterID: id, PageLimit: limit})
	if err != nil {
		return page.Page[myGuildItem]{}, fmt.Errorf("guild: 查詢已加入的公會失敗: %w", err)
	}
	items := make([]myGuildItem, len(rows))
	for i, r := range rows {
		items[i] = myGuildItem{
			summaryResponse: summaryResponse{
				ID:              r.ID,
				Name:            r.Name,
				DescriptionHTML: r.DescriptionHtml,
				IconVersion:     r.IconVersion,
				JoinMode:        domain.JoinMode(r.JoinMode),
				Capacity:        r.Capacity,
				MinLevel:        r.MinLevel,
				MemberCount:     r.MemberCount,
				CreatedAt:       r.CreatedAt.UTC(),
				UpdatedAt:       r.UpdatedAt.UTC(),
			},
			MyRole:   domain.Role(r.Role),
			JoinedAt: r.JoinedAt.UTC(),
		}
	}
	return page.Build(items, req.Limit, func(v myGuildItem) ListCursor { return ListCursor{CreatedAt: v.JoinedAt, ID: v.ID} })
}

func (m *Module) listGuildMembers(ctx context.Context, p principal.Principal, guildID uuid.UUID, req page.Request[ListCursor]) (page.Page[memberResponse], error) {
	at, id, limit, err := membershipPageKeys(req)
	if err != nil {
		return page.Page[memberResponse]{}, err
	}
	var items []memberResponse
	err = m.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		q := sqlcgen.New(tx)
		role, err := activeRole(ctx, q, guildID, p.AccountID)
		if err != nil {
			return err
		}
		if err := domain.RequireGuildMember(actorOf(p), role); err != nil {
			return err
		}
		rows, err := q.ListGuildMembers(ctx, sqlcgen.ListGuildMembersParams{GuildID: guildID, AfterAt: at, AfterID: id, PageLimit: limit})
		if err != nil {
			return fmt.Errorf("guild: 查詢成員列表失敗: %w", err)
		}
		items = make([]memberResponse, len(rows))
		for i, r := range rows {
			items[i] = memberResponse{AccountID: r.AccountID, Role: domain.Role(r.Role), JoinedAt: r.JoinedAt.UTC(), DisplayName: displayName(r.DisplayName), PlayerCode: r.PlayerCode}
		}
		return nil
	})
	if err != nil {
		return page.Page[memberResponse]{}, err
	}
	return page.Build(items, req.Limit, func(v memberResponse) ListCursor { return ListCursor{CreatedAt: v.JoinedAt, ID: v.AccountID} })
}

func (m *Module) listJoinRequests(ctx context.Context, p principal.Principal, guildID uuid.UUID, req page.Request[ListCursor]) (page.Page[pendingRequestItem], error) {
	at, id, limit, err := membershipPageKeys(req)
	if err != nil {
		return page.Page[pendingRequestItem]{}, err
	}
	var items []pendingRequestItem
	err = m.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		q := sqlcgen.New(tx)
		role, err := activeRole(ctx, q, guildID, p.AccountID)
		if err != nil {
			return err
		}
		if err := domain.RequireGuildOfficer(actorOf(p), role); err != nil {
			return err
		}
		rows, err := q.ListPendingGuildJoinRequests(ctx, sqlcgen.ListPendingGuildJoinRequestsParams{GuildID: guildID, AfterAt: at, AfterID: id, PageLimit: limit})
		if err != nil {
			return fmt.Errorf("guild: 查詢待審入會申請失敗: %w", err)
		}
		items = make([]pendingRequestItem, len(rows))
		for i, r := range rows {
			items[i] = pendingRequestItem{ID: r.ID, AccountID: r.AccountID, CreatedAt: r.CreatedAt.UTC(), DisplayName: displayName(r.DisplayName), PlayerCode: r.PlayerCode}
		}
		return nil
	})
	if err != nil {
		return page.Page[pendingRequestItem]{}, err
	}
	return page.Build(items, req.Limit, func(v pendingRequestItem) ListCursor { return ListCursor{CreatedAt: v.CreatedAt, ID: v.ID} })
}

func displayName(name string) *string {
	if name == "" {
		return nil
	}
	return &name
}
