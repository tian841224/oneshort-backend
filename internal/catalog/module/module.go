// Package module 組裝 catalog 模組，交給組裝根（internal/app）使用。
//
// 用途：建立 store、app、httpapi 並接在一起；對外提供路由、跨模組介面與 seed-catalog 指令。
// catalog 不依賴其他模組、沒有排程工作，所以沒有 Peers、Wire 與 Jobs。
package module

import (
	"context"
	"io/fs"
	"log/slog"

	"github.com/tian841224/oneshort-backend/internal/catalog"
	"github.com/tian841224/oneshort-backend/internal/catalog/app"
	"github.com/tian841224/oneshort-backend/internal/catalog/app/ports"
	"github.com/tian841224/oneshort-backend/internal/catalog/httpapi"
	"github.com/tian841224/oneshort-backend/internal/catalog/store"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

// Deps 是 catalog 需要的平台元件。
type Deps struct {
	Pool   *db.Pool
	Tx     db.TxRunner
	Logger *slog.Logger
}

// Module 是組裝好的 catalog 模組。
type Module struct {
	svc  *app.Service
	http *httpapi.Handler
}

// New 建立模組。
func New(d Deps) *Module {
	svc := app.NewService(d.Pool, d.Tx, store.Store{}, d.Logger.With(slog.String("module", "catalog")))
	return &Module{svc: svc, http: httpapi.NewHandler(svc)}
}

// API 回傳給其他模組用的跨模組介面。
func (m *Module) API() catalog.API { return apiImpl{svc: m.svc} }

// Routes 回傳 catalog 的 HTTP 路由。
func (m *Module) Routes() []httpx.Route { return m.http.Routes() }

// SeedCatalog 執行 `oneshort seed-catalog`：把 src 裡的參照資料寫進資料庫。
func (m *Module) SeedCatalog(ctx context.Context, src fs.FS) (ports.SeedCounts, error) {
	return m.svc.SeedCatalog(ctx, src)
}
