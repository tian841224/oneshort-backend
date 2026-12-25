// 用途：隊伍的唯讀查詢：詳情（依檢視者遮罩密碼與頻道，並檢查檢視資格）與列表（公開／公會／我的隊伍、可選篩選、keyset 分頁）。
// 查詢直接走 sqlcgen、不經聚合；GET 沒有任何副作用。

package party

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/level"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

// closedRetention 是已關閉的隊伍在「我的隊伍」與成員檢視中保留的時間。
const closedRetention = 72 * time.Hour

// Target 是隊伍的目標：清單目標、地圖或自訂名稱三擇一，Name 是顯示名稱。
type Target struct {
	RaidTargetID *uuid.UUID
	MapID        *int32
	CustomName   *string
	Name         string
}

// MemberCharacter 是席位佔用者的角色顯示資料（讀取當下的最新值）。
type MemberCharacter struct {
	ID         uuid.UUID
	PlayerCode *string
	Name       string
	JobClassID int16
	Level      int16
}

// SlotMember 是佔用席位的成員；手動佔位沒有 Character，只有 PlaceholderLabel。
type SlotMember struct {
	MemberID         uuid.UUID
	Role             string
	Character        *MemberCharacter
	PlaceholderLabel *string
	JoinedAt         time.Time
}

// Slot 是席位與目前的佔用者（空位的 Member 為 nil）。
type Slot struct {
	ID          uuid.UUID
	SlotOrder   int16
	JobClassIDs []int16
	MinLevel    *int16
	MaxLevel    *int16
	IsRequired  bool
	IsOpen      bool
	Note        string
	Member      *SlotMember
}

// Viewer 是檢視者與這支隊伍的關係。
type Viewer struct {
	chat                  realtime.RoomAccess
	IsMember              bool
	IsManager             bool
	IsVisitor             bool
	HasPendingApplication bool
}

// Detail 是隊伍詳情。Password 只給管理者，Channel 給成員、管理者，以及公開列表可見的開放房。
type Detail struct {
	ID               uuid.UUID
	Kind             domain.Kind
	Scope            domain.Scope
	GuildID          *uuid.UUID
	Timing           domain.Timing
	ScheduledAt      *time.Time
	Type             domain.Type
	Target           Target
	Title            string
	Note             string
	Channel          *string
	RequiresPassword bool
	Password         *string
	RequiresApproval bool
	AllowUnlinked    bool
	Status           domain.Status
	HiddenReason     *string
	ActiveUntil      time.Time
	CloseReason      *string
	ClosedAt         *time.Time
	Revision         int64
	CreatedAt        time.Time
	UpdatedAt        time.Time
	Slots            []Slot
	Viewer           Viewer
}

// viewerAccess 是檢視者在這支隊伍上的身分，詳情的各種遮罩與資格都由它推導。
type viewerAccess struct {
	Viewer
	wasMemberAtClose bool // 關閉時仍在隊中（保留期內可以檢視）
	grant            bool
}

// GetParty 回傳隊伍詳情。隱藏時限成員與管理者，關閉後限保留期內的關團成員。
// 有密碼的隊伍要求檢視者是成員、管理者、有待審申請、持有未過期的驗證授權，或已驗證密碼的快速隊伍 visitor。
func (m *Module) GetParty(ctx context.Context, p principal.Principal, id uuid.UUID) (Detail, error) {
	// 授權、版本與席位必須屬於同一個快照，避免離隊後讀到新成員資料。
	var out Detail
	err := m.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		d, err := m.getParty(ctx, sqlcgen.New(tx), p, id)
		out = d
		return err
	})
	if err != nil {
		return Detail{}, err
	}
	return out, nil
}

func (m *Module) getParty(ctx context.Context, q *sqlcgen.Queries, p principal.Principal, id uuid.UUID) (Detail, error) {
	row, err := q.GetParty(ctx, id)
	if db.IsNoRows(err) {
		return Detail{}, ErrNotFound
	}
	if err != nil {
		return Detail{}, fmt.Errorf("party.GetParty: 查詢隊伍失敗: %w", err)
	}
	policy := policyOf(row.Kind, row.Scope, row.Timing)
	if !p.HasSession() && !policy.CanView(row.GuildID, false) {
		return Detail{}, ErrNotFound
	}
	now := m.clock.Now()
	access, err := m.loadViewerAccess(ctx, q, p, row, now)
	if err != nil {
		return Detail{}, err
	}
	status := domain.Status(row.Status)
	if status == domain.StatusHidden && !access.IsMember && !access.IsManager {
		return Detail{}, ErrNotFound
	}
	if status == domain.StatusClosed && !access.wasMemberAtClose {
		return Detail{}, ErrNotFound
	}
	passwordCleared := access.IsMember || access.wasMemberAtClose || access.IsManager || access.HasPendingApplication || access.grant || access.IsVisitor
	if row.RequiresPassword && !passwordCleared {
		return Detail{}, ErrPasswordRequired
	}

	slots, err := q.ListPartySlots(ctx, id)
	if err != nil {
		return Detail{}, fmt.Errorf("party.GetParty: 查詢席位失敗: %w", err)
	}
	d := Detail{
		ID: row.ID, Kind: domain.Kind(row.Kind), Scope: domain.Scope(row.Scope), GuildID: row.GuildID, Timing: domain.Timing(row.Timing),
		ScheduledAt: row.ScheduledAt, Type: domain.Type(row.Type),
		Target: Target{RaidTargetID: row.TargetRaidID, MapID: row.TargetMapID, CustomName: row.TargetCustomName, Name: row.TargetName},
		Title:  row.Title, Note: row.Note, RequiresPassword: row.RequiresPassword,
		RequiresApproval: row.RequiresApproval, AllowUnlinked: row.AllowUnlinked,
		Status: status, HiddenReason: row.HiddenReason, ActiveUntil: row.ActiveUntil,
		CloseReason: row.CloseReason, ClosedAt: row.ClosedAt, Revision: row.Revision,
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		Slots:  slotsFromRows(slots),
		Viewer: access.Viewer,
	}
	if access.IsMember || access.IsManager || policy.PublicChannelVisible(status, row.RequiresPassword, row.RequiresApproval) {
		d.Channel = row.Channel
	}
	if access.IsManager && row.RequiresPassword {
		pw, err := m.passwordKeys.Decrypt(row.PasswordCiphertext, row.ID[:])
		if err != nil {
			return Detail{}, fmt.Errorf("party.GetParty: 解密隊伍密碼失敗: %w", err)
		}
		s := string(pw)
		d.Password = &s
	}
	return d, nil
}

// loadViewerAccess 讀出檢視者帳號與這支隊伍的關係；匿名檢視者什麼關係都沒有。
func (m *Module) loadViewerAccess(ctx context.Context, q *sqlcgen.Queries, p principal.Principal, row sqlcgen.GetPartyRow, now time.Time) (viewerAccess, error) {
	var a viewerAccess
	if !p.HasSession() {
		return a, nil
	}
	rowAccess, err := partyAccess(ctx, q, row.ID, p)
	if err != nil {
		return a, err
	}
	a.Viewer = viewerOf(rowAccess)
	a.wasMemberAtClose = rowAccess.MemberAtClose && row.ClosedAt != nil && row.ClosedAt.After(now.Add(-closedRetention))
	if row.RequiresPassword && !a.IsMember && !a.IsManager && !a.IsVisitor && !a.HasPendingApplication && !a.wasMemberAtClose {
		a.grant, err = q.HasActivePasswordGrant(ctx, sqlcgen.HasActivePasswordGrantParams{PartyID: row.ID, AccountID: p.AccountID, Now: now})
		if err != nil {
			return a, fmt.Errorf("party.GetParty: 查詢密碼授權失敗: %w", err)
		}
	}
	return a, nil
}

func slotsFromRows(rows []sqlcgen.ListPartySlotsRow) []Slot {
	out := make([]Slot, len(rows))
	for i, r := range rows {
		s := Slot{
			ID: r.ID, SlotOrder: r.SlotOrder, JobClassIDs: r.JobClassIds,
			MinLevel: r.MinLevel, MaxLevel: r.MaxLevel, IsRequired: r.IsRequired, IsOpen: r.IsOpen, Note: r.Note,
		}
		if r.MemberID != nil {
			sm := &SlotMember{MemberID: *r.MemberID, Role: *r.MemberRole, PlaceholderLabel: r.PlaceholderLabel, JoinedAt: *r.JoinedAt}
			if r.CharacterID != nil {
				sm.Character = &MemberCharacter{
					ID: *r.CharacterID, PlayerCode: r.CharacterPlayerCode, Name: *r.CharacterName,
					JobClassID: *r.CharacterJobClassID, Level: *r.CharacterLevel,
				}
			}
			s.Member = sm
		}
		out[i] = s
	}
	return out
}

// Leader 是列表卡片上的隊長顯示資料。
type Leader struct {
	ID         uuid.UUID
	PlayerCode *string
	Name       string
	JobClassID int16
	Level      int16
}

// SlotSummary 是公會列表的席位條件與佔用狀態，不含佔用者的身分。
type SlotSummary struct {
	ID          uuid.UUID `json:"id"`
	SlotOrder   int16     `json:"slot_order"`
	JobClassIDs []int16   `json:"job_class_ids" doc:"可入席的職業，角色符合其中任一個即可；只比對職業 ID 完全相同，不依轉職線（例如只列主教時，祭司不符合）。空陣列代表不限職業。只在申請、加入或換到其他席位時檢查；隊長席位與隊長放入自己的角色不受此限。"`
	MinLevel    *int16    `json:"min_level" doc:"角色等級大於或等於這個值才能入席（含邊界）；null 代表不限下限。只在申請、加入或換到其他席位時檢查；隊長席位與隊長放入自己的角色不受此限。"`
	MaxLevel    *int16    `json:"max_level" doc:"角色等級小於或等於這個值才能入席（含邊界）；null 代表不限上限。只在申請、加入或換到其他席位時檢查；隊長席位與隊長放入自己的角色不受此限。"`
	IsRequired  bool      `json:"is_required"`
	IsOpen      bool      `json:"is_open"`
	Note        string    `json:"note"`
	Occupied    bool      `json:"occupied"`
}

// Vacancy 保留單一空位的全部可選職業，空陣列代表不限職業。只在申請、加入或換到其他席位時檢查；隊長席位與隊長放入自己的角色不受此限。
type Vacancy struct {
	SlotOrder   int16   `json:"slot_order"`
	JobClassIDs []int16 `json:"job_class_ids" doc:"可入席的職業，角色符合其中任一個即可；只比對職業 ID 完全相同，不依轉職線（例如只列主教時，祭司不符合）。空陣列代表不限職業。只在申請、加入或換到其他席位時檢查；隊長席位與隊長放入自己的角色不受此限。"`
	MinLevel    *int16  `json:"min_level" doc:"角色等級大於或等於這個值才能入席（含邊界）；null 代表不限下限。只在申請、加入或換到其他席位時檢查；隊長席位與隊長放入自己的角色不受此限。"`
	MaxLevel    *int16  `json:"max_level" doc:"角色等級小於或等於這個值才能入席（含邊界）；null 代表不限上限。只在申請、加入或換到其他席位時檢查；隊長席位與隊長放入自己的角色不受此限。"`
	IsRequired  bool    `json:"is_required"`
}

// PreviewMember 是未驗證密碼也能看到的角色資料。
type PreviewMember struct {
	SlotOrder  int16   `json:"slot_order"`
	PlayerCode *string `json:"player_code"`
	Name       string  `json:"name"`
	JobClassID int16   `json:"job_class_id"`
	Level      int16   `json:"level"`
	IsLeader   bool    `json:"is_leader"`
}

// PublicPreview 只列空位與在隊角色，兩者都略過手動佔位。
type PublicPreview struct {
	VacancyCount int             `json:"vacancy_count"`
	Vacancies    []Vacancy       `json:"vacancies"`
	Members      []PreviewMember `json:"members"`
}

// Summary 是列表中的一支隊伍。Channel 僅對公開列表可見的開放房顯示。
type Summary struct {
	ID               uuid.UUID
	Kind             domain.Kind
	Scope            domain.Scope
	GuildID          *uuid.UUID
	Timing           domain.Timing
	ScheduledAt      *time.Time
	Type             domain.Type
	TargetName       string
	Title            string
	Note             *string
	Channel          *string
	RequiresPassword bool
	RequiresApproval bool
	AllowUnlinked    bool
	Status           domain.Status
	ActiveUntil      time.Time
	Revision         int64
	CreatedAt        time.Time
	MemberCount      int
	SlotCount        int
	Leader           *Leader
	Slots            []SlotSummary
	Preview          *PublicPreview
}

// ListFilter 是列表的篩選條件，都是可選的。
type ListFilter struct {
	// Mine 與 GuildID 互斥，兩者都未指定時列出公開隊伍。
	Mine       bool
	GuildID    *uuid.UUID
	Status     *domain.Status
	Kind       *domain.Kind
	Type       *domain.Type
	NowOnly    bool    // 只列「現在」進行中的活動
	TargetName *string // 以顯示名稱比對
	JobClassID *int16  // 至少有一格空位接受這個職業
	Level      *int16  // 至少有一格空位接受這個等級
}

// ListCursor 是列表 keyset 分頁的游標：最後一筆的 (created_at, id)。
type ListCursor struct {
	CreatedAt time.Time `json:"created_at"`
	ID        uuid.UUID `json:"id"`
}

// Valid 讓分頁解析檢查游標欄位是否完整。
func (c ListCursor) Valid() bool { return !c.CreatedAt.IsZero() && c.ID != uuid.Nil }

// ListParties 依篩選回傳一頁隊伍。公開模式的 status 只接受 RECRUITING 與 ACTIVE。
func (m *Module) ListParties(ctx context.Context, p principal.Principal, f ListFilter, req page.Request[ListCursor]) (page.Page[Summary], error) {
	if err := m.validateFilter(ctx, f); err != nil {
		return page.Page[Summary]{}, err
	}
	if (f.Mine || f.GuildID != nil) && !p.HasSession() {
		return page.Page[Summary]{}, apperr.ErrSessionRequired
	}
	if f.GuildID != nil && !p.IsMember() {
		return page.Page[Summary]{}, ErrNotFound
	}
	now := m.clock.Now()
	var items []Summary
	var err error
	if f.Mine {
		items, err = queryParties(ctx, sqlcgen.New(m.pool), p, f, req, now)
	} else {
		// 分頁與席位讀取同一份快照，確保版本、人數、名單和公會資格一致。
		err = m.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
			q := sqlcgen.New(tx)
			if f.GuildID != nil {
				_, err := q.FindPartyGuildRole(ctx, sqlcgen.FindPartyGuildRoleParams{
					GuildID: *f.GuildID, AccountID: p.AccountID,
				})
				if db.IsNoRows(err) {
					return ErrNotFound
				}
				if err != nil {
					return err
				}
			}
			cards, err := queryParties(ctx, q, p, f, req, now)
			if err != nil {
				return err
			}
			if err := includeListSlots(ctx, q, f.GuildID, cards); err != nil {
				return err
			}
			items = cards
			return nil
		})
	}
	if err != nil {
		return page.Page[Summary]{}, fmt.Errorf("party.ListParties: 查詢列表失敗: %w", err)
	}
	return page.Build(items, req.Limit, func(s Summary) ListCursor { return ListCursor{CreatedAt: s.CreatedAt, ID: s.ID} })
}

// queryParties 將公開列表分開查詢，保留公開招募的部分索引。
func queryParties(ctx context.Context, q *sqlcgen.Queries, p principal.Principal, f ListFilter, req page.Request[ListCursor], now time.Time) ([]Summary, error) {
	limit := int32(req.Limit + 1) //nolint:gosec // limit 已由 page.NewRequest 限制在 1–100
	var afterAt *time.Time
	var afterID *uuid.UUID
	if req.After != nil {
		afterAt, afterID = &req.After.CreatedAt, &req.After.ID
	}
	if f.Mine || f.GuildID != nil {
		closedSince := now.Add(-closedRetention)
		rows, err := q.ListMemberParties(ctx, sqlcgen.ListMemberPartiesParams{
			AccountID: p.AccountID, GuildID: f.GuildID, ClosedSince: &closedSince,
			Status: ptrString(f.Status), Kind: ptrString(f.Kind), Type: ptrString(f.Type), TargetName: f.TargetName,
			NowOnly: f.NowOnly, Now: now, JobClassID: f.JobClassID, Level: f.Level,
			AfterCreatedAt: afterAt, AfterID: afterID, PageLimit: limit,
		})
		items := make([]Summary, len(rows))
		for i, r := range rows {
			items[i] = summaryFromRow(r)
		}
		return items, err
	}
	rows, err := q.ListPublicParties(ctx, sqlcgen.ListPublicPartiesParams{
		Status: ptrString(f.Status), Kind: ptrString(f.Kind), Type: ptrString(f.Type), TargetName: f.TargetName,
		NowOnly: f.NowOnly, Now: &now, JobClassID: f.JobClassID, Level: f.Level,
		AfterCreatedAt: afterAt, AfterID: afterID, PageLimit: limit,
	})
	out := make([]Summary, len(rows))
	for i, r := range rows {
		out[i] = summaryFromRow(sqlcgen.ListMemberPartiesRow(r))
	}
	return out, err
}

func includeListSlots(ctx context.Context, q *sqlcgen.Queries, guildID *uuid.UUID, cards []Summary) error {
	if len(cards) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, len(cards))
	byID := make(map[uuid.UUID]*Summary, len(cards))
	for i := range cards {
		ids[i] = cards[i].ID
		byID[ids[i]] = &cards[i]
	}
	if guildID == nil {
		return includePublicPreviews(ctx, q, ids, byID)
	}
	slots, err := q.ListGuildPartySlots(ctx, sqlcgen.ListGuildPartySlotsParams{GuildID: *guildID, PartyIds: ids})
	if err != nil {
		return err
	}
	for _, s := range slots {
		card := byID[s.PartyID]
		card.Note = &s.PartyNote
		card.Slots = append(card.Slots, SlotSummary{
			ID: s.ID, SlotOrder: s.SlotOrder, JobClassIDs: s.JobClassIds, MinLevel: s.MinLevel, MaxLevel: s.MaxLevel,
			IsRequired: s.IsRequired, IsOpen: s.IsOpen, Note: s.Note, Occupied: s.Occupied,
		})
	}
	return nil
}

func includePublicPreviews(ctx context.Context, q *sqlcgen.Queries, ids []uuid.UUID, byID map[uuid.UUID]*Summary) error {
	slots, err := q.ListPublicPartySlots(ctx, ids)
	if err != nil {
		return err
	}
	for _, card := range byID {
		card.Preview = &PublicPreview{Vacancies: []Vacancy{}, Members: []PreviewMember{}}
	}
	for _, s := range slots {
		preview := byID[s.PartyID].Preview
		switch {
		case !s.Occupied && s.IsOpen:
			preview.Vacancies = append(preview.Vacancies, Vacancy{
				SlotOrder: s.SlotOrder, JobClassIDs: s.JobClassIds, MinLevel: s.MinLevel, MaxLevel: s.MaxLevel, IsRequired: s.IsRequired,
			})
			preview.VacancyCount++
		case s.Occupied && s.CharacterName != nil:
			preview.Members = append(preview.Members, PreviewMember{
				SlotOrder: s.SlotOrder, PlayerCode: s.CharacterPlayerCode, Name: *s.CharacterName, JobClassID: *s.CharacterJobClassID, Level: *s.CharacterLevel, IsLeader: s.IsLeader,
			})
		}
	}
	return nil
}

// validateFilter 檢查篩選值，所有不合法的欄位一起回報；status 在公開模式只接受招募中與已滿員，
// job_class_id 必須是 catalog 中存在的職業。
func (m *Module) validateFilter(ctx context.Context, f ListFilter) error {
	var fields []apperr.FieldError
	bad := func(field, msg string) {
		fields = append(fields, apperr.FieldError{Field: field, Code: apperr.CodeRequestValidationFailed, Message: msg})
	}
	if f.Mine && f.GuildID != nil {
		bad("guild_id", "不能與 mine=true 同時使用")
	}
	if f.Status != nil {
		allowed := *f.Status == domain.StatusRecruiting || *f.Status == domain.StatusActive
		switch {
		case f.Mine && !f.Status.Valid():
			bad("status", "隊伍狀態不正確")
		case f.GuildID != nil && !allowed && *f.Status != domain.StatusClosed:
			bad("status", "公會列表狀態只能是 RECRUITING、ACTIVE 或 CLOSED")
		case !f.Mine && f.GuildID == nil && !allowed:
			bad("status", "狀態只能是 RECRUITING 或 ACTIVE")
		}
	}
	if f.Kind != nil && !f.Kind.Valid() {
		bad("kind", "種類必須是 STANDARD 或 QUICK")
	}
	if f.Type != nil && !f.Type.Valid() {
		bad("type", "類型必須是 BOSS、GROUP 或 TRAINING")
	}
	if f.TargetName != nil && (!utf8.ValidString(*f.TargetName) || strings.ContainsRune(*f.TargetName, 0)) {
		bad("target", "目標名稱含有無效字元")
	} else if f.TargetName != nil && utf8.RuneCountInString(*f.TargetName) > domain.MaxCustomName {
		// 清單目標、地圖與自訂目標的名稱都不超過這個長度，再長也不可能比對到。
		bad("target", fmt.Sprintf("目標名稱最多 %d 字", domain.MaxCustomName))
	}
	if f.Level != nil && !level.Valid(int(*f.Level)) {
		bad("level", "等級必須在 1–200")
	}
	if f.JobClassID != nil && *f.JobClassID < 0 {
		bad("job_class_id", "職業不正確")
	} else if f.JobClassID != nil {
		known, err := m.loadJobClasses(ctx)
		if err != nil {
			return err
		}
		if !known[*f.JobClassID] {
			bad("job_class_id", fmt.Sprintf("找不到職業 %d", *f.JobClassID))
		}
	}
	if len(fields) > 0 {
		return apperr.ErrValidation.WithFields(fields...)
	}
	return nil
}

// ptrAs 把資料庫讀出的可空字串轉成具名的列舉型別。
func ptrAs[T ~string](v *string) *T {
	if v == nil {
		return nil
	}
	t := T(*v)
	return &t
}

func ptrString[T ~string](v *T) *string {
	if v == nil {
		return nil
	}
	s := string(*v)
	return &s
}

func summaryFromRow(r sqlcgen.ListMemberPartiesRow) Summary {
	s := Summary{
		ID: r.ID, Kind: domain.Kind(r.Kind), Scope: domain.Scope(r.Scope), GuildID: r.GuildID, Timing: domain.Timing(r.Timing),
		ScheduledAt: r.ScheduledAt, Type: domain.Type(r.Type), TargetName: r.TargetName, Title: r.Title,
		RequiresPassword: r.RequiresPassword, RequiresApproval: r.RequiresApproval, AllowUnlinked: r.AllowUnlinked,
		Status: domain.Status(r.Status), ActiveUntil: r.ActiveUntil, Revision: r.Revision, CreatedAt: r.CreatedAt,
		MemberCount: int(r.MemberCount), SlotCount: int(r.SlotCount),
	}
	policy := domain.Policy{Kind: domain.Kind(r.Kind), Scope: domain.Scope(r.Scope), Timing: domain.Timing(r.Timing)}
	if policy.PublicChannelVisible(s.Status, r.RequiresPassword, r.RequiresApproval) {
		s.Channel = r.Channel
	}
	if r.LeaderID != nil {
		s.Leader = &Leader{ID: *r.LeaderID, PlayerCode: r.LeaderPlayerCode, Name: *r.LeaderName, JobClassID: *r.LeaderJobClassID, Level: *r.LeaderLevel}
	}
	return s
}
