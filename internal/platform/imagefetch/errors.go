// 用途：外部圖片讀取與顯示的錯誤碼。

package imagefetch

import "github.com/tian841224/oneshort-backend/internal/platform/apperr"

var (
	// ErrUnreadable 表示連結格式不合、讀不到，或內容不是接受的圖片。
	ErrUnreadable = apperr.Invalid("MEDIA_IMAGE_UNREADABLE", "請提供可公開讀取的 HTTPS 圖片直連")
	// ErrTooLarge 表示原始圖片檔超過 MaxBytes。
	ErrTooLarge = apperr.Invalid("MEDIA_IMAGE_TOO_LARGE", "圖片不可超過 512 KB，請更換連結")
	// ErrNotAvailable 表示沒有設定圖片，或已儲存的連結目前無法通過驗證；前端改顯示預設圖。
	ErrNotAvailable = apperr.NotFound("MEDIA_IMAGE_NOT_AVAILABLE", "圖片無法顯示")
)
