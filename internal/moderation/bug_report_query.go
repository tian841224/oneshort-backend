// 用途：分開公開回報與管理端可見欄位，依建立時間及回報 ID 分頁。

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

type bugReport struct {
	ID             uuid.UUID       `json:"id"`
	Title          string          `json:"title"`
	Description    string          `json:"description"`
	Status         bugReportStatus `json:"status"`
	DeveloperReply *string         `json:"developer_reply"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

type adminBugReport struct {
	bugReport
	Visibility        reportVisibility `json:"visibility"`
	HiddenAt          *time.Time       `json:"hidden_at"`
	HiddenBy          *uuid.UUID       `json:"hidden_by"`
	HiddenReason      *string          `json:"hidden_reason"`
	Contact           *string          `json:"contact"`
	ReporterAccountID *uuid.UUID       `json:"reporter_account_id"`
}

func adminBugReportOf(r sqlcgen.ModerationBugReport) adminBugReport {
	return adminBugReport{
		bugReport: bugReport{
			ID: r.ID, Title: r.Title, Description: r.Description, Status: bugReportStatus(r.Status),
			DeveloperReply: r.DeveloperReply, CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
		},
		Contact: r.Contact, ReporterAccountID: r.ReporterAccountID,
		Visibility: reportVisibility(r.Visibility), HiddenAt: r.HiddenAt, HiddenBy: r.HiddenBy, HiddenReason: r.HiddenReason,
	}
}

type bugReportCursor struct {
	At time.Time `json:"created_at"`
	ID uuid.UUID `json:"id"`
}

func (c bugReportCursor) Valid() bool {
	return !c.At.IsZero() && c.ID != uuid.Nil
}

func (r bugReport) cursor() bugReportCursor {
	return bugReportCursor{At: r.CreatedAt, ID: r.ID}
}

func reportPageArgs(req page.Request[bugReportCursor]) (sqlcgen.ListPublicBugReportsParams, error) {
	if req.Limit < 1 || req.Limit > page.MaxLimit || (req.After != nil && !req.After.Valid()) {
		return sqlcgen.ListPublicBugReportsParams{}, apperr.ErrValidation
	}
	args := sqlcgen.ListPublicBugReportsParams{PageLimit: int32(req.Limit + 1)}
	if key := req.After; key != nil {
		args.BeforeAt, args.BeforeID = &key.At, key.ID
	}
	return args, nil
}

func (m *Module) listBugReports(ctx context.Context, req page.Request[bugReportCursor]) (page.Page[bugReport], error) {
	args, err := reportPageArgs(req)
	if err != nil {
		return page.Page[bugReport]{}, err
	}
	rows, err := sqlcgen.New(m.pool).ListPublicBugReports(ctx, args)
	if err != nil {
		return page.Page[bugReport]{}, fmt.Errorf("moderation: 查詢公開回報失敗: %w", err)
	}
	items := make([]bugReport, len(rows))
	for i, r := range rows {
		items[i] = bugReport{
			ID: r.ID, Title: r.Title, Description: r.Description, Status: bugReportStatus(r.Status),
			DeveloperReply: r.DeveloperReply, CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
		}
	}
	return page.Build(items, req.Limit, bugReport.cursor)
}

func (m *Module) listAdminBugReports(ctx context.Context, p principal.Principal, req page.Request[bugReportCursor], status *bugReportStatus) (page.Page[adminBugReport], error) {
	var out page.Page[adminBugReport]
	if status != nil && !status.Valid() {
		return out, ErrBugReportInvalid
	}
	args, err := reportPageArgs(req)
	if err != nil {
		return out, err
	}
	err = m.readAdmin(ctx, p, func(ctx context.Context, tx db.Tx) error {
		q := sqlcgen.New(tx)
		var rows []sqlcgen.ModerationBugReport
		var err error
		if status == nil {
			rows, err = q.ListAdminBugReports(ctx, sqlcgen.ListAdminBugReportsParams(args))
		} else {
			rows, err = q.ListAdminBugReportsByStatus(ctx, sqlcgen.ListAdminBugReportsByStatusParams{
				Status: string(*status), BeforeAt: args.BeforeAt, BeforeID: args.BeforeID, PageLimit: args.PageLimit,
			})
		}
		if err != nil {
			return fmt.Errorf("moderation: 查詢回報列表失敗: %w", err)
		}
		items := make([]adminBugReport, len(rows))
		for i, r := range rows {
			items[i] = adminBugReportOf(r)
		}
		out, err = page.Build(items, req.Limit, adminBugReport.cursor)
		return err
	})
	if err != nil {
		return page.Page[adminBugReport]{}, err
	}
	return out, nil
}

func (m *Module) getAdminBugReport(ctx context.Context, p principal.Principal, id uuid.UUID) (adminBugReport, error) {
	var out adminBugReport
	err := m.readAdmin(ctx, p, func(ctx context.Context, tx db.Tx) error {
		r, err := sqlcgen.New(tx).GetAdminBugReport(ctx, id)
		if db.IsNoRows(err) {
			return ErrBugReportNotFound
		}
		if err != nil {
			return fmt.Errorf("moderation: 讀取問題回報失敗: %w", err)
		}
		out = adminBugReportOf(r)
		return nil
	})
	if err != nil {
		return adminBugReport{}, err
	}
	return out, nil
}
