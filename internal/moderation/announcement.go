// 用途：建立、編輯、覆寫最新有效公告或刪除公告，只有公開資料改變時才廣播。

package moderation

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/moderation/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

func (m *Module) createAnnouncement(ctx context.Context, p principal.Principal, in createInput) (adminAnnouncement, error) {
	values, err := in.values()
	if err != nil {
		return adminAnnouncement{}, err
	}
	var out adminAnnouncement
	err = m.writeAdmin(ctx, p, func(ctx context.Context, tx db.Tx, adminID uuid.UUID) error {
		var err error
		out, err = m.createAnnouncementTx(ctx, tx, adminID, values)
		return err
	})
	if err != nil {
		return adminAnnouncement{}, err
	}
	return out, nil
}

func (m *Module) createAnnouncementTx(ctx context.Context, tx db.Tx, adminID uuid.UUID, values announcementValues) (adminAnnouncement, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return adminAnnouncement{}, err
	}
	if err := sqlcgen.New(tx).LockAnnouncements(ctx); err != nil {
		return adminAnnouncement{}, err
	}
	return m.insertAnnouncement(ctx, tx, id, adminID, values)
}

func (m *Module) insertAnnouncement(ctx context.Context, tx db.Tx, id, adminID uuid.UUID, values announcementValues) (adminAnnouncement, error) {
	row, err := sqlcgen.New(tx).InsertAnnouncement(ctx, sqlcgen.InsertAnnouncementParams{
		ID: id, Content: values.Content, Pinned: values.Pinned, Active: values.Active, CreatedBy: &adminID, CreatedAt: m.clock.Now().UTC(),
	})
	if err != nil {
		return adminAnnouncement{}, fmt.Errorf("moderation: 新增公告失敗: %w", err)
	}
	if row.Active {
		if err := broadcastAnnouncements(ctx, tx, m.outbox); err != nil {
			return adminAnnouncement{}, err
		}
	}
	return announcementOf(row), nil
}

func (m *Module) updateAnnouncement(ctx context.Context, p principal.Principal, id uuid.UUID, in updateInput) (adminAnnouncement, error) {
	var out adminAnnouncement
	err := m.writeContent(ctx, p, (*sqlcgen.Queries).LockAnnouncements, func(ctx context.Context, tx db.Tx, _ uuid.UUID) error {
		current, err := sqlcgen.New(tx).GetAnnouncementForUpdate(ctx, id)
		if db.IsNoRows(err) {
			return ErrAnnouncementNotFound
		}
		if err != nil {
			return fmt.Errorf("moderation: 鎖定公告失敗: %w", err)
		}
		item, err := m.applyAnnouncement(ctx, tx, current, in)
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

// 主要公告依建立時間決定，不受列表置頂影響。不存在時才使用預先產生的 ID。
func (m *Module) putPrimary(ctx context.Context, p principal.Principal, content string) (adminAnnouncement, bool, error) {
	values, err := (createInput{Content: content}).values()
	if err != nil {
		return adminAnnouncement{}, false, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return adminAnnouncement{}, false, err
	}
	var out adminAnnouncement
	var created bool
	err = m.writeContent(ctx, p, (*sqlcgen.Queries).LockAnnouncements, func(ctx context.Context, tx db.Tx, adminID uuid.UUID) error {
		current, err := sqlcgen.New(tx).GetLatestAnnouncementForUpdate(ctx)
		missing := db.IsNoRows(err)
		var item adminAnnouncement
		switch {
		case missing:
			item, err = m.insertAnnouncement(ctx, tx, id, adminID, values)
		case err != nil:
			return fmt.Errorf("moderation: 鎖定最新公告失敗: %w", err)
		default:
			item, err = m.applyAnnouncement(ctx, tx, current, updateInput{Content: opt.Of(content)})
		}
		if err != nil {
			return err
		}
		out, created = item, missing
		return nil
	})
	if err != nil {
		return adminAnnouncement{}, false, err
	}
	return out, created, nil
}

func (m *Module) applyAnnouncement(ctx context.Context, tx db.Tx, current sqlcgen.ModerationAnnouncement, in updateInput) (adminAnnouncement, error) {
	before := announcementValues{Content: current.Content, Pinned: current.Pinned, Active: current.Active}
	next, err := in.apply(before)
	if err != nil {
		return adminAnnouncement{}, err
	}
	if before == next {
		return announcementOf(current), nil
	}
	row, err := sqlcgen.New(tx).UpdateAnnouncement(ctx, sqlcgen.UpdateAnnouncementParams{
		ID: current.ID, Content: next.Content, Pinned: next.Pinned, Active: next.Active,
	})
	if err != nil {
		return adminAnnouncement{}, fmt.Errorf("moderation: 編輯公告失敗: %w", err)
	}
	if before.publicChanged(next) {
		if err := broadcastAnnouncements(ctx, tx, m.outbox); err != nil {
			return adminAnnouncement{}, err
		}
	}
	return announcementOf(row), nil
}

func (m *Module) deleteAnnouncement(ctx context.Context, p principal.Principal, id uuid.UUID) error {
	return m.writeAdmin(ctx, p, func(ctx context.Context, tx db.Tx, _ uuid.UUID) error {
		return m.deleteAnnouncementTx(ctx, tx, id)
	})
}

func (m *Module) deleteAnnouncementTx(ctx context.Context, tx db.Tx, id uuid.UUID) error {
	q := sqlcgen.New(tx)
	if err := q.LockAnnouncements(ctx); err != nil {
		return err
	}
	active, err := q.DeleteAnnouncement(ctx, id)
	if db.IsNoRows(err) {
		return ErrAnnouncementNotFound
	}
	if err != nil {
		return fmt.Errorf("moderation: 刪除公告失敗: %w", err)
	}
	if !active {
		return nil
	}
	return broadcastAnnouncements(ctx, tx, m.outbox)
}

func (m *Module) clearAnnouncements(ctx context.Context, p principal.Principal) error {
	return m.writeAdmin(ctx, p, func(ctx context.Context, tx db.Tx, _ uuid.UUID) error {
		return m.clearAnnouncementsTx(ctx, tx)
	})
}

func (m *Module) clearAnnouncementsTx(ctx context.Context, tx db.Tx) error {
	q := sqlcgen.New(tx)
	if err := q.LockAnnouncements(ctx); err != nil {
		return err
	}
	visible, err := q.DeleteAllAnnouncements(ctx)
	if err != nil {
		return fmt.Errorf("moderation: 清空公告失敗: %w", err)
	}
	if !visible {
		return nil
	}
	return broadcastAnnouncements(ctx, tx, m.outbox)
}
