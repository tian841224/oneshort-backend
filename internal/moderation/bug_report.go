// 用途：確認回報者身分、合併會員時搬移問題回報，並在單筆回報鎖內套用管理員的修改。

package moderation

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/moderation/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// MergeAccounts 在雙方帳號已鎖定的交易內變更回報者，保留原處理進度與更新時間。
func (m *Module) MergeAccounts(ctx context.Context, tx db.Tx, sourceID, targetID uuid.UUID) error {
	if tx == nil || sourceID == uuid.Nil || targetID == uuid.Nil || sourceID == targetID {
		return fmt.Errorf("moderation.MergeAccounts: 必須提供交易與兩個不同的帳號 ID")
	}
	if err := sqlcgen.New(tx).MoveBugReportsToAccount(ctx, sqlcgen.MoveBugReportsToAccountParams{
		SourceAccountID: sourceID, TargetAccountID: targetID,
	}); err != nil {
		return fmt.Errorf("moderation.MergeAccounts: 搬移問題回報失敗: %w", err)
	}
	return nil
}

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
	err := m.writeAdmin(ctx, p, func(ctx context.Context, tx db.Tx, _ uuid.UUID) error {
		var err error
		out, err = m.updateBugReportTx(ctx, tx, id, edit)
		return err
	})
	if err != nil {
		return bugReport{}, err
	}
	return out, nil
}

func (m *Module) updateBugReportTx(ctx context.Context, tx db.Tx, id uuid.UUID, edit bugReportEdit) (bugReport, error) {
	q := sqlcgen.New(tx)
	row, err := q.GetBugReportForUpdate(ctx, id)
	if db.IsNoRows(err) {
		return bugReport{}, ErrBugReportNotFound
	}
	if err != nil {
		return bugReport{}, fmt.Errorf("moderation: 鎖定問題回報失敗: %w", err)
	}
	next, changed, err := edit.apply(adminBugReportOf(row).bugReport)
	if err != nil {
		return bugReport{}, err
	}
	if !changed {
		return next, nil
	}
	updated, err := q.UpdateBugReport(ctx, sqlcgen.UpdateBugReportParams{
		ID: id, Status: string(next.Status), DeveloperReply: next.DeveloperReply, ChangedAt: m.clock.Now().UTC(),
	})
	if err != nil {
		return bugReport{}, fmt.Errorf("moderation: 更新問題回報失敗: %w", err)
	}
	return adminBugReportOf(updated).bugReport, nil
}
