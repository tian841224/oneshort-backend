// 用途：確認回報者身分並寫入問題回報。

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
		out = bugReportOf(sqlcgen.ListPublicBugReportsRow(row))
		return nil
	})
	if err != nil {
		return bugReport{}, err
	}
	return out, nil
}
