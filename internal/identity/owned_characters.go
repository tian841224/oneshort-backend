// 用途：在呼叫端的交易內驗證同一帳號要使用的一組角色。
package identity

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// LockOwnedCharacters 先鎖帳號並重驗 session，再依 ID 升序一次鎖定所有指定角色。
// 只接受本人仍啟用的角色，別人的角色與不存在的 ID 同樣視為找不到。
func (m *Module) LockOwnedCharacters(ctx context.Context, tx db.Tx, p principal.Principal, ids []uuid.UUID) (principal.Principal, error) {
	fresh, err := m.LockSession(ctx, tx, p)
	if err != nil {
		return principal.Principal{}, err
	}
	ordered := slices.Clone(ids)
	slices.SortFunc(ordered, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	ordered = slices.Compact(ordered)
	rows, err := sqlcgen.New(tx).LockOwnedCharacters(ctx, sqlcgen.LockOwnedCharactersParams{AccountID: fresh.AccountID, Ids: ordered})
	if err != nil {
		return principal.Principal{}, fmt.Errorf("identity: 批次鎖定自有角色失敗: %w", err)
	}
	for i, id := range ordered {
		if i >= len(rows) || rows[i].ID != id {
			return principal.Principal{}, ErrCharacterNotFound
		}
		if rows[i].DeletedAt != nil {
			return principal.Principal{}, ErrCharacterUnavailable
		}
	}
	return fresh, nil
}
