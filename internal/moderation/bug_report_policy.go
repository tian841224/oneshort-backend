// 用途：驗證回報內容與處理狀態，區分省略、清除與修改回覆。

package moderation

import (
	"fmt"
	"strings"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

type bugReportStatus string

const (
	reportOpen       bugReportStatus = "OPEN"
	reportInProgress bugReportStatus = "IN_PROGRESS"
	reportCompleted  bugReportStatus = "COMPLETED"
)

func (s bugReportStatus) Valid() bool {
	return s == reportOpen || s == reportInProgress || s == reportCompleted
}

func parseBugReportStatus(raw string) (bugReportStatus, error) {
	status := bugReportStatus(raw)
	if !status.Valid() {
		return "", ErrBugReportInvalid
	}
	return status, nil
}

type bugReportInput struct {
	Title       string
	Description string
	Contact     *string
}

func invalidReportText(field string, limit int) error {
	return ErrBugReportInvalid.WithFields(apperr.FieldError{
		Field: field, Code: ErrBugReportInvalid.Code, Message: fmt.Sprintf("文字格式不正確，最多 %d 字", limit),
	})
}

func (in bugReportInput) normalized() (bugReportInput, error) {
	if !validText(in.Title, 128) || strings.TrimSpace(in.Title) == "" {
		return bugReportInput{}, invalidReportText("title", 128)
	}
	if !validText(in.Description, 2000) || strings.TrimSpace(in.Description) == "" {
		return bugReportInput{}, invalidReportText("description", 2000)
	}
	if in.Contact != nil {
		if !validText(*in.Contact, 128) {
			return bugReportInput{}, invalidReportText("contact", 128)
		}
		if strings.TrimSpace(*in.Contact) == "" {
			in.Contact = nil
		}
	}
	return in, nil
}

type bugReportEdit struct {
	Status         opt.Optional[bugReportStatus]
	DeveloperReply opt.Optional[string]
}

func (edit bugReportEdit) apply(current bugReport) (bugReport, bool, error) {
	if edit.Status.IsNull() || (!edit.Status.IsSet() && !edit.DeveloperReply.IsSet()) {
		return bugReport{}, false, ErrBugReportInvalid
	}
	next := current
	if status, ok := edit.Status.Value(); ok {
		if !status.Valid() {
			return bugReport{}, false, ErrBugReportInvalid
		}
		next.Status = status
	}
	if text, ok := edit.DeveloperReply.Value(); ok && (!validText(text, 2000) || strings.TrimSpace(text) == "") {
		return bugReport{}, false, invalidReportText("developer_reply", 2000)
	}
	before := current.DeveloperReply
	after := edit.DeveloperReply.Apply(before)
	next.DeveloperReply = after
	sameReply := before == after || (before != nil && after != nil && *before == *after)
	return next, current.Status != next.Status || !sameReply, nil
}
