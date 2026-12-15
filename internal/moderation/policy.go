// 用途：判斷管理資格、內容界線、公告欄位的預設值與公開資料是否改變。

package moderation

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

const (
	announcementLimit = 4000
	noticeLimit       = 240
)

func canManageContent(p principal.Principal) error {
	if !p.HasSession() {
		return apperr.ErrSessionRequired
	}
	if !p.IsMember() || !p.IsAdmin {
		return apperr.ErrAdminRequired
	}
	return nil
}

func validText(text string, limit int) bool {
	return utf8.ValidString(text) && !strings.ContainsRune(text, '\x00') && utf8.RuneCountInString(text) <= limit
}

// 只用去除空白後的內容判斷是否為空，長度與儲存都以原文為準。
func validateContent(content string, limit int) error {
	if !validText(content, limit) || strings.TrimSpace(content) == "" {
		return ErrInvalid.WithFields(apperr.FieldError{Field: "content", Code: ErrInvalid.Code, Message: fmt.Sprintf("內容不可空白或含零字元，最多 %d 字", limit)})
	}
	return nil
}

type createInput struct {
	Content string
	Pinned  opt.Optional[bool]
	Active  opt.Optional[bool]
}

type updateInput struct {
	Content opt.Optional[string]
	Pinned  opt.Optional[bool]
	Active  opt.Optional[bool]
}

type announcementValues struct {
	Content string
	Pinned  bool
	Active  bool
}

func (in createInput) values() (announcementValues, error) {
	return updateInput{Content: opt.Of(in.Content), Pinned: in.Pinned, Active: in.Active}.apply(announcementValues{Active: true})
}

func (in updateInput) apply(current announcementValues) (announcementValues, error) {
	if !in.Content.IsSet() && !in.Pinned.IsSet() && !in.Active.IsSet() {
		return announcementValues{}, ErrInvalid
	}
	if in.Content.IsNull() || in.Pinned.IsNull() || in.Active.IsNull() {
		return announcementValues{}, ErrInvalid
	}
	if text, ok := in.Content.Value(); ok {
		if err := validateContent(text, announcementLimit); err != nil {
			return announcementValues{}, err
		}
		current.Content = text
	}
	if pinned, ok := in.Pinned.Value(); ok {
		current.Pinned = pinned
	}
	if active, ok := in.Active.Value(); ok {
		current.Active = active
	}
	return current, nil
}

func (v announcementValues) publicChanged(next announcementValues) bool {
	return (v.Active || next.Active) && v != next
}
