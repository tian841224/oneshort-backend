// Package identity 是身分模組：帳號、角色、登入方式與 session（docs/design/02）。
//
// 用途：本檔案定義 Module 與建構函式。寫入用例依功能群組分檔（例如 guest.go 建立訪客），
// 資格判斷在 policy.go，輸入值的業務規則在 domain.go，HTTP 在 http.go。
package identity

import (
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// Deps 是 identity 需要的平台元件，全部必填。
type Deps struct {
	Tx    db.TxRunner
	Clock clock.Clock
	// TrustedProxyHops 用來取得來源 IP 記在 session 上（環境設定 HTTP.TrustedProxyHops）。
	TrustedProxyHops int
}

// Module 是 identity 模組。
type Module struct {
	tx               db.TxRunner
	clock            clock.Clock
	trustedProxyHops int
}

// New 建立模組。
func New(d Deps) *Module {
	return &Module{tx: d.Tx, clock: d.Clock, trustedProxyHops: d.TrustedProxyHops}
}
