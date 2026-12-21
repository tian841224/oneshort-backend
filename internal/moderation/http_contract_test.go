// 用途：核對 moderation 請求型別的 contract 欄位限制與驗證程式使用的常數一致。

package moderation

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/guild"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestContractLimitTags(t *testing.T) {
	m := &Module{}
	routes := append(append(m.Routes(), m.AdminRoutes()...), m.BugReportRoutes()...)
	limit := fmt.Sprintf("minimum=1,maximum=%d", page.MaxLimit)
	cursor := fmt.Sprintf("maxLength=%d", page.MaxCursorLen)
	announcement := fmt.Sprintf("minLength=1,maxLength=%d", announcementLimit)
	notice := fmt.Sprintf("minLength=1,maxLength=%d", noticeLimit)
	discordID := fmt.Sprintf("pattern=^[1-9][0-9]{0,%d}$", identity.MaxBanDiscordIDLen-1)
	title := fmt.Sprintf("minLength=1,maxLength=%d", bugReportTitleLimit)
	description := fmt.Sprintf("minLength=1,maxLength=%d", bugReportDescriptionLimit)
	reply := fmt.Sprintf("minLength=1,maxLength=%d", bugReportReplyLimit)

	require.Equal(t, map[string]string{
		"listQuery.Limit":                       limit,
		"listQuery.Cursor":                      cursor,
		"listAdminBugReportsQuery.Limit":        limit,
		"listAdminBugReportsQuery.Cursor":       cursor,
		"banQuery.Limit":                        limit,
		"banQuery.Cursor":                       cursor,
		"banQuery.DiscordID":                    discordID,
		"adminPartyQuery.Limit":                 limit,
		"adminPartyQuery.Cursor":                cursor,
		"adminGuildQuery.Limit":                 limit,
		"adminGuildQuery.Cursor":                cursor,
		"adminGuildQuery.Query":                 fmt.Sprintf("maxLength=%d", guild.MaxNameLen),
		"createAnnouncementRequest.Content":     announcement,
		"updateAnnouncementRequest.Content":     "nonnull," + announcement,
		"putAnnouncementRequest.Content":        announcement,
		"putNoticeRequest.Content":              notice,
		"banRequest.DiscordID":                  discordID,
		"banRequest.Reason":                     fmt.Sprintf("maxLength=%d", identity.MaxBanReasonLen),
		"submitBugReportRequest.Title":          title,
		"submitBugReportRequest.Description":    description,
		"submitBugReportRequest.Contact":        fmt.Sprintf("maxLength=%d", bugReportContactLimit),
		"updateBugReportRequest.DeveloperReply": reply,
		"updateBugReportRequest.HiddenReason":   fmt.Sprintf("minLength=1,maxLength=%d", bugReportReasonLimit),
	}, testkit.ContractLimitTags(routes))
}

// binding 直接驗證的界線也會輸出到契約；目前只有 Telegram webhook 的 update_id。
func TestBindingLimitTags(t *testing.T) {
	m := &Module{}
	routes := append(append(m.Routes(), m.AdminRoutes()...), m.BugReportRoutes()...)
	require.Equal(t, map[string]string{"telegramUpdate.UpdateID": "gt=0"}, testkit.BindingLimitTags(routes))
}
