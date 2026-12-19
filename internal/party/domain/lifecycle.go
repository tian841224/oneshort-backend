// 用途：依操作、目前隱藏原因和最近活動，判斷隊伍的可見狀態與閒置階段。

package domain

import "time"

// Visibility 是活動後的隊伍狀態。一般活動只會保留隊長指定的手動隱藏。
type Visibility struct {
	Status       Status
	HiddenReason *string
}

// AfterActivity 的 hidden 只由隊長修改設定時指定。其餘活動會解除閒置隱藏。
func AfterActivity(current Status, reason *string, hidden *bool, slots, occupied int) (Visibility, error) {
	if current == StatusClosed || (hidden != nil && *hidden == (current == StatusHidden)) {
		return Visibility{}, ErrVisibilityConflict
	}
	manual := current == StatusHidden && reason != nil && HiddenReason(*reason) == HiddenManual
	if hidden != nil {
		manual = *hidden
	}
	if manual {
		why := string(HiddenManual)
		return Visibility{Status: StatusHidden, HiddenReason: &why}, nil
	}
	return Visibility{Status: statusFor(slots, occupied)}, nil
}

const (
	IdleWarningAfter = time.Hour
	IdleFinalAfter   = 115 * time.Minute
	IdleGrace        = 5 * time.Minute
)

// HiddenReason 是隱藏中的隊伍為何不公開：隊伍管理者手動隱藏，或系統因閒置隱藏。
type HiddenReason string

const (
	HiddenManual HiddenReason = "MANUAL"
	HiddenIdle   HiddenReason = "IDLE"
)

// IdleStage 是閒置隱藏後已送出的提醒階段。
type IdleStage string

const (
	StageWarned      IdleStage = "WARNED"
	StageFinalWarned IdleStage = "FINAL_WARNED"
)

// IdleAction 是本次掃描要在隊伍交易內完成的操作。
type IdleAction uint8

const (
	IdleKeep IdleAction = iota
	IdleRecordChat
	IdleRestore
	IdleWarn
	IdleWarnFinal
	IdleClose
)

// IdleState 只用於公開中或因閒置隱藏的隊伍。
// 在最後提醒之後，任何會修改 updated_at 的活動也會結束這個提醒階段。
type IdleState struct {
	Activity    time.Time
	ScheduledAt *time.Time
	UpdatedAt   time.Time
	Stage       IdleStage
}

// Next 回傳此刻應採取的動作與實際最後活動時間，預約開始時間只調整計時起點。
func (s IdleState) Next(now time.Time, chat *time.Time) (IdleAction, time.Time) {
	recent := IdleKeep
	if chat != nil && chat.After(s.Activity) {
		recent = IdleRecordChat
		if s.Stage != "" {
			recent = IdleRestore
		}
		s.Stage = ""
		s.Activity = *chat
	}
	start := s.Activity
	if s.ScheduledAt != nil && s.ScheduledAt.After(start) {
		start = *s.ScheduledAt
	}
	elapsed := now.Sub(start)
	switch {
	case s.Stage == StageFinalWarned:
		if elapsed >= IdleFinalAfter+IdleGrace && now.Sub(s.UpdatedAt) >= IdleGrace {
			return IdleClose, s.Activity
		}
	case elapsed >= IdleFinalAfter:
		return IdleWarnFinal, s.Activity
	case elapsed >= IdleWarningAfter && s.Stage == "":
		return IdleWarn, s.Activity
	}
	return recent, s.Activity
}
