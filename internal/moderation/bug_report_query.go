// 用途：讀取公開的問題回報，依建立時間及回報 ID 分頁，不含聯絡方式與回報者。

package moderation

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/moderation/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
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

func bugReportOf(r sqlcgen.ListPublicBugReportsRow) bugReport {
	return bugReport{
		ID: r.ID, Title: r.Title, Description: r.Description, Status: bugReportStatus(r.Status),
		DeveloperReply: r.DeveloperReply, CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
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

func (m *Module) listBugReports(ctx context.Context, req page.Request[bugReportCursor]) (page.Page[bugReport], error) {
	if req.Limit < 1 || req.Limit > page.MaxLimit || (req.After != nil && !req.After.Valid()) {
		return page.Page[bugReport]{}, apperr.ErrValidation
	}
	args := sqlcgen.ListPublicBugReportsParams{PageLimit: int32(req.Limit + 1)}
	if key := req.After; key != nil {
		args.BeforeAt, args.BeforeID = &key.At, key.ID
	}
	rows, err := sqlcgen.New(m.pool).ListPublicBugReports(ctx, args)
	if err != nil {
		return page.Page[bugReport]{}, fmt.Errorf("moderation: 查詢公開回報失敗: %w", err)
	}
	items := make([]bugReport, len(rows))
	for i, r := range rows {
		items[i] = bugReportOf(r)
	}
	return page.Build(items, req.Limit, bugReport.cursor)
}
