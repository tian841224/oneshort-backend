// 用途：查詢管理端封禁歷史，同時取得當下的有效狀態與建立、解除紀錄。

package identity

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
)

// BanStatus 是查詢當下的封禁狀態。
type BanStatus string

const (
	BanActive  BanStatus = "ACTIVE"
	BanExpired BanStatus = "EXPIRED"
	BanLifted  BanStatus = "LIFTED"
)

// Valid 回報是否為可查詢的狀態。
func (s BanStatus) Valid() bool {
	return s == BanActive || s == BanExpired || s == BanLifted
}

// ParseBanStatus 將查詢參數解析為封禁狀態。
func ParseBanStatus(raw string) (BanStatus, error) {
	s := BanStatus(raw)
	if !s.Valid() {
		return "", ErrBanInvalid
	}
	return s, nil
}

// Ban 是一輪封禁紀錄，管理員帳號移除後保留其操作時間。
type Ban struct {
	ID          uuid.UUID  `json:"id"`
	DiscordID   string     `json:"discord_id"`
	Reason      *string    `json:"reason"`
	BannedBy    *uuid.UUID `json:"banned_by"`
	BannedUntil *time.Time `json:"banned_until"`
	CreatedAt   time.Time  `json:"created_at"`
	LiftedAt    *time.Time `json:"lifted_at"`
	LiftedBy    *uuid.UUID `json:"lifted_by"`
	Status      BanStatus  `json:"status"`
}

// BanFilter 支援精確查詢 Discord 身分或篩選封禁狀態。
type BanFilter struct {
	DiscordID *string
	Status    *BanStatus
}

// BanCursor 以建立時間和封禁 ID 由新到舊分頁。
type BanCursor struct {
	CreatedAt time.Time `json:"created_at"`
	ID        uuid.UUID `json:"id"`
}

// Valid 要求游標帶有完整排序鍵。
func (c BanCursor) Valid() bool { return !c.CreatedAt.IsZero() && c.ID != uuid.Nil }

func banOf(r sqlcgen.ListBansRow) Ban {
	if r.BannedUntil != nil {
		*r.BannedUntil = r.BannedUntil.UTC()
	}
	if r.LiftedAt != nil {
		*r.LiftedAt = r.LiftedAt.UTC()
	}
	return Ban{
		ID: r.ID, DiscordID: r.Subject, Reason: r.Reason, BannedBy: r.BannedBy, BannedUntil: r.BannedUntil,
		CreatedAt: r.CreatedAt.UTC(), LiftedAt: r.LiftedAt, LiftedBy: r.LiftedBy, Status: BanStatus(r.Status),
	}
}

// ListBans 使用呼叫端已驗證管理員資格的同一份唯讀快照。
func (m *Module) ListBans(ctx context.Context, q db.Querier, filter BanFilter, req page.Request[BanCursor]) (page.Page[Ban], error) {
	if req.Limit < 1 || req.Limit > page.MaxLimit || (req.After != nil && !req.After.Valid()) {
		return page.Page[Ban]{}, apperr.ErrValidation
	}
	if filter.DiscordID != nil && !validBanDiscordID(*filter.DiscordID) || filter.Status != nil && !filter.Status.Valid() {
		return page.Page[Ban]{}, ErrBanInvalid
	}
	args := sqlcgen.ListBansParams{
		Subject: filter.DiscordID, Status: (*string)(filter.Status),
		Now: m.clock.Now().UTC(), RetentionCutoff: m.clock.Now().UTC().Add(-banRetention), PageLimit: int32(req.Limit + 1),
	}
	if key := req.After; key != nil {
		args.BeforeAt, args.BeforeID = &key.CreatedAt, key.ID
	}
	rows, err := sqlcgen.New(q).ListBans(ctx, args)
	if err != nil {
		return page.Page[Ban]{}, fmt.Errorf("identity.ListBans: 查詢封禁紀錄失敗: %w", err)
	}
	items := make([]Ban, len(rows))
	for i, row := range rows {
		items[i] = banOf(row)
	}
	return page.Build(items, req.Limit, func(b Ban) BanCursor { return BanCursor{CreatedAt: b.CreatedAt, ID: b.ID} })
}
