// 用途：套用隊伍部分更新，沿用建立時的欄位限制，並判斷設定轉換的影響。
package domain

import (
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
)

// SettingsPatch 僅列出隊長能個別修改的欄位。
type SettingsPatch struct {
	Type             opt.Optional[Type]
	TargetRaidID     opt.Optional[uuid.UUID]
	TargetMapID      opt.Optional[int32]
	TargetCustomName opt.Optional[string]
	Title            opt.Optional[string]
	Note             opt.Optional[string]
	Channel          opt.Optional[string]
	ScheduledAt      opt.Optional[time.Time]
	ActiveUntil      opt.Optional[time.Time]
	RequiresPassword opt.Optional[bool]
	Password         opt.Optional[string]
	RequiresApproval opt.Optional[bool]
	AllowUnlinked    opt.Optional[bool]
	Hidden           opt.Optional[bool]
}

// Apply 產生完整設定，驗證失敗時保留原有快照。
func (p SettingsPatch) Apply(s Snapshot, now time.Time) (Snapshot, error) {
	if p == (SettingsPatch{}) {
		return Snapshot{}, ErrInvalid
	}
	v := validator{}
	if p.Hidden.IsNull() {
		v.add("hidden", "欄位不可清空")
	}
	patchRequired(&v, "type", p.Type, &s.Type)
	patchRequired(&v, "title", p.Title, &s.Title)
	patchRequired(&v, "requires_password", p.RequiresPassword, &s.RequiresPassword)
	patchRequired(&v, "requires_approval", p.RequiresApproval, &s.RequiresApproval)
	patchRequired(&v, "allow_unlinked", p.AllowUnlinked, &s.AllowUnlinked)
	if p.Note.IsSet() {
		s.Note, _ = p.Note.Value()
	}
	s.Channel = p.Channel.Apply(s.Channel)
	s.TargetRaidID = p.TargetRaidID.Apply(s.TargetRaidID)
	s.TargetMapID = p.TargetMapID.Apply(s.TargetMapID)
	s.TargetCustomName = p.TargetCustomName.Apply(s.TargetCustomName)
	s.Title = v.description(NewInput{Title: s.Title, Note: s.Note, Channel: s.Channel, Type: s.Type, TargetRaidID: s.TargetRaidID, TargetMapID: s.TargetMapID, TargetCustomName: s.TargetCustomName})
	s.TargetCustomName = trimmedPtr(s.TargetCustomName)
	policy := Policy{Kind: s.Kind, Scope: s.Scope, Timing: s.Timing}
	if p.Password.IsSet() || !s.RequiresPassword {
		s.Password, _ = p.Password.Value()
	}
	v.password(NewInput{RequiresPassword: s.RequiresPassword, Password: s.Password, RequiresApproval: s.RequiresApproval})
	if p.ScheduledAt.IsSet() {
		at, _ := p.ScheduledAt.Value()
		switch {
		case p.StartsNow(now):
			if !policy.Exclusive() {
				s.Timing, s.ScheduledAt, s.ActiveUntil = TimingImmediate, nil, now.Add(activeWindow)
			}
		case policy.Exclusive() || at.Before(now):
			v.add("scheduled_at", "即時隊伍不能改成預約，預約時間也不能早於現在")
		default:
			if s.ScheduledAt == nil || !at.Equal(*s.ScheduledAt) {
				s.ActiveUntil = at.Add(activeWindow)
			}
			s.ScheduledAt = &at
		}
	}
	patchRequired(&v, "active_until", p.ActiveUntil, &s.ActiveUntil)
	if p.ActiveUntil.IsSet() && s.ScheduledAt != nil && !s.ActiveUntil.After(*s.ScheduledAt) {
		v.add("active_until", "結束時間必須晚於預約開始時間")
	}
	if err := v.err(); err != nil {
		return Snapshot{}, err
	}
	if err := s.validateTimes(); err != nil {
		return Snapshot{}, err
	}
	return s, nil
}

func patchRequired[T any](v *validator, field string, patch opt.Optional[T], dst *T) {
	if patch.IsNull() {
		v.add(field, "欄位不可清空")
	}
	if value, ok := patch.Value(); ok {
		*dst = value
	}
}

// startNowWindow 是把預約時間視為「現在」的容許範圍：客戶端送出的現在時間抵達伺服器時已稍微過去。
const startNowWindow = time.Minute

// StartsNow 判斷本次修改是否把預約改成立即開始：清空預約時間，或指定的時間落在 [now-1 分鐘, now]。
func (p SettingsPatch) StartsNow(now time.Time) bool {
	at, ok := p.ScheduledAt.Value()
	return p.ScheduledAt.IsNull() || (ok && !at.Before(now.Add(-startNowWindow)) && !at.After(now))
}

// PendingRule 表示修改設定後必須取消的申請範圍。
type PendingRule int

const (
	KeepPending PendingRule = iota
	CancelUnlinked
	CancelAllPending
)

// PendingAfterSettings 不溯及既有成員。
func PendingAfterSettings(before, after Snapshot) PendingRule {
	switch {
	case after.RequiresPassword && before.Password != after.Password, before.RequiresApproval && !after.RequiresApproval:
		return CancelAllPending
	case before.AllowUnlinked && !after.AllowUnlinked:
		return CancelUnlinked
	default:
		return KeepPending
	}
}
