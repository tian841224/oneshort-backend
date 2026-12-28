// 用途：申請與接受的純規則：席位是否接受某個角色、從空席位挑最合適的一格、占用變動後的隊伍狀態。

package domain

import (
	"slices"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/jobclass"
	"github.com/tian841224/oneshort-backend/internal/kernel/level"
)

// AutoCancelReason 是申請由系統取消的原因；申請人自己取消不在其中。
type AutoCancelReason string

const (
	CancelAcceptedElsewhere AutoCancelReason = "ACCEPTED_ELSEWHERE"
	CancelNoCompatibleSlot  AutoCancelReason = "NO_COMPATIBLE_SLOT"
	CancelRemovedByEdit     AutoCancelReason = "REMOVED_BY_EDIT"
	CancelSettingsChanged   AutoCancelReason = "SETTINGS_CHANGED"
	CancelPartyClosed       AutoCancelReason = "PARTY_CLOSED"
	CancelGuildLeft         AutoCancelReason = "GUILD_LEFT"
)

// Candidate 是申請人角色在比對席位時用到的資料（讀取當下的最新值）。
type Candidate struct {
	JobClassID int16
	Level      int16
}

// SlotOpening 是一個開放招募且空著的席位與它的加入條件。
type SlotOpening struct {
	ID          uuid.UUID
	Order       int16
	JobClassIDs []int16
	MinLevel    *int16
	MaxLevel    *int16
}

// Accepts 回報這個席位的職業與等級條件是否都符合 c；沒設的條件不限制。
func (s SlotOpening) Accepts(c Candidate) bool {
	if !jobclass.Matches(s.JobClassIDs, c.JobClassID) {
		return false
	}
	return c.Level >= s.minLevel() && c.Level <= s.maxLevel()
}

func (s SlotOpening) minLevel() int16 {
	if s.MinLevel == nil {
		return level.Min
	}
	return *s.MinLevel
}

func (s SlotOpening) maxLevel() int16 {
	if s.MaxLevel == nil {
		return level.Max
	}
	return *s.MaxLevel
}

// BestSlot 從開放空席位中挑出最適合 c 的一格；沒有任何符合條件的席位時回報 false。
// 優先順序：有明確職業要求者、等級區間較窄者、席位順序較前者。
func BestSlot(openings []SlotOpening, c Candidate) (SlotOpening, bool) {
	fits := make([]SlotOpening, 0, len(openings))
	for _, o := range openings {
		if o.Accepts(c) {
			fits = append(fits, o)
		}
	}
	if len(fits) == 0 {
		return SlotOpening{}, false
	}
	return slices.MinFunc(fits, compareOpenings), true
}

// compareOpenings 回傳 a 比 b 更適合時為負數。
func compareOpenings(a, b SlotOpening) int {
	switch {
	case (len(a.JobClassIDs) > 0) != (len(b.JobClassIDs) > 0):
		return boolRank(len(a.JobClassIDs) > 0, len(b.JobClassIDs) > 0)
	case a.maxLevel()-a.minLevel() != b.maxLevel()-b.minLevel():
		return int(a.maxLevel()-a.minLevel()) - int(b.maxLevel()-b.minLevel())
	default:
		return int(a.Order) - int(b.Order)
	}
}

// boolRank 讓 true 排在 false 前面。
func boolRank(a, b bool) int {
	if a == b {
		return 0
	}
	if a {
		return -1
	}
	return 1
}

// ReviewAction 是隊長對待審申請的決定。
type ReviewAction string

// 審核動作。
const (
	ReviewAccept ReviewAction = "accept"
	ReviewReject ReviewAction = "reject"
)

// ParseReviewAction 轉換審核動作。
func ParseReviewAction(raw string) (ReviewAction, error) {
	if a := ReviewAction(raw); a == ReviewAccept || a == ReviewReject {
		return a, nil
	}
	return "", invalidEnum("action", "動作必須是 accept 或 reject")
}
