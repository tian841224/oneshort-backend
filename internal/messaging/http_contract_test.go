// 用途：核對 messaging 請求型別的 contract 欄位限制與驗證程式使用的常數一致。

package messaging

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestContractLimitTags(t *testing.T) {
	m := &Module{}
	routes := append(m.Routes(), m.DirectRoutes()...)
	limit := fmt.Sprintf("minimum=1,maximum=%d", page.MaxLimit)
	cursor := fmt.Sprintf("maxLength=%d", page.MaxCursorLen)
	messageID := fmt.Sprintf("pattern=^[1-9][0-9]{0,%d}$", maxMessageIDDigits-1)

	require.Equal(t, map[string]string{
		"pageQuery.Limit":             limit,
		"pageQuery.Cursor":            cursor,
		"readDirectRequest.MessageID": messageID,
		"sendChatRequest.Body":        fmt.Sprintf("nonnull,maxLength=%d", maxTextMessageLength),
		"sendChatRequest.BodyHTML":    fmt.Sprintf("nonnull,maxLength=%d", maxGuildHTMLLength),
	}, testkit.ContractLimitTags(routes, sendChatRequest{}))
}

// binding 直接驗證的界線也會輸出到契約，數字要與模組常數一致。
func TestBindingLimitTags(t *testing.T) {
	m := &Module{}
	require.Equal(t, map[string]string{
		"readDirectRequest.MessageID": fmt.Sprintf("required,max=%d", maxMessageIDDigits),
	}, testkit.BindingLimitTags(append(m.Routes(), m.DirectRoutes()...), sendChatRequest{}))
}
