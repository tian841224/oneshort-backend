// 用途：核對 stats 請求型別的 contract 欄位限制與驗證程式使用的常數一致。

package stats

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/kernel/level"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestContractLimitTags(t *testing.T) {
	m := &Module{}
	routes := append(append(m.Routes(), m.OnlineCharacterRoutes()...), m.SummaryRoutes()...)
	lvl := fmt.Sprintf("minimum=%d,maximum=%d", level.Min, level.Max)

	require.Equal(t, map[string]string{
		"onlineCharactersQuery.JobClassID": "minimum=0",
		"onlineCharactersQuery.MinLevel":   lvl,
		"onlineCharactersQuery.MaxLevel":   lvl,
		"onlineCharactersQuery.Limit":      fmt.Sprintf("minimum=1,maximum=%d", page.MaxLimit),
		"onlineCharactersQuery.Cursor":     fmt.Sprintf("maxLength=%d", page.MaxCursorLen),
	}, testkit.ContractLimitTags(routes))
}

// binding 直接驗證的界線也會輸出到契約；角色名稱搜尋只靠 binding 限制長度，上限與角色名稱相同。
func TestBindingLimitTags(t *testing.T) {
	m := &Module{}
	routes := append(append(m.Routes(), m.OnlineCharacterRoutes()...), m.SummaryRoutes()...)
	require.Equal(t, map[string]string{"onlineCharactersQuery.Name": fmt.Sprintf("omitempty,max=%d", identity.MaxCharacterNameLen)}, testkit.BindingLimitTags(routes))
}
