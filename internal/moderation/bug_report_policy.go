// 用途：驗證回報內容與處理狀態，區分省略、清除與修改回覆。

package moderation

import (
	"fmt"
	"strings"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

type bugReportStatus string

type reportVisibility string

const (
	reportPublic reportVisibility = "PUBLIC"
	reportHidden reportVisibility = "HIDDEN"
)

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

func (v reportVisibility) Valid() bool {
	return v == reportPublic || v == reportHidden
}

func parseReportVisibility(raw string) (reportVisibility, error) {
	visibility := reportVisibility(raw)
	if !visibility.Valid() {
		return "", ErrBugReportInvalid
	}
	return visibility, nil
}

const (
	bugReportTitleLimit       = 128
	bugReportDescriptionLimit = 2000
	bugReportContactLimit     = 128
	bugReportReplyLimit       = 2000
	bugReportReasonLimit      = 500
)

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
	if !validText(in.Title, bugReportTitleLimit) || strings.TrimSpace(in.Title) == "" {
		return bugReportInput{}, invalidReportText("title", bugReportTitleLimit)
	}
	if !validText(in.Description, bugReportDescriptionLimit) || strings.TrimSpace(in.Description) == "" {
		return bugReportInput{}, invalidReportText("description", bugReportDescriptionLimit)
	}
	if in.Contact != nil {
		if !validText(*in.Contact, bugReportContactLimit) {
			return bugReportInput{}, invalidReportText("contact", bugReportContactLimit)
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
	Visibility     opt.Optional[reportVisibility]
	HiddenReason   opt.Optional[string]
}

// 公開範圍獨立於處理進度。重送隱藏且未指定原因時，保留原操作紀錄。
func (edit bugReportEdit) visibilityChanged(current adminBugReport) (bool, error) {
	target, set := edit.Visibility.Value()
	if edit.Visibility.IsNull() || (edit.HiddenReason.IsSet() && target != reportHidden) {
		return false, ErrBugReportInvalid
	}
	if !set {
		return false, nil
	}
	if !target.Valid() {
		return false, ErrBugReportInvalid
	}
	if reason, ok := edit.HiddenReason.Value(); ok && (!validText(reason, bugReportReasonLimit) || strings.TrimSpace(reason) == "") {
		return false, invalidReportText("hidden_reason", bugReportReasonLimit)
	}
	before := current.HiddenReason
	after := edit.HiddenReason.Apply(before)
	same := before == after || (before != nil && after != nil && *before == *after)
	return target != current.Visibility || !same, nil
}

func (edit bugReportEdit) apply(current bugReport) (bugReport, bool, error) {
	if edit.Status.IsNull() || (!edit.Status.IsSet() && !edit.DeveloperReply.IsSet() && !edit.Visibility.IsSet()) {
		return bugReport{}, false, ErrBugReportInvalid
	}
	next := current
	if status, ok := edit.Status.Value(); ok {
		if !status.Valid() {
			return bugReport{}, false, ErrBugReportInvalid
		}
		next.Status = status
	}
	if text, ok := edit.DeveloperReply.Value(); ok && (!validText(text, bugReportReplyLimit) || strings.TrimSpace(text) == "") {
		return bugReport{}, false, invalidReportText("developer_reply", bugReportReplyLimit)
	}
	before := current.DeveloperReply
	after := edit.DeveloperReply.Apply(before)
	next.DeveloperReply = after
	sameReply := before == after || (before != nil && after != nil && *before == *after)
	return next, current.Status != next.Status || !sameReply, nil
}
