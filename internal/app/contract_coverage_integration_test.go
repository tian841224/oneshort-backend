//go:build integration

// 用途：設定 ONESHORT_CONTRACT_COVERAGE 時，在整合測試結束後輸出契約中沒有任何 HTTP 測試打到的路由。

package app_test

import (
	"fmt"
	"os"
	"testing"

	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestMain(m *testing.M) {
	code := m.Run()
	if path := os.Getenv(testkit.EnvContractCoverage); path != "" {
		if err := testkit.WriteUncoveredRoutes(path); err != nil {
			fmt.Fprintln(os.Stderr, "輸出未涵蓋的路由失敗：", err)
			code = 1
		}
	}
	os.Exit(code)
}
