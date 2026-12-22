// 用途：查詢公會詳情、公開公會與管理端公會歷史，共用名稱搜尋及分頁條件。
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

// Officer 是公會詳情中的幹部摘要（會長或幹部），DisplayName 與 PlayerCode 來自同一隻啟用角色的最新資料。
type Officer struct {
	AccountID   uuid.UUID
	Role        domain.Role
	DisplayName *string
	PlayerCode  *string
	JoinedAt    time.Time
}

// Detail 是公會詳情（絕不含密碼雜湊）。
type Detail struct {
	ID              uuid.UUID
	Name            string
	DescriptionHTML *string
	IconVersion     *string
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
	IconVersion     *string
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

// ListCursor 以建立或加入時間搭配唯一識別碼做 keyset 分頁。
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
		officers[i] = Officer{
			AccountID:   o.AccountID,
			Role:        domain.Role(o.Role),
			DisplayName: displayName(o.DisplayName),
			PlayerCode:  o.PlayerCode,
			JoinedAt:    o.JoinedAt.UTC(),
		}
	}
	var myRole *domain.Role
	if p.HasSession() {
		role, err := activeRole(ctx, q, guildID, p.AccountID)
		if err != nil {
			return Detail{}, err
		}
		if role.Valid() {
			myRole = &role
		}
	}
	return Detail{
		ID:              row.ID,
		Name:            row.Name,
		DescriptionHTML: row.DescriptionHtml,
		IconVersion:     row.IconVersion,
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

func guildNamePattern(query *string) (*string, error) {
	if query == nil {
		return nil, nil
	}
	trimmed := strings.TrimSpace(*query)
	if trimmed == "" {
		return nil, nil
	}
	if !utf8.ValidString(trimmed) || strings.IndexFunc(trimmed, unicode.IsControl) >= 0 {
		return nil, apperr.ErrValidation.WithFields(apperr.FieldError{
			Field:   "q",
			Code:    apperr.CodeRequestValidationFailed,
			Message: "搜尋關鍵字包含無效或控制字元",
		})
	}
	if utf8.RuneCountInString(trimmed) > domain.MaxNameLen {
		return nil, apperr.ErrValidation.WithFields(apperr.FieldError{
			Field:   "q",
			Code:    apperr.CodeRequestValidationFailed,
			Message: fmt.Sprintf("搜尋關鍵字不能超過 %d 字", domain.MaxNameLen),
		})
	}
	pattern := escapeILIKE(trimmed)
	return &pattern, nil
}

// ListGuilds 依建立時間新到舊分頁列出啟用中的公會。
func (m *Module) ListGuilds(ctx context.Context, filter ListFilter, req page.Request[ListCursor]) (page.Page[Summary], error) {
	qPattern, err := guildNamePattern(filter.Query)
	if err != nil {
		return page.Page[Summary]{}, err
	}
	var joinMode *string
	if filter.JoinMode != nil {
		if !filter.JoinMode.Valid() {
			return page.Page[Summary]{}, domain.ErrJoinModeInvalid
		}
		jm := string(*filter.JoinMode)
		joinMode = &jm
	}
	afterAt, afterID, pageLimit, err := membershipPageKeys(req)
	if err != nil {
		return page.Page[Summary]{}, err
	}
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
			IconVersion:     r.IconVersion,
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

// MaxNameLen 是公會名稱的字數上限（以原始輸入計算），名稱搜尋字串去掉前後空白後也以它為上限。
const MaxNameLen = domain.MaxNameLen

// AdminFilter 以公會名稱片段及啟用狀態篩選管理列表，未指定狀態時包含已解散的公會。
type AdminFilter struct {
	Query    *string
	IsActive *bool
}

// AdminSummary 僅提供管理列表所需的公會資料，不含密碼與成員身分。
type AdminSummary struct {
	ID          uuid.UUID  `json:"id"`
	Name        string     `json:"name"`
	IsActive    bool       `json:"is_active"`
	MemberCount int32      `json:"member_count"`
	CreatedAt   time.Time  `json:"created_at"`
	DisbandedAt *time.Time `json:"disbanded_at"`
}

// ListForAdmin 在呼叫端已核對管理資格的快照中，依建立時間與公會 ID 降冪查詢公會。
func (m *Module) ListForAdmin(ctx context.Context, q db.Querier, filter AdminFilter, req page.Request[ListCursor]) (page.Page[AdminSummary], error) {
	pattern, err := guildNamePattern(filter.Query)
	if err != nil {
		return page.Page[AdminSummary]{}, err
	}
	at, id, limit, err := membershipPageKeys(req)
	if err != nil {
		return page.Page[AdminSummary]{}, err
	}
	rows, err := sqlcgen.New(q).ListGuildsForAdmin(ctx, sqlcgen.ListGuildsForAdminParams{
		Q: pattern, IsActive: filter.IsActive, AfterCreatedAt: at, AfterID: id, PageLimit: limit,
	})
	if err != nil {
		return page.Page[AdminSummary]{}, fmt.Errorf("guild.ListForAdmin: 查詢公會列表失敗: %w", err)
	}
	items := make([]AdminSummary, len(rows))
	for i, row := range rows {
		items[i] = AdminSummary{
			ID: row.ID, Name: row.Name, IsActive: row.IsActive,
			MemberCount: row.MemberCount, CreatedAt: row.CreatedAt.UTC(),
		}
		if !row.IsActive {
			// 解散是公會最後一次異動，重複解散保留原時間。
			disbandedAt := row.UpdatedAt.UTC()
			items[i].DisbandedAt = &disbandedAt
		}
	}
	return page.Build(items, req.Limit, func(item AdminSummary) ListCursor {
		return ListCursor{CreatedAt: item.CreatedAt, ID: item.ID}
	})
}

var ilikeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func escapeILIKE(raw string) string {
	return "%" + ilikeEscaper.Replace(strings.TrimSpace(raw)) + "%"
}
