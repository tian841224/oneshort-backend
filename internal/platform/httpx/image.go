// 用途：輸出可公開快取的圖片回應（角色頭像與公會圖示）。

package httpx

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// publicImageCacheControl 是圖片回應的瀏覽器快取時間；伺服器不存副本，原圖變更最多這麼久後才反映。
const publicImageCacheControl = "public, max-age=3600"

// WritePublicImage 以 200 輸出圖片並允許公開快取。先移除這次請求可能已寫入的 Set-Cookie
// （例如 session 延展），避免共用快取把含 session token 的回應交給其他使用者。
func WritePublicImage(c *gin.Context, contentType string, data []byte) {
	h := c.Writer.Header()
	h.Del("Set-Cookie")
	h.Set("Cache-Control", publicImageCacheControl)
	h.Set("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, contentType, data)
}
