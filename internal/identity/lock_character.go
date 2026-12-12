// 用途：給其他模組在自己的交易內鎖定或讀取「別人名下」角色與登入方式的公開方法。

package identity

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// LockCharacterShared 在呼叫端的交易中以共享鎖鎖定任一帳號名下的角色（含已停用），
// 讓審核期間角色不會被同時修改或刪除；不鎖帳號。不存在回 IDENTITY_CHARACTER_NOT_FOUND。
// 鎖順序：呼叫端必須已依全域順序鎖定相關帳號，再鎖角色。
func (m *Module) LockCharacterShared(ctx context.Context, tx db.Tx, characterID uuid.UUID) (Character, error) {
	row, err := sqlcgen.New(tx).GetCharacterForShare(ctx, characterID)
	if db.IsNoRows(err) {
		return Character{}, ErrCharacterNotFound
	}
	if err != nil {
		return Character{}, fmt.Errorf("identity: 共享鎖定角色失敗: %w", err)
	}
	return characterFromRow(row), nil
}

// HasDiscordIdentity 回報帳號是否綁定了 Discord；快速登入、訪客帳號沒有綁定。
func (m *Module) HasDiscordIdentity(ctx context.Context, q db.Querier, accountID uuid.UUID) (bool, error) {
	linked, err := sqlcgen.New(q).HasDiscordIdentity(ctx, accountID)
	if err != nil {
		return false, fmt.Errorf("identity: 查詢 Discord 綁定失敗: %w", err)
	}
	return linked, nil
}
