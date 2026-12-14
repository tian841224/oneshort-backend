// Package domain 是公會領域聚合、欄位驗證與授權政策（純函式，不碰 I/O 與資料庫型別）。
//
// 用途：本檔案定義公會（Guild）聚合與不變量：不匯出內部欄位、強制透過方法改變狀態、
// 驗證欄位上限與三態更新規則，並於狀態變動時附加領域事件。
package domain

import (
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/level"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

// 公會欄位的長度與數值上限，與 guild schema 的 CHECK 約束對齊。
const (
	MaxNameLen                 = 64
	MaxDescriptionVisibleRunes = 2000
	MaxDescriptionHTMLLen      = 4000
	MaxIconURLLen              = 512
	MaxCapacity                = 500
	MaxPasswordLen             = 20
	MaxPasswordBytes           = 72
)

// JoinMode 是公會的加入方式。
type JoinMode string

// 公會加入方式。
const (
	JoinModeOpen     JoinMode = "OPEN"
	JoinModePassword JoinMode = "PASSWORD"
	JoinModeApproval JoinMode = "APPROVAL"
)

// Valid 回報 m 是否為合法的加入方式。
func (m JoinMode) Valid() bool {
	return m == JoinModeOpen || m == JoinModePassword || m == JoinModeApproval
}

// ParseJoinMode 將外部字串轉成 JoinMode；非法值回傳 ErrJoinModeInvalid。
func ParseJoinMode(raw string) (JoinMode, error) {
	m := JoinMode(raw)
	if !m.Valid() {
		return "", ErrJoinModeInvalid
	}
	return m, nil
}

// Role 是帳號在公會中的職務。
type Role string

// 公會職務。
const (
	RoleLeader  Role = "LEADER"
	RoleOfficer Role = "OFFICER"
	RoleMember  Role = "MEMBER"
)

// Valid 回報 r 是否為合法的公會職務。
func (r Role) Valid() bool {
	return r == RoleLeader || r == RoleOfficer || r == RoleMember
}

// IsOfficerOrHigher 回報職務是否為會長或幹部。
func (r Role) IsOfficerOrHigher() bool {
	return r == RoleLeader || r == RoleOfficer
}

// SanitizedHTML 是經過白名單清洗後的富文字結果，供領域驗證長度與空值。
type SanitizedHTML struct {
	HTML         string
	VisibleRunes int
}

// Event 是公會聚合產生的領域事件介面。
type Event interface{ isGuildEvent() }

// GuildCreatedEvent 表示新公會已建立。
type GuildCreatedEvent struct{ GuildID uuid.UUID }

// GuildUpdatedEvent 表示公會設定已更新。
type GuildUpdatedEvent struct{ GuildID uuid.UUID }

// GuildDisbandedEvent 表示公會已解散。
type GuildDisbandedEvent struct{ GuildID uuid.UUID }

func (GuildCreatedEvent) isGuildEvent()   {}
func (GuildUpdatedEvent) isGuildEvent()   {}
func (GuildDisbandedEvent) isGuildEvent() {}

// Snapshot 是公會聚合的唯讀快照。
type Snapshot struct {
	ID              uuid.UUID
	Name            string
	DescriptionHTML *string
	IconURL         *string
	JoinMode        JoinMode
	PasswordHash    *string
	Capacity        *int32
	MinLevel        int16
	IsActive        bool
	CreatedBy       *uuid.UUID
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// Guild 是公會聚合，欄位不匯出以強制維護密碼、人數上限、狀態等不變量。
type Guild struct {
	s      Snapshot
	events []Event
}

// NewInput 是建立公會聚合的參數。
type NewInput struct {
	ID           uuid.UUID
	CreatorID    uuid.UUID
	Name         string
	Description  SanitizedHTML
	IconURL      string
	JoinMode     JoinMode
	PasswordHash *string
	Capacity     *int32
	MinLevel     int16
	Now          time.Time
}

// NewGuild 驗證所有不變量並建立啟用中的公會聚合。
func NewGuild(in NewInput) (*Guild, error) {
	if in.ID == uuid.Nil {
		return nil, ErrInvalid.WithFields(apperr.FieldError{Field: "id", Code: ErrInvalid.Code, Message: "公會 ID 不可為空"})
	}
	if !in.JoinMode.Valid() {
		return nil, ErrJoinModeInvalid
	}
	name, err := ValidateName(in.Name)
	if err != nil {
		return nil, err
	}
	desc, err := ValidateDescription(in.Description)
	if err != nil {
		return nil, err
	}
	icon, err := ValidateIconURL(in.IconURL)
	if err != nil {
		return nil, err
	}
	capPtr, err := ValidateCapacity(in.Capacity, 1)
	if err != nil {
		return nil, err
	}
	if err := ValidateMinLevel(in.MinLevel); err != nil {
		return nil, err
	}
	var passHash *string
	if in.JoinMode == JoinModePassword {
		if in.PasswordHash == nil || *in.PasswordHash == "" {
			return nil, ErrPasswordRequired
		}
		passHash = clonePtr(in.PasswordHash)
	} else if in.PasswordHash != nil {
		return nil, ErrInvalid.WithFields(apperr.FieldError{Field: "password", Code: ErrInvalid.Code, Message: "非密碼加入方式不能設定密碼"})
	}

	creator := in.CreatorID
	now := in.Now.UTC()
	g := &Guild{
		s: Snapshot{
			ID:              in.ID,
			Name:            name,
			DescriptionHTML: desc,
			IconURL:         icon,
			JoinMode:        in.JoinMode,
			PasswordHash:    passHash,
			Capacity:        capPtr,
			MinLevel:        in.MinLevel,
			IsActive:        true,
			CreatedBy:       &creator,
			CreatedAt:       now,
			UpdatedAt:       now,
		},
		events: []Event{GuildCreatedEvent{GuildID: in.ID}},
	}
	return g, nil
}

// Rehydrate 從資料庫資料列還原公會聚合（不附加領域事件）。
func Rehydrate(s Snapshot) *Guild {
	return &Guild{
		s: Snapshot{
			ID:              s.ID,
			Name:            s.Name,
			DescriptionHTML: clonePtr(s.DescriptionHTML),
			IconURL:         clonePtr(s.IconURL),
			JoinMode:        s.JoinMode,
			PasswordHash:    clonePtr(s.PasswordHash),
			Capacity:        clonePtr(s.Capacity),
			MinLevel:        s.MinLevel,
			IsActive:        s.IsActive,
			CreatedBy:       clonePtr(s.CreatedBy),
			CreatedAt:       s.CreatedAt,
			UpdatedAt:       s.UpdatedAt,
		},
	}
}

// UpdatePatch 是公會資料的三態部分更新輸入。
type UpdatePatch struct {
	Name        opt.Optional[string]
	Description opt.Optional[SanitizedHTML]
	IconURL     opt.Optional[string]
	JoinMode    opt.Optional[JoinMode]
	NewPassword *string
	Capacity    opt.Optional[int32]
	MinLevel    opt.Optional[int16]
}

// Update 依三態規則更新公會設定並維護所有不變量；失敗時不修改聚合與事件。
func (g *Guild) Update(patch UpdatePatch, currentMembers int32, now time.Time) error {
	if !g.s.IsActive {
		return ErrNotFound
	}
	next := Snapshot{
		ID:              g.s.ID,
		Name:            g.s.Name,
		DescriptionHTML: clonePtr(g.s.DescriptionHTML),
		IconURL:         clonePtr(g.s.IconURL),
		JoinMode:        g.s.JoinMode,
		PasswordHash:    clonePtr(g.s.PasswordHash),
		Capacity:        clonePtr(g.s.Capacity),
		MinLevel:        g.s.MinLevel,
		IsActive:        g.s.IsActive,
		CreatedBy:       clonePtr(g.s.CreatedBy),
		CreatedAt:       g.s.CreatedAt,
		UpdatedAt:       now.UTC(),
	}

	if v, ok := patch.Name.Value(); ok {
		name, err := ValidateName(v)
		if err != nil {
			return err
		}
		next.Name = name
	} else if patch.Name.IsNull() {
		return ErrInvalid.WithFields(apperr.FieldError{Field: "name", Code: ErrInvalid.Code, Message: "公會名稱不可為空"})
	}

	if patch.Description.IsNull() {
		next.DescriptionHTML = nil
	} else if v, ok := patch.Description.Value(); ok {
		desc, err := ValidateDescription(v)
		if err != nil {
			return err
		}
		next.DescriptionHTML = desc
	}

	if patch.IconURL.IsNull() {
		next.IconURL = nil
	} else if v, ok := patch.IconURL.Value(); ok {
		icon, err := ValidateIconURL(v)
		if err != nil {
			return err
		}
		next.IconURL = icon
	}

	if patch.JoinMode.IsNull() {
		return ErrJoinModeInvalid
	}
	if v, ok := patch.JoinMode.Value(); ok {
		if !v.Valid() {
			return ErrJoinModeInvalid
		}
		next.JoinMode = v
	}

	if next.JoinMode != JoinModePassword {
		if patch.NewPassword != nil {
			return ErrInvalid.WithFields(apperr.FieldError{Field: "password", Code: ErrInvalid.Code, Message: "非密碼加入方式不能設定密碼"})
		}
		next.PasswordHash = nil
	} else {
		if patch.NewPassword != nil {
			if *patch.NewPassword == "" {
				return ErrPasswordRequired
			}
			next.PasswordHash = clonePtr(patch.NewPassword)
		}
		if next.PasswordHash == nil || *next.PasswordHash == "" {
			return ErrPasswordRequired
		}
	}

	if patch.Capacity.IsNull() {
		next.Capacity = nil
	} else if v, ok := patch.Capacity.Value(); ok {
		capPtr, err := ValidateCapacity(&v, currentMembers)
		if err != nil {
			return err
		}
		next.Capacity = capPtr
	}

	if patch.MinLevel.IsNull() {
		next.MinLevel = 0
	} else if v, ok := patch.MinLevel.Value(); ok {
		if err := ValidateMinLevel(v); err != nil {
			return err
		}
		next.MinLevel = v
	}

	g.s = next
	g.events = append(g.events, GuildUpdatedEvent{GuildID: g.s.ID})
	return nil
}

// Disband 停用公會並附加 GuildDisbandedEvent；已停用時回傳 ErrNotFound。
func (g *Guild) Disband(now time.Time) error {
	if !g.s.IsActive {
		return ErrNotFound
	}
	g.s.IsActive = false
	g.s.UpdatedAt = now.UTC()
	g.events = append(g.events, GuildDisbandedEvent{GuildID: g.s.ID})
	return nil
}

// Snapshot 回傳公會狀態的深層副本。
func (g *Guild) Snapshot() Snapshot {
	return Snapshot{
		ID:              g.s.ID,
		Name:            g.s.Name,
		DescriptionHTML: clonePtr(g.s.DescriptionHTML),
		IconURL:         clonePtr(g.s.IconURL),
		JoinMode:        g.s.JoinMode,
		PasswordHash:    clonePtr(g.s.PasswordHash),
		Capacity:        clonePtr(g.s.Capacity),
		MinLevel:        g.s.MinLevel,
		IsActive:        g.s.IsActive,
		CreatedBy:       clonePtr(g.s.CreatedBy),
		CreatedAt:       g.s.CreatedAt,
		UpdatedAt:       g.s.UpdatedAt,
	}
}

// PullEvents 取出並清空聚合累積的領域事件。
func (g *Guild) PullEvents() []Event {
	out := g.events
	g.events = nil
	return out
}

// ValidateName 驗證公會名稱（原輸入不超過 MaxNameLen 字元，去除前後空白後不得為空）。
func ValidateName(raw string) (string, error) {
	if utf8.RuneCountInString(raw) > MaxNameLen {
		return "", ErrInvalid.WithFields(apperr.FieldError{
			Field: "name", Code: ErrInvalid.Code, Message: fmt.Sprintf("公會名稱不能超過 %d 字", MaxNameLen),
		})
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ErrInvalid.WithFields(apperr.FieldError{
			Field: "name", Code: ErrInvalid.Code, Message: "公會名稱不可為空",
		})
	}
	if !utf8.ValidString(trimmed) || strings.IndexFunc(trimmed, unicode.IsControl) >= 0 {
		return "", ErrInvalid.WithFields(apperr.FieldError{
			Field: "name", Code: ErrInvalid.Code, Message: "公會名稱包含無效或控制字元",
		})
	}
	return trimmed, nil
}

// ValidateDescription 驗證清洗後的公會介紹 HTML 與可見字元上限；無可見文字時正規化為 nil。
func ValidateDescription(s SanitizedHTML) (*string, error) {
	if s.VisibleRunes == 0 {
		return nil, nil
	}
	if strings.ContainsRune(s.HTML, '\x00') {
		return nil, ErrInvalid.WithFields(apperr.FieldError{
			Field: "description_html", Code: ErrInvalid.Code, Message: "公會介紹不能包含 NUL 字元",
		})
	}
	if s.VisibleRunes > MaxDescriptionVisibleRunes || utf8.RuneCountInString(s.HTML) > MaxDescriptionHTMLLen {
		return nil, ErrInvalid.WithFields(apperr.FieldError{
			Field:   "description_html",
			Code:    ErrInvalid.Code,
			Message: fmt.Sprintf("公會介紹可見文字不能超過 %d 字，HTML 總長不能超過 %d 字", MaxDescriptionVisibleRunes, MaxDescriptionHTMLLen),
		})
	}
	v := s.HTML
	return &v, nil
}

// ValidateIconURL 驗證公會圖示網址：空白時正規化為 nil；非空時必須為合法 https:// 網址且不含帳密與空白。
func ValidateIconURL(raw string) (*string, error) {
	if utf8.RuneCountInString(raw) > MaxIconURLLen {
		return nil, ErrInvalid.WithFields(apperr.FieldError{
			Field: "icon_url", Code: ErrInvalid.Code, Message: fmt.Sprintf("公會圖示網址不能超過 %d 字", MaxIconURLLen),
		})
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	for _, r := range trimmed {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return nil, ErrInvalid.WithFields(apperr.FieldError{
				Field: "icon_url", Code: ErrInvalid.Code, Message: "公會圖示網址不能包含空白或控制字元",
			})
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil || !strings.HasPrefix(trimmed, "https://") || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" || u.User != nil {
		return nil, ErrInvalid.WithFields(apperr.FieldError{
			Field: "icon_url", Code: ErrInvalid.Code, Message: "公會圖示網址必須是合法的 https:// 網址",
		})
	}
	return &trimmed, nil
}

// ValidateCapacity 驗證人數上限；nil 或 0 正規化為 nil（無上限），小於目前人數回傳 ErrCapacityTooSmall。
func ValidateCapacity(capPtr *int32, currentMembers int32) (*int32, error) {
	if capPtr == nil || *capPtr == 0 {
		return nil, nil
	}
	if *capPtr < 0 || *capPtr > MaxCapacity {
		return nil, ErrInvalid.WithFields(apperr.FieldError{
			Field: "capacity", Code: ErrInvalid.Code, Message: fmt.Sprintf("人數上限必須為 0（無上限）或 1–%d", MaxCapacity),
		})
	}
	if *capPtr < currentMembers {
		return nil, ErrCapacityTooSmall
	}
	v := *capPtr
	return &v, nil
}

// ValidateMinLevel 驗證公會等級門檻（0–200，0 代表無門檻）。
func ValidateMinLevel(lvl int16) error {
	if lvl < 0 || int(lvl) > level.Max {
		return ErrInvalid.WithFields(apperr.FieldError{
			Field: "min_level", Code: ErrInvalid.Code, Message: fmt.Sprintf("等級門檻必須介於 0–%d", level.Max),
		})
	}
	return nil
}

// ValidatePassword 驗證公會加入密碼（1–MaxPasswordLen 字元且不超過 MaxPasswordBytes 位元組）。
func ValidatePassword(password string) error {
	n := utf8.RuneCountInString(password)
	if n < 1 || n > MaxPasswordLen {
		return ErrInvalid.WithFields(apperr.FieldError{
			Field: "password", Code: ErrInvalid.Code, Message: fmt.Sprintf("公會密碼必須為 1–%d 字", MaxPasswordLen),
		})
	}
	if len(password) > MaxPasswordBytes {
		return ErrInvalid.WithFields(apperr.FieldError{
			Field: "password", Code: ErrInvalid.Code, Message: fmt.Sprintf("公會密碼不能超過 %d 位元組", MaxPasswordBytes),
		})
	}
	return nil
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
