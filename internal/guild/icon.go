// 用途：儲存與公開讀取公會上傳的圖示。

package guild

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/iconfile"
)

// 呼叫端需先鎖定公會並確認修改權限。
func writeGuildIcon(ctx context.Context, q *sqlcgen.Queries, guildID uuid.UUID, icon *iconfile.Image) error {
	var err error
	if icon == nil {
		err = q.DeleteGuildIcon(ctx, guildID)
	} else {
		err = q.PutGuildIcon(ctx, sqlcgen.PutGuildIconParams{
			GuildID: guildID, ContentType: icon.ContentType, Data: icon.Data,
		})
	}
	if err != nil {
		return fmt.Errorf("guild: 寫入公會圖示失敗: %w", err)
	}
	return nil
}

// GuildIcon 僅公開啟用中公會已上傳的圖示。
func (m *Module) GuildIcon(ctx context.Context, guildID uuid.UUID) (iconfile.Image, error) {
	row, err := sqlcgen.New(m.pool).GetActiveGuildIcon(ctx, guildID)
	if db.IsNoRows(err) {
		return iconfile.Image{}, iconfile.ErrNotAvailable
	}
	if err != nil {
		return iconfile.Image{}, fmt.Errorf("guild.GuildIcon: 讀取公會圖示失敗: %w", err)
	}
	return iconfile.Image{ContentType: row.ContentType, Data: row.Data}, nil
}
