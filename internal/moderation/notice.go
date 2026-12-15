// 用途：替換或停用唯一生效的跑馬燈，保留歷史內容及原作者。

package moderation

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/moderation/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

func (m *Module) replaceNotice(ctx context.Context, p principal.Principal, content string) (adminNotice, error) {
	if err := validateContent(content, noticeLimit); err != nil {
		return adminNotice{}, err
	}
	var out adminNotice
	err := m.writeAdmin(ctx, p, func(ctx context.Context, tx db.Tx, adminID uuid.UUID) error {
		var err error
		out, err = m.replaceNoticeTx(ctx, tx, adminID, content)
		return err
	})
	if err != nil {
		return adminNotice{}, err
	}
	return out, nil
}

func (m *Module) replaceNoticeTx(ctx context.Context, tx db.Tx, adminID uuid.UUID, content string) (adminNotice, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return adminNotice{}, err
	}
	q := sqlcgen.New(tx)
	if err := q.LockNotices(ctx); err != nil {
		return adminNotice{}, err
	}
	if _, err := q.DeactivateNotice(ctx); err != nil {
		return adminNotice{}, fmt.Errorf("moderation: 停用原跑馬燈失敗: %w", err)
	}
	row, err := q.InsertNotice(ctx, sqlcgen.InsertNoticeParams{ID: id, Content: content, CreatedBy: &adminID, CreatedAt: m.clock.Now().UTC()})
	if err != nil {
		return adminNotice{}, fmt.Errorf("moderation: 新增跑馬燈失敗: %w", err)
	}
	if err := broadcastNotice(ctx, tx, m.outbox); err != nil {
		return adminNotice{}, err
	}
	return noticeOf(row), nil
}

func (m *Module) clearNotice(ctx context.Context, p principal.Principal) error {
	return m.writeAdmin(ctx, p, func(ctx context.Context, tx db.Tx, _ uuid.UUID) error {
		return m.clearNoticeTx(ctx, tx)
	})
}

func (m *Module) clearNoticeTx(ctx context.Context, tx db.Tx) error {
	q := sqlcgen.New(tx)
	if err := q.LockNotices(ctx); err != nil {
		return err
	}
	n, err := q.DeactivateNotice(ctx)
	if err != nil {
		return fmt.Errorf("moderation: 清除跑馬燈失敗: %w", err)
	}
	if n == 0 {
		return nil
	}
	return broadcastNotice(ctx, tx, m.outbox)
}
