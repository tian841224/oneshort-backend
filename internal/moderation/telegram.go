// 用途：在單一交易中重驗系統管理員、記錄更新編號並執行指令，提交後才回覆私訊。

package moderation

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/moderation/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

const telegramHelp = `/announce <內容> 新增一般公告
/delete <公告 UUID> 刪除公告
/clear 清空所有公告
/notice <內容> 更新跑馬燈
/notice_clear 清除跑馬燈
/bugs 查詢最新十筆未完成回報
/bugs all 查詢最新十筆回報
/bugs done 查詢最新十筆已完成回報
/bug <回報 UUID 或至少四碼的唯一前綴> 查詢詳情
/bug_status <回報 UUID> <open|in_progress|completed> 修改狀態
/bug_reply <回報 UUID> <內容> 更新回覆
/help 顯示指令說明`

func (m *Module) processTelegram(ctx context.Context, update telegramUpdate) error {
	msg := update.Message
	if m.bot == nil || !msg.fromOwner(m.bot.owner) {
		return nil
	}
	name, args := telegramCommand(msg.Text, m.bot.username)
	if name == "" {
		return nil
	}
	author := uuid.MustParse(identity.TelegramAdminID)
	var reply string
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		authErr := m.identity.LockSystemAdmin(ctx, tx, author)
		if authErr != nil && !errors.Is(authErr, apperr.ErrAdminRequired) {
			return authErr
		}
		// 撤權期間的更新只記編號，防止恢復權限後因重送而生效。
		n, err := sqlcgen.New(tx).RecordTelegramUpdate(ctx, sqlcgen.RecordTelegramUpdateParams{
			UpdateID: update.UpdateID, ReceivedAt: m.clock.Now().UTC(),
		})
		if err != nil {
			return err
		}
		if n == 0 || authErr != nil {
			// 交易重試時不能送出前一次未提交的回覆。
			reply = ""
			return nil
		}
		result, err := m.executeTelegram(ctx, tx, author, name, args)
		switch {
		case errors.Is(err, ErrAnnouncementNotFound):
			result = "找不到系統公告"
		case errors.Is(err, ErrBugReportNotFound):
			result = "找不到問題回報"
		case errors.Is(err, ErrBugReportInvalid), errors.Is(err, ErrInvalid):
			result = telegramUsage(name)
		case err != nil:
			return err
		}
		reply = result
		return nil
	})
	if err != nil {
		// 交易錯誤可能包含輸入內容，不能交給 HTTP 錯誤日誌。
		m.bot.logger.ErrorContext(ctx, "Telegram 指令交易失敗")
		return apperr.ErrInternal
	}
	if reply != "" {
		var topic int64
		if msg.IsTopicMessage && msg.ThreadID > 0 {
			topic = msg.ThreadID
		}
		m.bot.reply(ctx, topic, reply)
	}
	return nil
}

func telegramUsage(name string) string {
	for line := range strings.SplitSeq(telegramHelp, "\n") {
		if strings.HasPrefix(line, "/"+name+" ") {
			return "用法：" + line
		}
	}
	return "未知指令，請用 /help"
}

func (m *Module) executeTelegram(ctx context.Context, tx db.Tx, author uuid.UUID, name, args string) (string, error) {
	switch name {
	case "announce":
		values, err := (createInput{Content: args}).values()
		if err != nil {
			return "", err
		}
		item, err := m.createAnnouncementTx(ctx, tx, author, values)
		if err != nil {
			return "", err
		}
		return "已新增公告 " + item.ID.String(), nil
	case "delete":
		id, ok := telegramWriteID(strings.TrimSpace(args))
		if !ok {
			return telegramUsage(name), nil
		}
		return "已刪除公告 " + id.String(), m.deleteAnnouncementTx(ctx, tx, id)
	case "notice":
		if err := validateContent(args, noticeLimit); err != nil {
			return "", err
		}
		_, err := m.replaceNoticeTx(ctx, tx, author, args)
		return "已更新跑馬燈", err
	case "clear", "notice_clear", "help":
		if strings.TrimSpace(args) != "" {
			return telegramUsage(name), nil
		}
		switch name {
		case "clear":
			return "已清空所有公告", m.clearAnnouncementsTx(ctx, tx)
		case "notice_clear":
			return "已清除跑馬燈", m.clearNoticeTx(ctx, tx)
		default:
			return telegramHelp, nil
		}
	case "bugs":
		return listTelegramReports(ctx, tx, strings.TrimSpace(args))
	case "bug":
		return findTelegramReport(ctx, tx, strings.TrimSpace(args))
	case "bug_status", "bug_reply":
		return m.editTelegramReport(ctx, tx, name, args)
	default:
		return "未知指令，請用 /help", nil
	}
}
