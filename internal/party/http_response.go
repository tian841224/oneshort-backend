// 用途：party 回應的 JSON 結構與轉換。回應欄位在這裡獨立定義，只輸出前端需要的欄位（不輸出密文、內部旗標）。

package party

import (
	"time"

	"github.com/google/uuid"
)

type targetResponse struct {
	RaidTargetID *uuid.UUID `json:"raid_target_id"`
	MapID        *int32     `json:"map_id"`
	CustomName   *string    `json:"custom_name"`
	Name         string     `json:"name"`
}

type memberCharacterResponse struct {
	ID         uuid.UUID `json:"id"`
	Code       *string   `json:"code"`
	Name       string    `json:"name"`
	JobClassID int16     `json:"job_class_id"`
	Level      int16     `json:"level"`
}

type slotMemberResponse struct {
	MemberID         uuid.UUID                `json:"member_id"`
	Role             string                   `json:"role"`
	Character        *memberCharacterResponse `json:"character"`
	PlaceholderLabel *string                  `json:"placeholder_label"`
	JoinedAt         time.Time                `json:"joined_at"`
}

type slotResponse struct {
	ID          uuid.UUID           `json:"id"`
	SlotOrder   int16               `json:"slot_order"`
	JobClassIDs []int16             `json:"job_class_ids"`
	MinLevel    *int16              `json:"min_level"`
	MaxLevel    *int16              `json:"max_level"`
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
	ID                uuid.UUID      `json:"id"`
	Kind              string         `json:"kind"`
	Scope             string         `json:"scope"`
	GuildID           *uuid.UUID     `json:"guild_id,omitempty"`
	Timing            string         `json:"timing"`
	ScheduledAt       *time.Time     `json:"scheduled_at"`
	Type              string         `json:"type"`
	Target            targetResponse `json:"target"`
	Title             string         `json:"title"`
	Note              string         `json:"note"`
	Channel           *string        `json:"channel"`
	RequiresPassword  bool           `json:"requires_password"`
	Password          *string        `json:"password"`
	RequiresApproval  bool           `json:"requires_approval"`
	AllowUnlinked     bool           `json:"allow_unlinked"`
	ShowChannelOnCard bool           `json:"show_channel_on_card"`
	Status            string         `json:"status"`
	HiddenReason      *string        `json:"hidden_reason"`
	ActiveUntil       time.Time      `json:"active_until"`
	CloseReason       *string        `json:"close_reason"`
	ClosedAt          *time.Time     `json:"closed_at"`
	Revision          int64          `json:"revision"`
	CreatedAt         time.Time      `json:"created_at"`
	UpdatedAt         time.Time      `json:"updated_at"`
	Slots             []slotResponse `json:"slots"`
	Viewer            viewerResponse `json:"viewer"`
}

func toSlotResponse(s Slot) slotResponse {
	sr := slotResponse{
		ID: s.ID, SlotOrder: s.SlotOrder, JobClassIDs: s.JobClassIDs, MinLevel: s.MinLevel, MaxLevel: s.MaxLevel,
		IsRequired: s.IsRequired, IsOpen: s.IsOpen, Note: s.Note,
	}
	if s.Member != nil {
		mr := &slotMemberResponse{MemberID: s.Member.MemberID, Role: s.Member.Role, PlaceholderLabel: s.Member.PlaceholderLabel, JoinedAt: s.Member.JoinedAt}
		if c := s.Member.Character; c != nil {
			mr.Character = &memberCharacterResponse{ID: c.ID, Code: c.Code, Name: c.Name, JobClassID: c.JobClassID, Level: c.Level}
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
		ID: d.ID, Kind: string(d.Kind), Scope: string(d.Scope), GuildID: d.GuildID, Timing: string(d.Timing), ScheduledAt: d.ScheduledAt,
		Type:   string(d.Type),
		Target: targetResponse{RaidTargetID: d.Target.RaidTargetID, MapID: d.Target.MapID, CustomName: d.Target.CustomName, Name: d.Target.Name},
		Title:  d.Title, Note: d.Note, Channel: d.Channel, RequiresPassword: d.RequiresPassword, Password: d.Password,
		RequiresApproval: d.RequiresApproval, AllowUnlinked: d.AllowUnlinked, ShowChannelOnCard: d.ShowChannelOnCard,
		Status: string(d.Status), HiddenReason: d.HiddenReason, ActiveUntil: d.ActiveUntil,
		CloseReason: d.CloseReason, ClosedAt: d.ClosedAt, Revision: d.Revision, CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt,
		Slots:  slots,
		Viewer: viewerResponse{IsMember: d.Viewer.IsMember, IsManager: d.Viewer.IsManager, IsVisitor: d.Viewer.IsVisitor, HasPendingApplication: d.Viewer.HasPendingApplication},
	}
}

type leaderResponse struct {
	ID         uuid.UUID `json:"id"`
	Name       string    `json:"name"`
	JobClassID int16     `json:"job_class_id"`
	Level      int16     `json:"level"`
}

type summaryResponse struct {
	ID               uuid.UUID       `json:"id"`
	Kind             string          `json:"kind"`
	Scope            string          `json:"scope"`
	GuildID          *uuid.UUID      `json:"guild_id,omitempty"`
	Timing           string          `json:"timing"`
	ScheduledAt      *time.Time      `json:"scheduled_at"`
	Type             string          `json:"type"`
	TargetName       string          `json:"target_name"`
	Title            string          `json:"title"`
	Note             *string         `json:"note,omitempty"`
	Channel          *string         `json:"channel"`
	RequiresPassword bool            `json:"requires_password"`
	RequiresApproval bool            `json:"requires_approval"`
	AllowUnlinked    bool            `json:"allow_unlinked"`
	Status           string          `json:"status"`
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
		ID: s.ID, Kind: string(s.Kind), Scope: string(s.Scope), GuildID: s.GuildID, Timing: string(s.Timing), ScheduledAt: s.ScheduledAt,
		Type: string(s.Type), TargetName: s.TargetName, Title: s.Title, Note: s.Note, Channel: s.Channel,
		RequiresPassword: s.RequiresPassword, RequiresApproval: s.RequiresApproval, AllowUnlinked: s.AllowUnlinked,
		Status: string(s.Status), ActiveUntil: s.ActiveUntil, Revision: s.Revision, CreatedAt: s.CreatedAt,
		MemberCount: s.MemberCount, SlotCount: s.SlotCount, Slots: s.Slots, Preview: s.Preview,
	}
	if s.Leader != nil {
		r.Leader = &leaderResponse{ID: s.Leader.ID, Name: s.Leader.Name, JobClassID: s.Leader.JobClassID, Level: s.Leader.Level}
	}
	return r
}
