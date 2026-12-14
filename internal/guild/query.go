// 用途：公會唯讀查詢：詳情（含幹部名單與查詢者職務）與公開列表（搜尋、加入方式篩選、keyset 分頁）。
// 查詢直接透過 sqlcgen，不經聚合；GET 沒有副作用。

package guild

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// Officer 是公會詳情中的幹部摘要（會長或幹部），DisplayName 來自帳號啟用角色的最新資料。
type Officer struct {
	AccountID   uuid.UUID
	Role        domain.Role
	DisplayName *string
	JoinedAt    time.Time
}

// Detail 是公會詳情（絕不含密碼雜湊）。
type Detail struct {
	ID              uuid.UUID
	Name            string
	DescriptionHTML *string
	IconURL         *string
	JoinMode        domain.JoinMode
	Capacity        *int32
	MinLevel        int16
	MemberCount     int32
	CreatedBy       *uuid.UUID
	CreatedAt       time.Time
	UpdatedAt       time.Time
	Officers        []Officer
	MyRole          *domain.Role
}

// Summary 是公開公會列表的單筆摘要。
type Summary struct {
	ID              uuid.UUID
	Name            string
	DescriptionHTML *string
	IconURL         *string
	JoinMode        domain.JoinMode
	Capacity        *int32
	MinLevel        int16
	MemberCount     int32
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// ListFilter 是公開公會列表的篩選條件。
type ListFilter struct {
	Query    *string
	JoinMode *domain.JoinMode
}

// ListCursor 是公開公會列表的 keyset 分頁游標。
type ListCursor struct {
	CreatedAt time.Time `json:"created_at"`
	ID        uuid.UUID `json:"id"`
}

// Valid 回報游標是否包含完整的排序鍵。
func (c ListCursor) Valid() bool {
	return !c.CreatedAt.IsZero() && c.ID != uuid.Nil
}

// GetGuild 回傳啟用中的公會詳情；不存在或已解散回傳 domain.ErrNotFound。
func (m *Module) GetGuild(ctx context.Context, p principal.Principal, guildID uuid.UUID) (Detail, error) {
	var out Detail
	err := m.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		d, err := getGuildDetail(ctx, sqlcgen.New(tx), p, guildID)
		if err != nil {
			return err
		}
		out = d
		return nil
	})
	if err != nil {
		return Detail{}, err
	}
	return out, nil
}

func getGuildDetail(ctx context.Context, q *sqlcgen.Queries, p principal.Principal, guildID uuid.UUID) (Detail, error) {
	row, err := q.GetActiveGuild(ctx, guildID)
	if db.IsNoRows(err) {
		return Detail{}, domain.ErrNotFound
	}
	if err != nil {
		return Detail{}, fmt.Errorf("guild.GetGuild: 查詢公會詳情失敗: %w", err)
	}
	officerRows, err := q.ListGuildOfficers(ctx, guildID)
	if err != nil {
		return Detail{}, fmt.Errorf("guild.GetGuild: 查詢幹部名單失敗: %w", err)
	}
	officers := make([]Officer, len(officerRows))
	for i, o := range officerRows {
		var name *string
		if o.DisplayName != "" {
			n := o.DisplayName
			name = &n
		}
		officers[i] = Officer{
			AccountID:   o.AccountID,
			Role:        domain.Role(o.Role),
			DisplayName: name,
			JoinedAt:    o.JoinedAt.UTC(),
		}
	}
	var myRole *domain.Role
	if p.HasSession() {
		r, err := q.FindActiveGuildMemberRole(ctx, sqlcgen.FindActiveGuildMemberRoleParams{
			GuildID: guildID, AccountID: p.AccountID,
		})
		if err == nil {
			role := domain.Role(r)
			myRole = &role
		} else if !db.IsNoRows(err) {
			return Detail{}, fmt.Errorf("guild.GetGuild: 查詢會員職務失敗: %w", err)
		}
	}
	return Detail{
		ID:              row.ID,
		Name:            row.Name,
		DescriptionHTML: row.DescriptionHtml,
		IconURL:         row.IconUrl,
		JoinMode:        domain.JoinMode(row.JoinMode),
		Capacity:        row.Capacity,
		MinLevel:        row.MinLevel,
		MemberCount:     row.MemberCount,
		CreatedBy:       row.CreatedBy,
		CreatedAt:       row.CreatedAt.UTC(),
		UpdatedAt:       row.UpdatedAt.UTC(),
		Officers:        officers,
		MyRole:          myRole,
	}, nil
}

// ListGuilds 依建立時間新到舊分頁列出啟用中的公會。
func (m *Module) ListGuilds(ctx context.Context, filter ListFilter, req page.Request[ListCursor]) (page.Page[Summary], error) {
	var qPattern *string
	if filter.Query != nil {
		trimmed := strings.TrimSpace(*filter.Query)
		if trimmed != "" {
			if !utf8.ValidString(trimmed) || strings.IndexFunc(trimmed, unicode.IsControl) >= 0 {
				return page.Page[Summary]{}, apperr.ErrValidation.WithFields(apperr.FieldError{
					Field:   "q",
					Code:    apperr.CodeRequestValidationFailed,
					Message: "搜尋關鍵字包含無效或控制字元",
				})
			}
			if utf8.RuneCountInString(trimmed) > domain.MaxNameLen {
				return page.Page[Summary]{}, apperr.ErrValidation.WithFields(apperr.FieldError{
					Field:   "q",
					Code:    apperr.CodeRequestValidationFailed,
					Message: fmt.Sprintf("搜尋關鍵字不能超過 %d 字", domain.MaxNameLen),
				})
			}
			pat := escapeILIKE(trimmed)
			qPattern = &pat
		}
	}
	var joinMode *string
	if filter.JoinMode != nil {
		if !filter.JoinMode.Valid() {
			return page.Page[Summary]{}, domain.ErrJoinModeInvalid
		}
		jm := string(*filter.JoinMode)
		joinMode = &jm
	}
	var afterAt *time.Time
	var afterID *uuid.UUID
	if req.After != nil {
		afterAt = &req.After.CreatedAt
		afterID = &req.After.ID
	}

	pageLimit := int32(req.Limit + 1) //nolint:gosec // limit 已由 page.NewRequest 限制在 1–100
	rows, err := sqlcgen.New(m.pool).ListActiveGuilds(ctx, sqlcgen.ListActiveGuildsParams{
		Q:              qPattern,
		JoinMode:       joinMode,
		AfterCreatedAt: afterAt,
		AfterID:        afterID,
		PageLimit:      pageLimit,
	})
	if err != nil {
		return page.Page[Summary]{}, fmt.Errorf("guild.ListGuilds: 查詢公會列表失敗: %w", err)
	}
	items := make([]Summary, len(rows))
	for i, r := range rows {
		items[i] = Summary{
			ID:              r.ID,
			Name:            r.Name,
			DescriptionHTML: r.DescriptionHtml,
			IconURL:         r.IconUrl,
			JoinMode:        domain.JoinMode(r.JoinMode),
			Capacity:        r.Capacity,
			MinLevel:        r.MinLevel,
			MemberCount:     r.MemberCount,
			CreatedAt:       r.CreatedAt.UTC(),
			UpdatedAt:       r.UpdatedAt.UTC(),
		}
	}
	return page.Build(items, req.Limit, func(s Summary) ListCursor {
		return ListCursor{CreatedAt: s.CreatedAt, ID: s.ID}
	})
}

var ilikeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func escapeILIKE(raw string) string {
	return "%" + ilikeEscaper.Replace(strings.TrimSpace(raw)) + "%"
}
