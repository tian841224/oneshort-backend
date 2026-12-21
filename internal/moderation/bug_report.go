// 用途：確認回報者身分，並在單筆回報鎖內套用管理員的修改。

package moderation

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/moderation/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

func (m *Module) authorizeReportReplay(ctx context.Context, p principal.Principal) error {
	_, err := m.identity.GetCurrentPrincipal(ctx, m.pool, p)
	return err
}

func (m *Module) submitBugReport(ctx context.Context, p principal.Principal, in bugReportInput) (bugReport, error) {
	input, err := in.normalized()
	if err != nil {
		return bugReport{}, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return bugReport{}, err
	}
	var out bugReport
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		var reporterID *uuid.UUID
		if p.HasSession() {
			// 已辨識的登入失效時拒絕寫入，不能改以匿名提交。
			fresh, err := m.identity.LockSession(ctx, tx, p)
			if err != nil {
				return err
			}
			reporterID = &fresh.AccountID
		}
		row, err := sqlcgen.New(tx).InsertBugReport(ctx, sqlcgen.InsertBugReportParams{
			ID: id, Title: input.Title, Description: input.Description, Contact: input.Contact,
			ReporterAccountID: reporterID, CreatedAt: m.clock.Now().UTC(),
		})
		if err != nil {
			return fmt.Errorf("moderation: 新增問題回報失敗: %w", err)
		}
		out = adminBugReportOf(row).bugReport
		return nil
	})
	if err != nil {
		return bugReport{}, err
	}
	return out, nil
}

func (m *Module) updateBugReport(ctx context.Context, p principal.Principal, id uuid.UUID, edit bugReportEdit) (bugReport, error) {
	var out bugReport
	err := m.writeAdmin(ctx, p, func(ctx context.Context, tx db.Tx, adminID uuid.UUID) error {
		var err error
		out, err = m.updateBugReportTx(ctx, tx, id, adminID, edit)
		return err
	})
	if err != nil {
		return bugReport{}, err
	}
	return out, nil
}

func (m *Module) updateBugReportTx(ctx context.Context, tx db.Tx, id, adminID uuid.UUID, edit bugReportEdit) (bugReport, error) {
	q := sqlcgen.New(tx)
	row, err := q.GetBugReportForUpdate(ctx, id)
	if db.IsNoRows(err) {
		return bugReport{}, ErrBugReportNotFound
	}
	if err != nil {
		return bugReport{}, fmt.Errorf("moderation: 鎖定問題回報失敗: %w", err)
	}
	current := adminBugReportOf(row)
	visibilityChanged, err := edit.visibilityChanged(current)
	if err != nil {
		return bugReport{}, err
	}
	next, changed, err := edit.apply(current.bugReport)
	if err != nil {
		return bugReport{}, err
	}
	if !changed && !visibilityChanged {
		return next, nil
	}
	params := sqlcgen.UpdateBugReportParams{
		ID: id, Status: string(next.Status), DeveloperReply: next.DeveloperReply, ChangedAt: m.clock.Now().UTC(),
		Visibility: row.Visibility, HiddenAt: row.HiddenAt, HiddenBy: row.HiddenBy, HiddenReason: row.HiddenReason,
	}
	if visibilityChanged {
		if adminID == uuid.Nil {
			return bugReport{}, ErrBugReportInvalid
		}
		target, _ := edit.Visibility.Value()
		params.Visibility = string(target)
		params.HiddenAt, params.HiddenBy, params.HiddenReason = nil, nil, nil
		if target == reportHidden {
			params.HiddenAt, params.HiddenBy = &params.ChangedAt, &adminID
			params.HiddenReason = edit.HiddenReason.Apply(row.HiddenReason)
		}
	}
	updated, err := q.UpdateBugReport(ctx, params)
	if err != nil {
		return bugReport{}, fmt.Errorf("moderation: 更新問題回報失敗: %w", err)
	}
	if visibilityChanged {
		if err := q.LogBugReportVisibility(ctx, sqlcgen.LogBugReportVisibilityParams{
			ReportID: id, ActorID: adminID, Visibility: updated.Visibility, Reason: updated.HiddenReason, ChangedAt: params.ChangedAt,
		}); err != nil {
			return bugReport{}, fmt.Errorf("moderation: 記錄問題回報公開範圍失敗: %w", err)
		}
	}
	return adminBugReportOf(updated).bugReport, nil
}
