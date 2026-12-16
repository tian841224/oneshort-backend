// 用途：讀取有效公告、跑馬燈與管理列表，將作者及啟用狀態限制在管理端。

package moderation

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/moderation/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type announcement struct {
	ID        uuid.UUID `json:"id"`
	Content   string    `json:"content"`
	Pinned    bool      `json:"pinned"`
	CreatedAt time.Time `json:"created_at"`
}

type adminAnnouncement struct {
	announcement
	Active    bool       `json:"active"`
	CreatedBy *uuid.UUID `json:"created_by"`
}

type notice struct {
	ID        uuid.UUID `json:"id"`
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"created_at"`
}

type adminNotice struct {
	notice
	Active    bool       `json:"active"`
	CreatedBy *uuid.UUID `json:"created_by"`
}

func announcementOf(row sqlcgen.ModerationAnnouncement) adminAnnouncement {
	return adminAnnouncement{
		announcement: announcement{ID: row.ID, Content: row.Content, Pinned: row.Pinned, CreatedAt: row.CreatedAt.UTC()},
		Active:       row.Active, CreatedBy: row.CreatedBy,
	}
}

func noticeOf(row sqlcgen.ModerationNotice) adminNotice {
	return adminNotice{
		notice: notice{ID: row.ID, Content: row.Content, CreatedAt: row.CreatedAt.UTC()},
		Active: row.Active, CreatedBy: row.CreatedBy,
	}
}

// is_top 表示是否排在最前面的三筆，和公告本身的 pinned 設定不同。
type listCursor struct {
	Top *bool     `json:"is_top"`
	At  time.Time `json:"created_at"`
	ID  uuid.UUID `json:"id"`
}

func (c listCursor) Valid() bool {
	return c.Top != nil && !c.At.IsZero() && c.ID != uuid.Nil
}

func listAnnouncementRows(ctx context.Context, q db.Querier, req page.Request[listCursor], includeInactive bool) (page.Page[sqlcgen.ListAnnouncementsRow], error) {
	var empty page.Page[sqlcgen.ListAnnouncementsRow]
	if req.Limit < 1 || req.Limit > page.MaxLimit || (req.After != nil && !req.After.Valid()) {
		return empty, apperr.ErrValidation
	}
	args := sqlcgen.ListAnnouncementsParams{IncludeInactive: includeInactive, IncludeTop: true, PageLimit: int32(req.Limit + 1)}
	if key := req.After; key != nil {
		args.BeforeID = key.ID
		args.IncludeTop = *key.Top
		if *key.Top {
			// 游標還在置頂區，後面的時間列表須從最新一筆開始。
			args.TopBeforeAt = &key.At
		} else {
			args.BeforeAt = &key.At
		}
	}
	rows, err := sqlcgen.New(q).ListAnnouncements(ctx, args)
	if err != nil {
		return empty, fmt.Errorf("moderation: 讀取公告列表失敗: %w", err)
	}
	return page.Build(rows, req.Limit, func(r sqlcgen.ListAnnouncementsRow) listCursor {
		return listCursor{Top: &r.IsTop, At: r.CreatedAt.UTC(), ID: r.ID}
	})
}

func (m *Module) listAnnouncements(ctx context.Context, req page.Request[listCursor]) (page.Page[announcement], error) {
	rows, err := listAnnouncementRows(ctx, m.pool, req, false)
	if err != nil {
		return page.Page[announcement]{}, err
	}
	items := make([]announcement, len(rows.Items))
	for i, r := range rows.Items {
		items[i] = announcement{ID: r.ID, Content: r.Content, Pinned: r.Pinned, CreatedAt: r.CreatedAt.UTC()}
	}
	return page.Page[announcement]{Items: items, NextCursor: rows.NextCursor}, nil
}

func (m *Module) listAdminAnnouncements(ctx context.Context, p principal.Principal, req page.Request[listCursor]) (page.Page[adminAnnouncement], error) {
	var out page.Page[adminAnnouncement]
	err := m.readAdmin(ctx, p, func(ctx context.Context, tx db.Tx) error {
		rows, err := listAnnouncementRows(ctx, tx, req, true)
		if err != nil {
			return err
		}
		items := make([]adminAnnouncement, len(rows.Items))
		for i, r := range rows.Items {
			items[i] = adminAnnouncement{announcement: announcement{ID: r.ID, Content: r.Content, Pinned: r.Pinned, CreatedAt: r.CreatedAt.UTC()}, Active: r.Active, CreatedBy: r.CreatedBy}
		}
		out = page.Page[adminAnnouncement]{Items: items, NextCursor: rows.NextCursor}
		return nil
	})
	if err != nil {
		return page.Page[adminAnnouncement]{}, err
	}
	return out, nil
}

func latestAnnouncement(ctx context.Context, q db.Querier) (adminAnnouncement, error) {
	r, err := sqlcgen.New(q).GetLatestAnnouncement(ctx)
	if db.IsNoRows(err) {
		return adminAnnouncement{}, ErrAnnouncementNotFound
	}
	if err != nil {
		return adminAnnouncement{}, fmt.Errorf("moderation: 讀取最新公告失敗: %w", err)
	}
	return announcementOf(r), nil
}

func (m *Module) getLatestAnnouncement(ctx context.Context) (announcement, error) {
	out, err := latestAnnouncement(ctx, m.pool)
	return out.announcement, err
}

func (m *Module) getPrimaryAnnouncement(ctx context.Context, p principal.Principal) (adminAnnouncement, error) {
	var out adminAnnouncement
	err := m.readAdmin(ctx, p, func(ctx context.Context, tx db.Tx) error {
		item, err := latestAnnouncement(ctx, tx)
		if err != nil {
			return err
		}
		out = item
		return nil
	})
	if err != nil {
		return adminAnnouncement{}, err
	}
	return out, nil
}

func activeNotice(ctx context.Context, q db.Querier) (adminNotice, error) {
	r, err := sqlcgen.New(q).GetActiveNotice(ctx)
	if db.IsNoRows(err) {
		return adminNotice{}, ErrNoticeNotFound
	}
	if err != nil {
		return adminNotice{}, fmt.Errorf("moderation: 讀取跑馬燈失敗: %w", err)
	}
	return noticeOf(r), nil
}

func (m *Module) getNotice(ctx context.Context) (notice, error) {
	out, err := activeNotice(ctx, m.pool)
	return out.notice, err
}

func (m *Module) getAdminNotice(ctx context.Context, p principal.Principal) (adminNotice, error) {
	var out adminNotice
	err := m.readAdmin(ctx, p, func(ctx context.Context, tx db.Tx) error {
		item, err := activeNotice(ctx, tx)
		if err != nil {
			return err
		}
		out = item
		return nil
	})
	if err != nil {
		return adminNotice{}, err
	}
	return out, nil
}
