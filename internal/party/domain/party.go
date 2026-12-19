// Package domain 是隊伍聚合與規則（純函式，不碰 I/O、傳輸或儲存型別）。
//
// 用途：隊伍的狀態與席位有必須強制維護的不變量（狀態由席位佔用推導、配對保留指定席位、
// 即時隊伍的成員佔用活動排他），聚合欄位不匯出，只能透過 New 與後續方法改變，
// 避免同套件內直接賦值繞過規則。
package domain

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/level"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

// 欄位長度與數量上限，與 party schema 的 CHECK 一致（長度以原始輸入的字元數計）。
const (
	MaxSlots       = 6
	MaxTitleLen    = 64
	MaxNoteLen     = 500
	MaxCustomName  = 64
	MaxSlotNoteLen = 500
	MaxPasswordLen = 20
	MaxJobClassIDs = 64
	// MaxPlaceholderLabel 是手動佔位名稱的字數上限。
	MaxPlaceholderLabel = 20
	activeWindow        = 24 * time.Hour
	firstSlotOrder      = 1
)

// GrantTTL 是密碼驗證成功後，檢視隊伍詳情的授權有效時間。
const GrantTTL = 24 * time.Hour

// ChannelPattern 是遊戲頻道的格式：1–4 位數字。
const ChannelPattern = `^[0-9]{1,4}$`

var channelRe = regexp.MustCompile(ChannelPattern)

// Kind 是隊伍種類：一般或快速。
type Kind string

// 隊伍種類。
const (
	KindStandard Kind = "STANDARD"
	KindQuick    Kind = "QUICK"
)

// Valid 回報 k 是否是合法的種類。
func (k Kind) Valid() bool { return k == KindStandard || k == KindQuick }

// Scope 是隊伍範圍：公開或公會限定。
type Scope string

// 隊伍範圍。
const (
	ScopePublic Scope = "PUBLIC"
	ScopeGuild  Scope = "GUILD"
)

// Valid 回報 s 是否是合法的範圍。
func (s Scope) Valid() bool { return s == ScopePublic || s == ScopeGuild }

// Timing 是隊伍時機：即時或預約。
type Timing string

// 隊伍時機。
const (
	TimingImmediate Timing = "IMMEDIATE"
	TimingScheduled Timing = "SCHEDULED"
)

// Type 是隊伍的目標類型。
type Type string

// 目標類型。
const (
	TypeBoss     Type = "BOSS"
	TypeGroup    Type = "GROUP"
	TypeTraining Type = "TRAINING"
)

// Valid 回報 t 是否是合法的目標類型。
func (t Type) Valid() bool { return t == TypeBoss || t == TypeGroup || t == TypeTraining }

// Status 是隊伍狀態。
type Status string

// 隊伍狀態。
const (
	StatusRecruiting Status = "RECRUITING"
	StatusActive     Status = "ACTIVE"
	StatusHidden     Status = "HIDDEN"
	StatusClosed     Status = "CLOSED"
)

// Valid 回報 s 是否是合法的狀態。
func (s Status) Valid() bool {
	return s == StatusRecruiting || s == StatusActive || s == StatusHidden || s == StatusClosed
}

// MemberRole 是成員在隊伍中的角色。
type MemberRole string

const (
	RoleLeader MemberRole = "LEADER"
	RoleMember MemberRole = "MEMBER"
)

// SlotInput 是建立時單一席位的條件；空的 JobClassIDs 代表不限職業，nil 等級代表不限。
// CharacterID 是隊長放進此席的自己的其他角色，不受席位條件限制；第一席固定是隊長，不能指定。
type SlotInput struct {
	JobClassIDs []int16
	MinLevel    *int16
	MaxLevel    *int16
	IsRequired  bool
	IsOpen      *bool
	Note        string
	CharacterID *uuid.UUID
}

// GuildMatch 依席位順序保留配對名單，包含隊長。空席的角色 ID 為空 UUID。
type GuildMatch struct {
	RunID        uuid.UUID
	CharacterIDs []uuid.UUID
}

// NewInput 是建立隊伍所需的全部資料。沒有配對名單時，隊長佔第一格。
type NewInput struct {
	ID              uuid.UUID
	SlotIDs         []uuid.UUID // 與 Slots 一一對應
	LeaderMemberID  uuid.UUID
	LeaderCharacter uuid.UUID

	Kind    Kind
	Scope   Scope
	GuildID *uuid.UUID
	Type    Type

	TargetRaidID     *uuid.UUID
	TargetMapID      *int32
	TargetCustomName *string

	Title            string
	Note             string
	Channel          *string
	ScheduledAt      *time.Time // nil 代表即時隊伍
	RequiresPassword bool
	Password         string // 明文；加密由呼叫端處理，領域層只驗證
	RequiresApproval bool
	AllowUnlinked    bool

	Slots []SlotInput
	Match *GuildMatch
	Now   time.Time
}

// SlotSnapshot 是席位的唯讀快照。
type SlotSnapshot struct {
	ID          uuid.UUID
	SlotOrder   int16
	JobClassIDs []int16
	MinLevel    *int16
	MaxLevel    *int16
	IsRequired  bool
	IsOpen      bool
	Note        string
}

// LeaderSnapshot 是建立時隊長成員紀錄的唯讀快照。
type LeaderSnapshot struct {
	MemberID    uuid.UUID
	CharacterID uuid.UUID
	SlotID      uuid.UUID
	Exclusive   bool
	JoinedAt    time.Time
}

// AssignedMember 是建立時除隊長外已取得席位的角色，來自公會配對或隊長指定自己的其他角色。
type AssignedMember struct {
	SlotID      uuid.UUID
	CharacterID uuid.UUID
}

// Snapshot 是聚合的唯讀快照，供儲存層寫入；修改它不會影響聚合。
type Snapshot struct {
	ID               uuid.UUID
	Kind             Kind
	Scope            Scope
	GuildID          *uuid.UUID
	Timing           Timing
	ScheduledAt      *time.Time
	Type             Type
	TargetRaidID     *uuid.UUID
	TargetMapID      *int32
	TargetCustomName *string
	Title            string
	Note             string
	Channel          *string
	RequiresPassword bool
	Password         string
	RequiresApproval bool
	AllowUnlinked    bool
	Status           Status
	LastActivityAt   time.Time
	ActiveUntil      time.Time
	Revision         int64
	CreatedAt        time.Time
	Slots            []SlotSnapshot
	Leader           LeaderSnapshot

	GeneratedByMatchRunID *uuid.UUID
	AssignedMembers       []AssignedMember
}

// Party 是隊伍聚合。欄位不匯出：狀態由席位佔用推導，不能被外部直接指定。
type Party struct {
	s Snapshot
}

// Policy 回傳這支隊伍的種類規則。
func (p *Party) Policy() Policy {
	return Policy{Kind: p.s.Kind, Scope: p.s.Scope, Timing: p.s.Timing}
}

// Snapshot 回傳聚合內容的深層複本。
func (p *Party) Snapshot() Snapshot {
	out := p.s
	out.Slots = make([]SlotSnapshot, len(p.s.Slots))
	for i, sl := range p.s.Slots {
		sl.JobClassIDs = slices.Clone(sl.JobClassIDs)
		sl.MinLevel = clonePtr(sl.MinLevel)
		sl.MaxLevel = clonePtr(sl.MaxLevel)
		out.Slots[i] = sl
	}
	out.GuildID = clonePtr(out.GuildID)
	out.ScheduledAt = clonePtr(out.ScheduledAt)
	out.TargetRaidID = clonePtr(out.TargetRaidID)
	out.TargetMapID = clonePtr(out.TargetMapID)
	out.TargetCustomName = clonePtr(out.TargetCustomName)
	out.Channel = clonePtr(out.Channel)
	out.GeneratedByMatchRunID = clonePtr(out.GeneratedByMatchRunID)
	out.AssignedMembers = slices.Clone(out.AssignedMembers)
	return out
}

func clonePtr[T any](v *T) *T {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

// New 驗證輸入並建立隊伍。配對依指定席位入隊，其餘由隊長佔第一格。
// 輸入不符合規則回 ErrInvalid（附欄位明細）；SlotIDs 與 Slots 長度不一致是呼叫端的程式錯誤，回一般錯誤。
func New(in NewInput) (*Party, error) {
	if len(in.SlotIDs) != len(in.Slots) {
		return nil, fmt.Errorf("party: SlotIDs 數量 %d 與 Slots 數量 %d 不一致", len(in.SlotIDs), len(in.Slots))
	}
	v := validator{}
	policy := Policy{Kind: in.Kind, Scope: in.Scope, Timing: TimingImmediate}
	if in.ScheduledAt != nil {
		policy.Timing = TimingScheduled
	}

	if !policy.Supported() {
		v.add("scope", "公會限定隊伍只開放一般隊伍")
	} else if !policy.ValidGuildID(in.GuildID) {
		v.add("guild_id", "公會隊伍必須指定公會，公開隊伍不可指定公會")
	}
	title := v.description(in)
	v.schedule(in, policy)
	v.password(in)
	slots := v.slots(in, policy)
	companions := v.companions(in, slots)

	if err := v.err(); err != nil {
		return nil, err
	}

	start := in.Now
	if in.ScheduledAt != nil {
		start = *in.ScheduledAt
	}
	s := Snapshot{
		ID:               in.ID,
		Kind:             in.Kind,
		Scope:            in.Scope,
		GuildID:          clonePtr(in.GuildID),
		Timing:           policy.Timing,
		ScheduledAt:      clonePtr(in.ScheduledAt),
		Type:             in.Type,
		TargetRaidID:     clonePtr(in.TargetRaidID),
		TargetMapID:      clonePtr(in.TargetMapID),
		TargetCustomName: trimmedPtr(in.TargetCustomName),
		Title:            title,
		Note:             in.Note,
		Channel:          clonePtr(in.Channel),
		RequiresPassword: in.RequiresPassword,
		Password:         in.Password,
		RequiresApproval: in.RequiresApproval,
		AllowUnlinked:    in.AllowUnlinked,
		LastActivityAt:   in.Now,
		ActiveUntil:      start.Add(activeWindow),
		Revision:         1,
		CreatedAt:        in.Now,
		Slots:            slots,
		Leader: LeaderSnapshot{
			MemberID:    in.LeaderMemberID,
			CharacterID: in.LeaderCharacter,
			SlotID:      slots[0].ID,
			Exclusive:   policy.Exclusive(),
			JoinedAt:    in.Now,
		},
	}
	s.AssignedMembers = companions
	if in.Match != nil {
		if err := s.assignGuildMatch(policy, *in.Match); err != nil {
			return nil, err
		}
	}
	if err := s.validateTimes(); err != nil {
		return nil, err
	}
	occupied := map[uuid.UUID]bool{s.Leader.SlotID: true}
	for _, m := range s.AssignedMembers {
		occupied[m.SlotID] = true
	}
	openEmpty := 0
	for _, sl := range s.Slots {
		if sl.IsOpen && !occupied[sl.ID] {
			openEmpty++
		}
	}
	s.Status = statusFor(len(slots), len(slots)-openEmpty)
	return &Party{s: s}, nil
}

// 角色資格由公會在同一交易鎖定並驗證。配對保留原席位，隊長也可能在中間或最後一格。
func (s *Snapshot) assignGuildMatch(policy Policy, match GuildMatch) error {
	if !policy.canMatch() || s.Type != TypeBoss || s.TargetRaidID == nil || *s.TargetRaidID == uuid.Nil ||
		s.RequiresPassword || s.RequiresApproval || match.RunID == uuid.Nil || len(match.CharacterIDs) != len(s.Slots) {
		return ErrInvalid
	}
	seen := make(map[uuid.UUID]bool, len(s.Slots))
	for i, id := range match.CharacterIDs {
		slot := s.Slots[i]
		if id == uuid.Nil {
			if slot.IsRequired {
				return ErrInvalid
			}
			continue
		}
		if seen[id] {
			return ErrInvalid
		}
		seen[id] = true
		if id == s.Leader.CharacterID {
			s.Leader.SlotID = slot.ID
		} else {
			s.AssignedMembers = append(s.AssignedMembers, AssignedMember{SlotID: slot.ID, CharacterID: id})
		}
	}
	if !seen[s.Leader.CharacterID] {
		return ErrInvalid
	}
	s.GeneratedByMatchRunID = &match.RunID
	s.ActiveUntil = s.ScheduledAt.Add(2 * time.Hour)
	return nil
}

// CheckSlotCount 檢查席位數量是否在 1–MaxSlots；建立用例在產生任何 ID 之前先呼叫，避免為過量的席位做無謂的工作。
func CheckSlotCount(n int) error {
	if f, bad := slotCountField(n); bad {
		return ErrInvalid.WithFields(f)
	}
	return nil
}

func slotCountField(n int) (apperr.FieldError, bool) {
	if n >= 1 && n <= MaxSlots {
		return apperr.FieldError{}, false
	}
	return apperr.FieldError{Field: "slots", Code: ErrInvalid.Code, Message: fmt.Sprintf("席位必須為 1–%d 格", MaxSlots)}, true
}

// statusFor 由席位數與已佔用數推導可見狀態（隱藏與關閉不會因人數變化而改變，不在這裡處理）。
func statusFor(slots, occupied int) Status {
	if occupied >= slots {
		return StatusActive
	}
	return StatusRecruiting
}

func trimmedPtr(s *string) *string {
	if s == nil {
		return nil
	}
	t := strings.TrimSpace(*s)
	return &t
}

// validator 收集所有欄位錯誤，一次回報給使用者。
type validator struct{ fields []apperr.FieldError }

func (v *validator) add(field, msg string) {
	v.fields = append(v.fields, apperr.FieldError{Field: field, Code: ErrInvalid.Code, Message: msg})
}

func (v *validator) err() error {
	if len(v.fields) == 0 {
		return nil
	}
	return ErrInvalid.WithFields(v.fields...)
}

func (v *validator) description(in NewInput) string {
	title := strings.TrimSpace(in.Title)
	if title == "" || utf8.RuneCountInString(in.Title) > MaxTitleLen {
		v.add("title", fmt.Sprintf("標題必須為 1–%d 字", MaxTitleLen))
	}
	if utf8.RuneCountInString(in.Note) > MaxNoteLen {
		v.add("note", fmt.Sprintf("備註不能超過 %d 字", MaxNoteLen))
	}
	if in.Channel != nil && !channelRe.MatchString(*in.Channel) {
		v.add("channel", "頻道必須是 1–4 位數字")
	}
	v.target(in)
	return title
}

// target 檢查目標欄位與類型一致：BOSS／GROUP 在清單目標與自訂名稱中擇一，TRAINING 只能指定地圖。
func (v *validator) target(in NewInput) {
	switch in.Type {
	case TypeTraining:
		if in.TargetMapID == nil || in.TargetRaidID != nil || in.TargetCustomName != nil {
			v.add("target", "練功隊伍只能指定地圖")
		}
	case TypeBoss, TypeGroup:
		if in.TargetMapID != nil || (in.TargetRaidID == nil) == (in.TargetCustomName == nil) {
			v.add("target", "必須從清單選擇目標，或輸入自訂名稱，兩者擇一")
			return
		}
		if in.TargetCustomName != nil {
			name := strings.TrimSpace(*in.TargetCustomName)
			if name == "" || utf8.RuneCountInString(*in.TargetCustomName) > MaxCustomName {
				v.add("target", fmt.Sprintf("自訂目標名稱必須為 1–%d 字", MaxCustomName))
			}
		}
	default:
		v.add("type", "目標類型必須是 BOSS、GROUP 或 TRAINING")
	}
}

// schedule 檢查預約時間：快速隊伍不能預約，預約時間必須晚於現在。
func (v *validator) schedule(in NewInput, policy Policy) {
	if in.ScheduledAt == nil {
		return
	}
	if !policy.SchedulingAllowed() {
		v.add("scheduled_at", "快速隊伍不能預約")
		return
	}
	if !in.ScheduledAt.After(in.Now) {
		v.add("scheduled_at", "預約時間必須晚於現在")
	}
}

// password 檢查密碼與審核設定：開啟密碼才能給密碼；密碼與審核不能同時開啟。
func (v *validator) password(in NewInput) {
	switch {
	case in.RequiresPassword && (in.Password == "" || utf8.RuneCountInString(in.Password) > MaxPasswordLen):
		v.add("password", fmt.Sprintf("密碼必須為 1–%d 字", MaxPasswordLen))
	case !in.RequiresPassword && in.Password != "":
		v.add("password", "沒有開啟密碼時不能提供密碼")
	}
	if in.RequiresPassword && in.RequiresApproval {
		v.add("requires_approval", "密碼與審核不能同時開啟")
	}
}

// slots 檢查席位數量與各席位條件，回傳正規化後的席位（排序並去重職業，快速隊伍清除加入條件）。
func (v *validator) slots(in NewInput, policy Policy) []SlotSnapshot {
	if f, bad := slotCountField(len(in.Slots)); bad {
		v.fields = append(v.fields, f)
		return nil
	}
	out := make([]SlotSnapshot, len(in.Slots))
	allowRequired := in.Match != nil
	for i, sl := range in.Slots {
		field := fmt.Sprintf("slots[%d]", i)
		out[i] = v.slot(in.SlotIDs[i], int16(firstSlotOrder+i), sl, policy, allowRequired, field+".")
		if !out[i].IsOpen && (i == 0 || sl.CharacterID != nil || in.Match != nil) {
			v.add(field+".is_open", "已安排成員的席位不能關閉招募")
		}
	}
	return out
}

// companions 收集隊長在建立時放進指定席位的其他角色。角色歸屬與停用狀態由呼叫端在交易內鎖定後驗證。
func (v *validator) companions(in NewInput, slots []SlotSnapshot) []AssignedMember {
	if len(slots) != len(in.Slots) {
		return nil
	}
	seen := map[uuid.UUID]bool{in.LeaderCharacter: true}
	var out []AssignedMember
	for i, sl := range in.Slots {
		if sl.CharacterID == nil {
			continue
		}
		field := fmt.Sprintf("slots[%d].character_id", i)
		id := *sl.CharacterID
		switch {
		case in.Match != nil:
			v.add(field, "公會配對建隊不能指定角色")
		case i == 0:
			v.add(field, "第一席固定是隊長")
		case id == uuid.Nil:
			v.add(field, "請提供有效的角色")
		case seen[id]:
			v.add(field, "同一個角色不能佔兩個席位")
		default:
			seen[id] = true
			out = append(out, AssignedMember{SlotID: slots[i].ID, CharacterID: id})
		}
	}
	return out
}

func (v *validator) slot(id uuid.UUID, order int16, sl SlotInput, policy Policy, allowRequired bool, field string) SlotSnapshot {
	if utf8.RuneCountInString(sl.Note) > MaxSlotNoteLen {
		v.add(field+"note", fmt.Sprintf("席位備註不能超過 %d 字", MaxSlotNoteLen))
	}
	isOpen := true
	if sl.IsOpen != nil {
		isOpen = *sl.IsOpen
	}
	snap := SlotSnapshot{ID: id, SlotOrder: order, IsOpen: isOpen, Note: sl.Note, JobClassIDs: []int16{}}
	if policy.SlotConditionsAllowed() {
		snap.JobClassIDs = normalizeJobs(sl.JobClassIDs)
		snap.MinLevel, snap.MaxLevel = clonePtr(sl.MinLevel), clonePtr(sl.MaxLevel)
		if allowRequired {
			snap.IsRequired = sl.IsRequired
		}
		if len(snap.JobClassIDs) > MaxJobClassIDs {
			v.add(field+"job_class_ids", fmt.Sprintf("職業條件最多 %d 個", MaxJobClassIDs))
		}
		v.levels(field, snap.MinLevel, snap.MaxLevel)
	}
	return snap
}

// levels 檢查等級區間：兩端各自在 1–200，且最低不高於最高。
func (v *validator) levels(field string, lo, hi *int16) {
	if lo != nil && !level.Valid(int(*lo)) {
		v.add(field+"min_level", "最低等級必須在 1–200")
	}
	if hi != nil && !level.Valid(int(*hi)) {
		v.add(field+"max_level", "最高等級必須在 1–200")
		return
	}
	if lo != nil && hi != nil && level.Valid(int(*lo)) && *lo > *hi {
		v.add(field+"max_level", "最高等級不能低於最低等級")
	}
}

// normalizeJobs 排序並去除重複的職業 ID；回傳的一定是非 nil 切片（空陣列代表不限）。
func normalizeJobs(ids []int16) []int16 {
	out := slices.Clone(ids)
	if out == nil {
		out = []int16{}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// PostgreSQL 可儲存超過四位數的年份，須先確認換算成 UTC 後也能輸出 JSON。
func (s Snapshot) validateTimes() error {
	var v validator
	check := func(field string, t time.Time) {
		if _, err := t.UTC().MarshalJSON(); err != nil {
			v.add(field, "時間超出可表示的範圍")
		}
	}
	if s.ScheduledAt != nil {
		check("scheduled_at", *s.ScheduledAt)
	}
	check("active_until", s.ActiveUntil)
	return v.err()
}
