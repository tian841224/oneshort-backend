// 用途：讀取有效公告與跑馬燈，只回傳公開欄位，不含作者與啟用狀態。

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
)

type announcement struct {
	ID        uuid.UUID `json:"id"`
	Content   string    `json:"content"`
	Pinned    bool      `json:"pinned"`
	CreatedAt time.Time `json:"created_at"`
}

type notice struct {
	ID        uuid.UUID `json:"id"`
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"created_at"`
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

func (m *Module) listAnnouncements(ctx context.Context, req page.Request[listCursor]) (page.Page[announcement], error) {
	var empty page.Page[announcement]
	if req.Limit < 1 || req.Limit > page.MaxLimit || (req.After != nil && !req.After.Valid()) {
		return empty, apperr.ErrValidation
	}
	args := sqlcgen.ListAnnouncementsParams{IncludeTop: true, PageLimit: int32(req.Limit + 1)}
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
	rows, err := sqlcgen.New(m.pool).ListAnnouncements(ctx, args)
	if err != nil {
		return empty, fmt.Errorf("moderation: 讀取公告列表失敗: %w", err)
	}
	listed, err := page.Build(rows, req.Limit, func(r sqlcgen.ListAnnouncementsRow) listCursor {
		return listCursor{Top: &r.IsTop, At: r.CreatedAt.UTC(), ID: r.ID}
	})
	if err != nil {
		return empty, err
	}
	items := make([]announcement, len(listed.Items))
	for i, r := range listed.Items {
		items[i] = announcement{ID: r.ID, Content: r.Content, Pinned: r.Pinned, CreatedAt: r.CreatedAt.UTC()}
	}
	return page.Page[announcement]{Items: items, NextCursor: listed.NextCursor}, nil
}

func (m *Module) getLatestAnnouncement(ctx context.Context) (announcement, error) {
	r, err := sqlcgen.New(m.pool).GetLatestAnnouncement(ctx)
	if db.IsNoRows(err) {
		return announcement{}, ErrAnnouncementNotFound
	}
	if err != nil {
		return announcement{}, fmt.Errorf("moderation: 讀取最新公告失敗: %w", err)
	}
	return announcement{ID: r.ID, Content: r.Content, Pinned: r.Pinned, CreatedAt: r.CreatedAt.UTC()}, nil
}

func (m *Module) getNotice(ctx context.Context) (notice, error) {
	r, err := sqlcgen.New(m.pool).GetActiveNotice(ctx)
	if db.IsNoRows(err) {
		return notice{}, ErrNoticeNotFound
	}
	if err != nil {
		return notice{}, fmt.Errorf("moderation: 讀取跑馬燈失敗: %w", err)
	}
	return notice{ID: r.ID, Content: r.Content, CreatedAt: r.CreatedAt.UTC()}, nil
}
