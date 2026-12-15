//go:build integration

// 用途：整合測試可在完整 HTTP 中介層下額外掛載指定的路由，保留一般伺服器的路由清單。

package app

import (
	"net/http"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

// HTTPHandlerWithTestRoutes 只在整合測試建置時提供。
func (c *Container) HTTPHandlerWithTestRoutes(extra []httpx.Route) (http.Handler, error) {
	h, _, err := c.httpHandler(append(c.APIRoutes(), extra...))
	return h, err
}
