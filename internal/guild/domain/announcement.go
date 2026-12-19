// 用途：驗證公告標題與清洗後的內文，依職務、作者及修改欄位決定是否接受異動。

package domain

import (
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

// 公告欄位的長度上限；內文以清洗後的 HTML 計算。
const (
	MaxAnnouncementTitleLen     = 128
	MaxAnnouncementVisibleRunes = 10000
	MaxAnnouncementHTMLLen      = 20000
)

type (
	AnnouncementCreated struct{ GuildID, AnnouncementID uuid.UUID }
	AnnouncementUpdated struct{ GuildID, AnnouncementID uuid.UUID }
	AnnouncementDeleted struct{ GuildID, AnnouncementID uuid.UUID }
)

func (AnnouncementCreated) isGuildEvent() {}
func (AnnouncementUpdated) isGuildEvent() {}
func (AnnouncementDeleted) isGuildEvent() {}

type AnnouncementPatch struct {
	Title  opt.Optional[string]
	Body   opt.Optional[SanitizedHTML]
	Pinned opt.Optional[bool]
}

func (p AnnouncementPatch) validate() error {
	if !p.Title.IsSet() && !p.Body.IsSet() && !p.Pinned.IsSet() {
		return ErrInvalid
	}
	if p.Title.IsSet() {
		title, ok := p.Title.Value()
		if !ok || strings.TrimSpace(title) == "" || strings.ContainsRune(title, '\x00') || !utf8.ValidString(title) || utf8.RuneCountInString(title) > MaxAnnouncementTitleLen {
			return ErrInvalid.WithFields(apperr.FieldError{Field: "title", Code: ErrInvalid.Code, Message: "公告標題不可空白，且不得超過 128 字"})
		}
	}
	if p.Body.IsSet() {
		body, ok := p.Body.Value()
		if !ok || body.VisibleRunes < 1 || body.VisibleRunes > MaxAnnouncementVisibleRunes || body.HTML == "" || utf8.RuneCountInString(body.HTML) > MaxAnnouncementHTMLLen {
			return ErrInvalid.WithFields(apperr.FieldError{Field: "body_html", Code: ErrInvalid.Code, Message: "公告內文不可含零字元，清洗後須有 1 到 10000 字可見文字，HTML 全長不得超過 20000 字"})
		}
	}
	if p.Pinned.IsNull() {
		return ErrInvalid.WithFields(apperr.FieldError{Field: "pinned", Code: ErrInvalid.Code, Message: "置頂設定不可為空"})
	}
	return nil
}

func (g *Guild) CreateAnnouncement(id uuid.UUID, fields AnnouncementPatch) error {
	if !fields.Title.IsSet() || !fields.Body.IsSet() {
		return ErrInvalid
	}
	if err := fields.validate(); err != nil {
		return err
	}
	g.events = append(g.events, AnnouncementCreated{GuildID: g.s.ID, AnnouncementID: id})
	return nil
}

func (g *Guild) UpdateAnnouncement(id uuid.UUID, writer AnnouncementWriter, authorID *uuid.UUID, patch AnnouncementPatch) error {
	if err := writer.canUpdateAnnouncement(authorID, patch); err != nil {
		return err
	}
	if err := patch.validate(); err != nil {
		return err
	}
	g.events = append(g.events, AnnouncementUpdated{GuildID: g.s.ID, AnnouncementID: id})
	return nil
}

func (g *Guild) DeleteAnnouncement(id uuid.UUID, writer AnnouncementWriter, authorID *uuid.UUID) error {
	if err := writer.canChangeContent(authorID); err != nil {
		return err
	}
	g.events = append(g.events, AnnouncementDeleted{GuildID: g.s.ID, AnnouncementID: id})
	return nil
}
