// 用途：在公會鎖內管理公告與發送異動事件，查詢時以同一份快照確認會員資格並讀取公告。

package guild

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/sanitize"
)

func announcementOf(row sqlcgen.GuildGuildAnnouncement) announcementResponse {
	return announcementResponse{
		ID: row.ID, GuildID: row.GuildID, Title: row.Title, BodyHTML: row.BodyHtml,
		Pinned: row.Pinned, AuthorAccountID: row.AuthorAccountID,
		CreatedAt: row.CreatedAt.UTC(), UpdatedAt: row.UpdatedAt.UTC(),
	}
}

func (m *Module) listAnnouncements(ctx context.Context, p principal.Principal, guildID uuid.UUID) (page.Page[announcementResponse], error) {
	var items []announcementResponse
	err := m.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		q := sqlcgen.New(tx)
		role, err := activeRole(ctx, q, guildID, p.AccountID)
		if err != nil {
			return err
		}
		if err := domain.RequireGuildMember(actorOf(p), role); err != nil {
			return err
		}
		rows, err := q.ListGuildAnnouncements(ctx, guildID)
		if err != nil {
			return fmt.Errorf("guild: 查詢公會公告失敗: %w", err)
		}
		items = make([]announcementResponse, len(rows))
		for i, row := range rows {
			items[i] = announcementOf(row)
		}
		return nil
	})
	if err != nil {
		return page.Page[announcementResponse]{}, err
	}
	return page.Page[announcementResponse]{Items: items}, nil
}

func (m *Module) lockAnnouncementWriter(ctx context.Context, tx db.Tx, p principal.Principal, guildID uuid.UUID) (*domain.Guild, domain.AnnouncementWriter, error) {
	row, fresh, err := m.lockGuild(ctx, tx, p, guildID)
	if err != nil {
		return nil, domain.AnnouncementWriter{}, err
	}
	role, err := lockCallerRole(ctx, sqlcgen.New(tx), guildID, fresh.AccountID)
	if err != nil {
		return nil, domain.AnnouncementWriter{}, err
	}
	if err := domain.RequireGuildOfficer(actorOf(fresh), role); err != nil {
		return nil, domain.AnnouncementWriter{}, err
	}
	return rehydrateGuild(row), domain.AnnouncementWriter{AccountID: fresh.AccountID, Role: role}, nil
}

func lockAnnouncementAuthor(ctx context.Context, q *sqlcgen.Queries, guildID, id uuid.UUID) (*uuid.UUID, error) {
	author, err := q.GetGuildAnnouncementAuthorForUpdate(ctx, sqlcgen.GetGuildAnnouncementAuthorForUpdateParams{GuildID: guildID, ID: id})
	if db.IsNoRows(err) {
		return nil, domain.ErrAnnouncementNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("guild: 鎖定公會公告失敗: %w", err)
	}
	return author, nil
}

func (m *Module) createAnnouncement(ctx context.Context, p principal.Principal, guildID uuid.UUID, req createAnnouncementRequest) (announcementResponse, error) {
	body := domain.SanitizedHTML(sanitize.GuildBodyHTML(req.BodyHTML))
	fields := domain.AnnouncementPatch{Title: opt.Of(req.Title), Body: opt.Of(body), Pinned: req.Pinned}
	var out announcementResponse
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		g, writer, err := m.lockAnnouncementWriter(ctx, tx, p, guildID)
		if err != nil {
			return err
		}
		id, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("guild: 產生公會公告 ID 失敗: %w", err)
		}
		if err := g.CreateAnnouncement(id, fields); err != nil {
			return err
		}
		pinned, _ := req.Pinned.Value()
		row, err := sqlcgen.New(tx).InsertGuildAnnouncement(ctx, sqlcgen.InsertGuildAnnouncementParams{
			ID: id, GuildID: guildID, Title: req.Title, BodyHtml: body.HTML, Pinned: pinned,
			AuthorAccountID: &writer.AccountID, CreatedAt: m.clock.Now().UTC(),
		})
		if err != nil {
			return fmt.Errorf("guild: 新增公會公告失敗: %w", err)
		}
		if err := m.publish(ctx, tx, g.PullEvents(), nil); err != nil {
			return err
		}
		out = announcementOf(row)
		return nil
	})
	if err != nil {
		return announcementResponse{}, err
	}
	return out, nil
}

func (m *Module) updateAnnouncement(ctx context.Context, p principal.Principal, guildID, id uuid.UUID, req updateAnnouncementRequest) (announcementResponse, error) {
	patch := domain.AnnouncementPatch{Title: req.Title, Pinned: req.Pinned}
	if req.BodyHTML.IsNull() {
		patch.Body = opt.Null[domain.SanitizedHTML]()
	} else if raw, ok := req.BodyHTML.Value(); ok {
		patch.Body = opt.Of(domain.SanitizedHTML(sanitize.GuildBodyHTML(raw)))
	}
	var out announcementResponse
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		g, writer, err := m.lockAnnouncementWriter(ctx, tx, p, guildID)
		if err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		author, err := lockAnnouncementAuthor(ctx, q, guildID, id)
		if err != nil {
			return err
		}
		if err := g.UpdateAnnouncement(id, writer, author, patch); err != nil {
			return err
		}
		params := sqlcgen.UpdateGuildAnnouncementParams{
			GuildID: guildID, ID: id, Title: patch.Title.Apply(nil),
			Pinned: patch.Pinned.Apply(nil), UpdatedAt: m.clock.Now().UTC(),
		}
		if body, ok := patch.Body.Value(); ok {
			params.BodyHtml = &body.HTML
		}
		row, err := q.UpdateGuildAnnouncement(ctx, params)
		if err != nil {
			return fmt.Errorf("guild: 更新公會公告失敗: %w", err)
		}
		if err := m.publish(ctx, tx, g.PullEvents(), nil); err != nil {
			return err
		}
		out = announcementOf(row)
		return nil
	})
	if err != nil {
		return announcementResponse{}, err
	}
	return out, nil
}

func (m *Module) deleteAnnouncement(ctx context.Context, p principal.Principal, guildID, id uuid.UUID) error {
	return m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		g, writer, err := m.lockAnnouncementWriter(ctx, tx, p, guildID)
		if err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		author, err := lockAnnouncementAuthor(ctx, q, guildID, id)
		if err != nil {
			return err
		}
		if err := g.DeleteAnnouncement(id, writer, author); err != nil {
			return err
		}
		n, err := q.DeleteGuildAnnouncement(ctx, sqlcgen.DeleteGuildAnnouncementParams{GuildID: guildID, ID: id})
		if err != nil {
			return fmt.Errorf("guild: 刪除公會公告失敗: %w", err)
		}
		if n != 1 {
			return domain.ErrAnnouncementNotFound
		}
		return m.publish(ctx, tx, g.PullEvents(), nil)
	})
}
