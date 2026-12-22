// 用途：party 回應的 JSON 結構與轉換。回應欄位在這裡獨立定義，只輸出前端需要的欄位（不輸出密文、內部旗標）。

package party

import (
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
)

type targetResponse struct {
	RaidTargetID *uuid.UUID `json:"raid_target_id"`
	MapID        *int32     `json:"map_id"`
	CustomName   *string    `json:"custom_name"`
	Name         string     `json:"name"`
}

type memberCharacterResponse struct {
	ID         uuid.UUID `json:"id"`
	PlayerCode *string   `json:"player_code"`
	Name       string    `json:"name"`
	JobClassID int16     `json:"job_class_id"`
	Level      int16     `json:"level"`
}

type slotMemberResponse struct {
	MemberID         uuid.UUID                `json:"member_id"`
	Role             domain.MemberRole        `json:"role"`
	Character        *memberCharacterResponse `json:"character"`
	PlaceholderLabel *string                  `json:"placeholder_label"`
	JoinedAt         time.Time                `json:"joined_at"`
}

type slotResponse struct {
	ID          uuid.UUID           `json:"id"`
	SlotOrder   int16               `json:"slot_order"`
	JobClassIDs []int16             `json:"job_class_ids" doc:"可入席的職業，角色符合其中任一個即可；只比對職業 ID 完全相同，不依轉職線（例如只列主教時，祭司不符合）。空陣列代表不限職業。只在申請、加入或換到其他席位時檢查；隊長席位與隊長放入自己的角色不受此限。"`
	MinLevel    *int16              `json:"min_level" doc:"角色等級大於或等於這個值才能入席（含邊界）；null 代表不限下限。只在申請、加入或換到其他席位時檢查；隊長席位與隊長放入自己的角色不受此限。"`
	MaxLevel    *int16              `json:"max_level" doc:"角色等級小於或等於這個值才能入席（含邊界）；null 代表不限上限。只在申請、加入或換到其他席位時檢查；隊長席位與隊長放入自己的角色不受此限。"`
	IsRequired  bool                `json:"is_required"`
	IsOpen      bool                `json:"is_open"`
	Note        string              `json:"note"`
	Member      *slotMemberResponse `json:"member"`
}

type viewerResponse struct {
	IsMember              bool `json:"is_member"`
	IsManager             bool `json:"is_manager"`
	IsVisitor             bool `json:"is_visitor"`
	HasPendingApplication bool `json:"has_pending_application"`
}

type detailResponse struct {
	ID               uuid.UUID            `json:"id"`
	Kind             domain.Kind          `json:"kind"`
	Scope            domain.Scope         `json:"scope"`
	GuildID          *uuid.UUID           `json:"guild_id,omitempty"`
	Timing           domain.Timing        `json:"timing"`
	ScheduledAt      *time.Time           `json:"scheduled_at"`
	Type             domain.Type          `json:"type"`
	Target           targetResponse       `json:"target"`
	Title            string               `json:"title"`
	Note             string               `json:"note"`
	Channel          *string              `json:"channel" contract:"pattern=^[0-9]{1,4}$"`
	RequiresPassword bool                 `json:"requires_password"`
	Password         *string              `json:"password"`
	RequiresApproval bool                 `json:"requires_approval"`
	AllowUnlinked    bool                 `json:"allow_unlinked"`
	Status           domain.Status        `json:"status"`
	HiddenReason     *domain.HiddenReason `json:"hidden_reason"`
	ActiveUntil      time.Time            `json:"active_until"`
	CloseReason      *domain.CloseReason  `json:"close_reason"`
	ClosedAt         *time.Time           `json:"closed_at"`
	Revision         int64                `json:"revision"`
	CreatedAt        time.Time            `json:"created_at"`
	UpdatedAt        time.Time            `json:"updated_at"`
	Slots            []slotResponse       `json:"slots"`
	Viewer           viewerResponse       `json:"viewer"`
}

func toSlotResponse(s Slot) slotResponse {
	sr := slotResponse{
		ID: s.ID, SlotOrder: s.SlotOrder, JobClassIDs: s.JobClassIDs, MinLevel: s.MinLevel, MaxLevel: s.MaxLevel,
		IsRequired: s.IsRequired, IsOpen: s.IsOpen, Note: s.Note,
	}
	if s.Member != nil {
		mr := &slotMemberResponse{MemberID: s.Member.MemberID, Role: domain.MemberRole(s.Member.Role), PlaceholderLabel: s.Member.PlaceholderLabel, JoinedAt: s.Member.JoinedAt}
		if c := s.Member.Character; c != nil {
			mr.Character = &memberCharacterResponse{ID: c.ID, PlayerCode: c.PlayerCode, Name: c.Name, JobClassID: c.JobClassID, Level: c.Level}
		}
		sr.Member = mr
	}
	return sr
}

func toDetailResponse(d Detail) detailResponse {
	slots := make([]slotResponse, len(d.Slots))
	for i, s := range d.Slots {
		slots[i] = toSlotResponse(s)
	}
	return detailResponse{
		ID: d.ID, Kind: d.Kind, Scope: d.Scope, GuildID: d.GuildID, Timing: d.Timing, ScheduledAt: d.ScheduledAt,
		Type:   d.Type,
		Target: targetResponse{RaidTargetID: d.Target.RaidTargetID, MapID: d.Target.MapID, CustomName: d.Target.CustomName, Name: d.Target.Name},
		Title:  d.Title, Note: d.Note, Channel: d.Channel, RequiresPassword: d.RequiresPassword, Password: d.Password,
		RequiresApproval: d.RequiresApproval, AllowUnlinked: d.AllowUnlinked,
		Status: d.Status, HiddenReason: ptrAs[domain.HiddenReason](d.HiddenReason), ActiveUntil: d.ActiveUntil,
		CloseReason: ptrAs[domain.CloseReason](d.CloseReason), ClosedAt: d.ClosedAt, Revision: d.Revision, CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt,
		Slots:  slots,
		Viewer: viewerResponse{IsMember: d.Viewer.IsMember, IsManager: d.Viewer.IsManager, IsVisitor: d.Viewer.IsVisitor, HasPendingApplication: d.Viewer.HasPendingApplication},
	}
}

type leaderResponse struct {
	ID         uuid.UUID `json:"id"`
	PlayerCode *string   `json:"player_code"`
	Name       string    `json:"name"`
	JobClassID int16     `json:"job_class_id"`
	Level      int16     `json:"level"`
}

type summaryResponse struct {
	ID               uuid.UUID       `json:"id"`
	Kind             domain.Kind     `json:"kind"`
	Scope            domain.Scope    `json:"scope"`
	GuildID          *uuid.UUID      `json:"guild_id,omitempty"`
	Timing           domain.Timing   `json:"timing"`
	ScheduledAt      *time.Time      `json:"scheduled_at"`
	Type             domain.Type     `json:"type"`
	TargetName       string          `json:"target_name"`
	Title            string          `json:"title"`
	Note             *string         `json:"note,omitempty"`
	Channel          *string         `json:"channel" contract:"pattern=^[0-9]{1,4}$"`
	RequiresPassword bool            `json:"requires_password"`
	RequiresApproval bool            `json:"requires_approval"`
	AllowUnlinked    bool            `json:"allow_unlinked"`
	Status           domain.Status   `json:"status"`
	ActiveUntil      time.Time       `json:"active_until"`
	Revision         int64           `json:"revision"`
	CreatedAt        time.Time       `json:"created_at"`
	MemberCount      int             `json:"member_count"`
	SlotCount        int             `json:"slot_count"`
	Leader           *leaderResponse `json:"leader"`
	Slots            []SlotSummary   `json:"slots,omitempty"`
	Preview          *PublicPreview  `json:"preview,omitempty"`
}

func toSummaryResponse(s Summary) summaryResponse {
	r := summaryResponse{
		ID: s.ID, Kind: s.Kind, Scope: s.Scope, GuildID: s.GuildID, Timing: s.Timing, ScheduledAt: s.ScheduledAt,
		Type: s.Type, TargetName: s.TargetName, Title: s.Title, Note: s.Note, Channel: s.Channel,
		RequiresPassword: s.RequiresPassword, RequiresApproval: s.RequiresApproval, AllowUnlinked: s.AllowUnlinked,
		Status: s.Status, ActiveUntil: s.ActiveUntil, Revision: s.Revision, CreatedAt: s.CreatedAt,
		MemberCount: s.MemberCount, SlotCount: s.SlotCount, Slots: s.Slots, Preview: s.Preview,
	}
	if s.Leader != nil {
		r.Leader = &leaderResponse{ID: s.Leader.ID, PlayerCode: s.Leader.PlayerCode, Name: s.Leader.Name, JobClassID: s.Leader.JobClassID, Level: s.Leader.Level}
	}
	return r
}
