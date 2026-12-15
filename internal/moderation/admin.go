// 用途：在授權的交易或查詢快照內，委由各模組處理儀表板統計、封禁、隊伍與公會管理。

package moderation

import (
	"context"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

func (m *Module) ban(ctx context.Context, p principal.Principal, input identity.BanInput) (identity.Ban, error) {
	var out identity.Ban
	// 先鎖 Discord 身分，再一起按 ID 順序鎖管理員和目標帳號。管理資格由 identity 在鎖後重驗。
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		b, err := m.identity.Ban(ctx, tx, p, input)
		if err != nil {
			return err
		}
		out = b
		return nil
	})
	if err != nil {
		return identity.Ban{}, err
	}
	return out, nil
}

func (m *Module) unban(ctx context.Context, p principal.Principal, id uuid.UUID) error {
	return m.writeAdmin(ctx, p, func(ctx context.Context, tx db.Tx, adminID uuid.UUID) error {
		return m.identity.Unban(ctx, tx, id, adminID)
	})
}

func (m *Module) forceClose(ctx context.Context, p principal.Principal, id uuid.UUID) error {
	return m.writeAdmin(ctx, p, func(ctx context.Context, tx db.Tx, adminID uuid.UUID) error {
		return m.party.ForceClose(ctx, tx, id, adminID)
	})
}

func (m *Module) forceDisband(ctx context.Context, p principal.Principal, id uuid.UUID) error {
	return m.writeAdmin(ctx, p, func(ctx context.Context, tx db.Tx, adminID uuid.UUID) error {
		return m.guild.ForceDisband(ctx, tx, id, adminID)
	})
}

type adminStats struct {
	TotalUsers    int64
	ActiveParties int64
}

func (m *Module) getAdminStats(ctx context.Context, p principal.Principal) (adminStats, error) {
	var out adminStats
	err := m.readAdmin(ctx, p, func(ctx context.Context, tx db.Tx) error {
		users, err := m.identity.CountMembers(ctx, tx)
		if err != nil {
			return err
		}
		parties, err := m.party.CountActiveParties(ctx, tx)
		if err != nil {
			return err
		}
		out = adminStats{TotalUsers: users, ActiveParties: parties}
		return nil
	})
	return out, err
}

func (m *Module) listBans(ctx context.Context, p principal.Principal, filter identity.BanFilter, req page.Request[identity.BanCursor]) (page.Page[identity.Ban], error) {
	var out page.Page[identity.Ban]
	err := m.readAdmin(ctx, p, func(ctx context.Context, tx db.Tx) error {
		var err error
		out, err = m.identity.ListBans(ctx, tx, filter, req)
		return err
	})
	return out, err
}

func (m *Module) listAdminParties(ctx context.Context, p principal.Principal, filter party.AdminFilter, req page.Request[party.ListCursor]) (page.Page[party.AdminSummary], error) {
	var out page.Page[party.AdminSummary]
	err := m.readAdmin(ctx, p, func(ctx context.Context, tx db.Tx) error {
		var err error
		out, err = m.party.ListForAdmin(ctx, tx, filter, req)
		return err
	})
	return out, err
}

func (m *Module) listAdminGuilds(ctx context.Context, p principal.Principal, filter guild.AdminFilter, req page.Request[guild.ListCursor]) (page.Page[guild.AdminSummary], error) {
	var out page.Page[guild.AdminSummary]
	err := m.readAdmin(ctx, p, func(ctx context.Context, tx db.Tx) error {
		var err error
		out, err = m.guild.ListForAdmin(ctx, tx, filter, req)
		return err
	})
	return out, err
}
