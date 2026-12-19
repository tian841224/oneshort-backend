// 用途：公會圖示的外部讀取：儲存前確認連結可讀，以及公開顯示啟用中公會的圖示。
// 一律在交易外連線，交易內不做外部 I/O。

package guild

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/imagefetch"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

// validateIcon 檢查圖示連結的長度與格式，不連線。超過長度上限維持長度錯誤，讓前端提示縮短網址；
// 其他格式不合與讀取失敗同樣是 MEDIA_IMAGE_UNREADABLE，與角色頭像一致。
func validateIcon(raw string) (*string, error) {
	icon, err := domain.ValidateIconURL(raw)
	if err == nil || utf8.RuneCountInString(raw) > domain.MaxIconURLLen {
		return icon, err
	}
	return nil, iconFieldError(imagefetch.ErrUnreadable)
}

// checkIcon 實際讀取一次已通過格式驗證的圖示連結；nil 代表未設定，不連線。
// 讀取前先扣 media_preview 額度（與預覽共用），quotaSubject 由 handler 依來源 IP 算出。
// 超過容量與其他讀取失敗分成不同的欄位錯誤碼，讓前端提示更換連結。
func (m *Module) checkIcon(ctx context.Context, icon *string, quotaSubject string) error {
	if icon == nil {
		return nil
	}
	d, err := m.limiter.Allow(ctx, ratelimit.MediaPreview, quotaSubject)
	if err != nil {
		return fmt.Errorf("guild: 圖示讀取限流判斷失敗: %w", err)
	}
	if !d.Allowed {
		return apperr.ErrRateLimited.WithRetryAfter(d.RetryAfter)
	}
	if _, err := m.images.Fetch(ctx, *icon); err != nil {
		if errors.Is(err, imagefetch.ErrTooLarge) {
			return iconFieldError(imagefetch.ErrTooLarge)
		}
		return iconFieldError(imagefetch.ErrUnreadable)
	}
	return nil
}

// iconUnchanged 回報 icon 是否與啟用中公會目前儲存的圖示相同；公會不存在時回 false，由寫入交易回報錯誤。
func (m *Module) iconUnchanged(ctx context.Context, guildID uuid.UUID, icon string) (bool, error) {
	row, err := sqlcgen.New(m.pool).GetActiveGuild(ctx, guildID)
	if db.IsNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("guild: 讀取目前的公會圖示失敗: %w", err)
	}
	return row.IconUrl != nil && *row.IconUrl == icon, nil
}

func iconFieldError(cause *apperr.Error) error {
	return domain.ErrInvalid.WithFields(apperr.FieldError{
		Field: "icon_url", Code: cause.Code, Message: cause.Message,
	})
}

// GuildIcon 讀取啟用中公會已儲存的圖示；未設定、公會不存在或已解散、讀取失敗都回 imagefetch.ErrNotAvailable。
func (m *Module) GuildIcon(ctx context.Context, guildID uuid.UUID) (imagefetch.Image, error) {
	var icon *string
	err := m.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		row, err := sqlcgen.New(tx).GetActiveGuild(ctx, guildID)
		if db.IsNoRows(err) {
			return imagefetch.ErrNotAvailable
		}
		if err != nil {
			return fmt.Errorf("guild.GuildIcon: 查詢公會失敗: %w", err)
		}
		icon = row.IconUrl
		return nil
	})
	if err != nil {
		return imagefetch.Image{}, err
	}
	if icon == nil {
		return imagefetch.Image{}, imagefetch.ErrNotAvailable
	}
	img, err := m.images.Fetch(ctx, *icon)
	if err != nil {
		m.logger.DebugContext(ctx, "公會圖示讀取失敗",
			slog.String("guild_id", guildID.String()), slog.Bool("too_large", errors.Is(err, imagefetch.ErrTooLarge)))
		return imagefetch.Image{}, imagefetch.ErrNotAvailable
	}
	return img, nil
}
