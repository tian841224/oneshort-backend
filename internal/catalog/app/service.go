// Package app 放 catalog 的用例，一個用例一個檔案：查詢用例直接用連線池讀，寫入用例恰好一個交易。
//
// 用途：本檔案定義 Service 與它的建構函式，由 module 建立。
package app

import (
	"log/slog"

	"github.com/tian841224/oneshort-backend/internal/catalog/app/ports"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// Service 是 catalog 用例的入口。
type Service struct {
	pool   db.Querier
	tx     db.TxRunner
	store  ports.Store
	logger *slog.Logger
}

// NewService 建立 Service，所有依賴都必填。
func NewService(pool db.Querier, tx db.TxRunner, store ports.Store, logger *slog.Logger) *Service {
	return &Service{pool: pool, tx: tx, store: store, logger: logger}
}
