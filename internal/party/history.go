// 用途：依首次加入時間列出帳號的參與歷史，包含仍在隊中及離隊未滿七天的隊伍。

package party

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// historyWindow 是參與歷史的顯示期間，自本人離隊起算。
const historyWindow = 7 * 24 * time.Hour

// HistoryCursor 是參與歷史上一頁最後一支隊伍的排序鍵。
type HistoryCursor struct {
	JoinedAt time.Time `json:"joined_at"`
	PartyID  uuid.UUID `json:"party_id"`
}

// Valid 檢查參與歷史游標的兩個排序欄位。
func (c HistoryCursor) Valid() bool { return !c.JoinedAt.IsZero() && c.PartyID != uuid.Nil }

// HistoryStatus 是本人與隊伍目前的關係，同隊有多個角色時取最晚離開的角色。
type HistoryStatus string

const (
	HistoryJoined HistoryStatus = "JOINED"
	HistoryClosed HistoryStatus = "CLOSED" // 留到關團
	HistoryLeft   HistoryStatus = "LEFT"   // 關團前已離隊，之後關團也不改變
)

// HistoryItem 合併同隊的所有角色，離隊後只固定人數，隊名與類型取最新值。
type HistoryItem struct {
	PartyID     uuid.UUID         `json:"party_id"`
	Title       string            `json:"title"`
	Kind        domain.Kind       `json:"kind"`
	Type        domain.Type       `json:"type"`
	JoinedAt    time.Time         `json:"joined_at"`
	Role        domain.MemberRole `json:"role"`
	Status      HistoryStatus     `json:"status"`
	MemberCount int               `json:"member_count"`
}

// HistoryList 的總數涵蓋顯示期間內的所有隊伍，不受游標影響。
type HistoryList struct {
	page.Page[HistoryItem]
	Total int64 `json:"total"`
}

// ListPartyHistory 依呼叫者帳號查詢所有角色的參與歷史，包含已停用角色。
func (m *Module) ListPartyHistory(ctx context.Context, p principal.Principal, req page.Request[HistoryCursor]) (HistoryList, error) {
	if !p.HasSession() {
		return HistoryList{}, apperr.ErrSessionRequired
	}
	params := sqlcgen.ListPartyHistoryParams{
		AccountID: p.AccountID, Cutoff: m.clock.Now().Add(-historyWindow),
		PageLimit: int32(req.Limit + 1), //nolint:gosec // page.NewRequest 已限制每頁 1–100 筆
	}
	if req.After != nil {
		params.AfterJoinedAt, params.AfterPartyID = &req.After.JoinedAt, &req.After.PartyID
	}
	rows, err := sqlcgen.New(m.pool).ListPartyHistory(ctx, params)
	if err != nil {
		return HistoryList{}, fmt.Errorf("party.ListPartyHistory: 查詢參與歷史失敗: %w", err)
	}
	var total int64
	items := make([]HistoryItem, 0, len(rows))
	for _, row := range rows {
		total = row.Total
		if row.PartyID == nil { // 空頁只有總數。
			continue
		}
		items = append(items, HistoryItem{
			PartyID: *row.PartyID, Title: *row.Title, Kind: domain.Kind(*row.Kind), Type: domain.Type(*row.Type),
			JoinedAt: row.JoinedAt.UTC(), Role: domain.MemberRole(*row.Role),
			Status: HistoryStatus(*row.Status), MemberCount: int(row.MemberCount),
		})
	}
	result, err := page.Build(items, req.Limit, func(item HistoryItem) HistoryCursor {
		return HistoryCursor{JoinedAt: item.JoinedAt, PartyID: item.PartyID}
	})
	if err != nil {
		return HistoryList{}, err
	}
	return HistoryList{Page: result, Total: total}, nil
}
