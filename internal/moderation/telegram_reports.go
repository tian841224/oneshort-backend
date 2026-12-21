// 用途：以管理員私訊查詢及處理問題回報。回覆列出聯絡方式，省略回報者帳號。

package moderation

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/moderation/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

func listTelegramReports(ctx context.Context, tx db.Tx, filter string) (string, error) {
	q := sqlcgen.New(tx)
	var rows []sqlcgen.ModerationBugReport
	var err error
	switch filter {
	case "":
		rows, err = q.ListUnfinishedBugReports(ctx)
	case "all":
		rows, err = q.ListAdminBugReports(ctx, sqlcgen.ListAdminBugReportsParams{PageLimit: 10})
	case "done":
		rows, err = q.ListAdminBugReportsByStatus(ctx, sqlcgen.ListAdminBugReportsByStatusParams{PageLimit: 10, Status: string(reportCompleted)})
	default:
		return "用法：/bugs、/bugs all 或 /bugs done", nil
	}
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "沒有符合的問題回報", nil
	}
	summaries := make([]string, len(rows))
	for i, row := range rows {
		summaries[i] = telegramReportSummary(row)
	}
	return strings.Join(summaries, "\n\n"), nil
}

func telegramReportSummary(row sqlcgen.ModerationBugReport) string {
	contact := "未填"
	if row.Contact != nil {
		contact = *row.Contact
	}
	return fmt.Sprintf("%s  %s\n%s\n建立時間：%s\n聯絡方式：%s", row.ID, row.Status, row.Title,
		row.CreatedAt.In(gamecalendar.Location).Format(time.RFC3339), contact)
}

func findTelegramReport(ctx context.Context, tx db.Tx, prefix string) (string, error) {
	low, high, ok := telegramReportRange(prefix)
	if !ok {
		return telegramUsage("bug"), nil
	}
	rows, err := sqlcgen.New(tx).FindBugReportsInRange(ctx, sqlcgen.FindBugReportsInRangeParams{FirstID: low, LastID: high})
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", ErrBugReportNotFound
	}
	if len(rows) > 1 {
		return "符合多筆回報，請提供更長的 UUID 前綴", nil
	}
	row := rows[0]
	reply := "尚未回覆"
	if row.DeveloperReply != nil {
		reply = *row.DeveloperReply
	}
	return fmt.Sprintf("%s\n描述：%s\n開發者回覆：%s\n更新時間：%s", telegramReportSummary(row), row.Description, reply,
		row.UpdatedAt.In(gamecalendar.Location).Format(time.RFC3339)), nil
}

func (m *Module) editTelegramReport(ctx context.Context, tx db.Tx, name, args string) (string, error) {
	rawID, value := splitTelegramArg(strings.TrimLeft(args, " \t\n\r"))
	id, ok := telegramWriteID(rawID)
	if !ok {
		return telegramUsage(name), nil
	}
	var edit bugReportEdit
	if name == "bug_status" {
		switch strings.TrimSpace(value) {
		case "open":
			edit.Status = opt.Of(reportOpen)
		case "in_progress":
			edit.Status = opt.Of(reportInProgress)
		case "completed":
			edit.Status = opt.Of(reportCompleted)
		default:
			return telegramUsage(name), nil
		}
	} else {
		edit.DeveloperReply = opt.Of(value)
	}
	row, err := m.updateBugReportTx(ctx, tx, id, uuid.Nil, edit)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("已更新回報 %s  %s", row.ID, row.Status), nil
}
