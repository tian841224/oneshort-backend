// 用途：驗證回報的文字內容，並定義處理狀態。

package moderation

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

type bugReportStatus string

// 後端只讀出狀態，這組值供契約匯出列舉，須與資料庫約束一致。
//
//nolint:unused // 契約匯出由原始碼讀取，沒有執行期引用
const (
	reportOpen       bugReportStatus = "OPEN"
	reportInProgress bugReportStatus = "IN_PROGRESS"
	reportCompleted  bugReportStatus = "COMPLETED"
)

const (
	bugReportTitleLimit       = 128
	bugReportDescriptionLimit = 2000
	bugReportContactLimit     = 128
)

type bugReportInput struct {
	Title       string
	Description string
	Contact     *string
}

func validText(text string, limit int) bool {
	return utf8.ValidString(text) && !strings.ContainsRune(text, '\x00') && utf8.RuneCountInString(text) <= limit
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
