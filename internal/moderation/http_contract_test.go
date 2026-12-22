// 用途：核對 moderation 請求型別的 contract 欄位限制與驗證程式使用的常數一致。

package moderation

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestContractLimitTags(t *testing.T) {
	m := &Module{}
	routes := append(m.Routes(), m.BugReportRoutes()...)
	require.Equal(t, map[string]string{
		"listQuery.Limit":                    fmt.Sprintf("minimum=1,maximum=%d", page.MaxLimit),
		"listQuery.Cursor":                   fmt.Sprintf("maxLength=%d", page.MaxCursorLen),
		"submitBugReportRequest.Title":       fmt.Sprintf("minLength=1,maxLength=%d", bugReportTitleLimit),
		"submitBugReportRequest.Description": fmt.Sprintf("minLength=1,maxLength=%d", bugReportDescriptionLimit),
		"submitBugReportRequest.Contact":     fmt.Sprintf("maxLength=%d", bugReportContactLimit),
	}, testkit.ContractLimitTags(routes))
	require.Empty(t, testkit.BindingLimitTags(routes))
}
