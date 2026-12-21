// Package iconfile 驗證角色與公會共用的本機圖示上傳，僅根據檔案內容決定格式。
package iconfile

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/gif"  // 註冊 GIF 解碼器
	_ "image/jpeg" // 註冊 JPEG 解碼器
	_ "image/png"  // 註冊 PNG 解碼器
	"strings"
	"time"

	_ "golang.org/x/image/webp" // 註冊 WebP 解碼器

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

const (
	MaxBytes      = 512 * 1024
	MaxEncodedLen = (MaxBytes + 2) / 3 * 4
	MaxDimension  = 4096
)

var (
	ErrUnreadable   = apperr.Invalid("MEDIA_IMAGE_UNREADABLE", "請提供長寬各不超過 4096 像素的 PNG、JPEG、GIF 或 WebP 圖檔")
	ErrTooLarge     = apperr.Invalid("MEDIA_IMAGE_TOO_LARGE", "圖檔不可超過 512 KiB")
	ErrNotAvailable = apperr.NotFound("MEDIA_IMAGE_NOT_AVAILABLE", "圖片無法顯示")

	// 4096 × 4096 的 16 位元 RGBA 圖解碼後可佔 128 MiB，每個程序同時只解碼一張。
	decodeSlot = make(chan struct{}, 1)
	// 等候解碼時仍持有請求本文，角色與公會共用同一個上限。
	waiting = make(chan struct{}, 4)
)

type Image struct {
	ContentType string
	Data        []byte
}

type Quota interface {
	Allow(context.Context, ratelimit.Class, string) (ratelimit.Decision, error)
}

// Prepare 在交易外限制上傳頻率、解碼並驗證圖檔。省略或清除時不扣額度。
func Prepare(ctx context.Context, raw *string, quota Quota, subject string, invalid *apperr.Error) (*Image, error) {
	if raw == nil {
		return nil, nil
	}
	if quota != nil {
		d, err := quota.Allow(ctx, ratelimit.IconUpload, subject)
		if err != nil {
			return nil, fmt.Errorf("iconfile: 圖示上傳限流判斷失敗: %w", err)
		}
		if !d.Allowed {
			return nil, apperr.ErrRateLimited.WithRetryAfter(d.RetryAfter)
		}
	}
	fieldError := func(cause *apperr.Error) error {
		return invalid.WithFields(apperr.FieldError{Field: "icon_base64", Code: cause.Code, Message: cause.Message})
	}
	if len(*raw) > MaxEncodedLen {
		return nil, fieldError(ErrTooLarge)
	}
	if err := acquireDecoder(ctx); err != nil {
		return nil, err
	}
	defer func() { <-decodeSlot }()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	img, cause := decode(*raw)
	if cause != nil {
		return nil, fieldError(cause)
	}
	return img, nil
}

func acquireDecoder(ctx context.Context) error {
	select {
	case waiting <- struct{}{}:
		defer func() { <-waiting }()
	default:
		return apperr.ErrRateLimited.WithRetryAfter(time.Second)
	}
	select {
	case decodeSlot <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func decode(raw string) (*Image, *apperr.Error) {
	if raw == "" || strings.ContainsAny(raw, "\r\n") {
		return nil, ErrUnreadable
	}
	data, err := base64.StdEncoding.Strict().DecodeString(raw)
	if err != nil {
		return nil, ErrUnreadable
	}
	if len(data) > MaxBytes {
		return nil, ErrTooLarge
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > MaxDimension || cfg.Height > MaxDimension {
		return nil, ErrUnreadable
	}
	switch format {
	case "png", "jpeg", "gif", "webp":
	default:
		return nil, ErrUnreadable
	}
	// 已驗證長寬才配置像素記憶體，避免只有合法檔頭的截斷檔通過。
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return nil, ErrUnreadable
	}
	return &Image{ContentType: "image/" + format, Data: data}, nil
}
