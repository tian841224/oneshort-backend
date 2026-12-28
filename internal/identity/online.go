// 用途：為線上名單核對有效工作階段，只提供目前角色的公開資料。

package identity

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// OnlineCharacter 是可用來辨識私訊對象的公開角色，不含帳號或工作階段資訊。
type OnlineCharacter struct {
	ID         uuid.UUID `json:"id"`
	PlayerCode *string   `json:"player_code"`
	Name       string    `json:"name"`
	JobClassID int16     `json:"job_class_id"`
	Level      int16     `json:"level"`
}

// OnlineCharacterFilter 用角色 ID 升序分頁。排程比對全站名單時不限制筆數。
type OnlineCharacterFilter struct {
	Q          *string // 比對角色名稱或玩家代碼
	JobClassID *int16
	MinLevel   *int16
	MaxLevel   *int16
	AfterID    *uuid.UUID
	Limit      *int32
}

// ListOnlineCharacters 以 session 的目前角色為準，避免連線心跳尚未更新時顯示舊角色。
// 會先查 Redis，不可在交易內呼叫。
func (m *Module) ListOnlineCharacters(ctx context.Context, q db.Querier, sessionIDs []uuid.UUID, f OnlineCharacterFilter) ([]OnlineCharacter, error) {
	accountIDs, characterIDs, err := m.sessions.listCharacters(ctx, sessionIDs, m.clock.Now())
	if err != nil {
		return nil, err
	}
	if len(accountIDs) == 0 {
		return []OnlineCharacter{}, nil
	}
	rows, err := sqlcgen.New(q).ListOnlineCharacters(ctx, sqlcgen.ListOnlineCharactersParams{
		AccountIds: accountIDs, CharacterIds: characterIDs, Q: f.Q, JobClassID: f.JobClassID,
		MinLevel: f.MinLevel, MaxLevel: f.MaxLevel, AfterID: f.AfterID, PageLimit: f.Limit,
	})
	if err != nil {
		return nil, fmt.Errorf("identity.ListOnlineCharacters: 查詢在線角色失敗: %w", err)
	}
	chars := make([]OnlineCharacter, len(rows))
	for i, row := range rows {
		chars[i] = OnlineCharacter(row)
	}
	return chars, nil
}
