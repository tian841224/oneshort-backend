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
// 供申請人自行取消時使用。呼叫端須先鎖相關帳號，角色不存在時回 IDENTITY_CHARACTER_NOT_FOUND。
// 審核申請時須在鎖定隊伍後確認申請狀態，即使舊角色已移除也要繼續，故使用 LockCharacters。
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

// LockAccounts 供沒有操作者的排程依主鍵升序鎖定相關帳號。呼叫端仍須在取得角色與公會鎖後重驗名冊。
func (m *Module) LockAccounts(ctx context.Context, tx db.Tx, ids []uuid.UUID) error {
	_, err := sqlcgen.New(tx).LockAccountsNoKeyUpdate(ctx, ids)
	if err != nil {
		return fmt.Errorf("identity: 批次鎖定帳號失敗: %w", err)
	}
	return nil
}

// LockCharacters 依主鍵升序以單一語句共享鎖定角色（含停用），未找到的角色不回傳。
func (m *Module) LockCharacters(ctx context.Context, tx db.Tx, ids []uuid.UUID) ([]Character, error) {
	rows, err := sqlcgen.New(tx).LockCharacters(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("identity: 批次鎖定角色失敗: %w", err)
	}
	out := make([]Character, len(rows))
	for i, row := range rows {
		out[i] = characterFromRow(row)
	}
	return out, nil
}

// ListDiscordAccountIDs 回傳指定帳號中有綁定 Discord 的帳號 ID。
func (m *Module) ListDiscordAccountIDs(ctx context.Context, q db.Querier, ids []uuid.UUID) ([]uuid.UUID, error) {
	linked, err := sqlcgen.New(q).ListDiscordAccountIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("identity: 批次查詢 Discord 綁定失敗: %w", err)
	}
	return linked, nil
}
