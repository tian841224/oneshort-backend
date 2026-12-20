// 用途：核對 guild 請求型別的 contract 欄位限制與驗證程式使用的常數一致。

package guild

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/kernel/level"
	"github.com/tian841224/oneshort-backend/internal/platform/imagefetch"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestContractLimitTags(t *testing.T) {
	m := &Module{}

	name := fmt.Sprintf("minLength=1,maxLength=%d", domain.MaxNameLen)
	desc := fmt.Sprintf("maxLength=%d", domain.MaxDescriptionHTMLLen)
	// 圖示連結由 domain 驗證長度、由 imagefetch 讀取，兩邊的長度上限必須一致。
	require.Equal(t, imagefetch.MaxURLLen, domain.MaxIconURLLen)
	icon := fmt.Sprintf("maxLength=%d", imagefetch.MaxURLLen)
	password := fmt.Sprintf("maxLength=%d", domain.MaxPasswordLen)
	capacity := fmt.Sprintf("minimum=0,maximum=%d", domain.MaxCapacity)
	guildMinLevel := fmt.Sprintf("minimum=0,maximum=%d", level.Max)
	bossMinLevel := fmt.Sprintf("minimum=%d,maximum=%d", level.Min, level.Max)
	members := fmt.Sprintf("minimum=1,maximum=%d", domain.MaxBossMembers)
	limit := fmt.Sprintf("minimum=1,maximum=%d", page.MaxLimit)
	cursor := fmt.Sprintf("maxLength=%d", page.MaxCursorLen)
	annTitle := fmt.Sprintf("minLength=1,maxLength=%d", domain.MaxAnnouncementTitleLen)
	annBody := fmt.Sprintf("maxLength=%d", domain.MaxAnnouncementHTMLLen)

	require.Equal(t, map[string]string{
		"createGuildRequest.Name":     name,
		"createGuildRequest.IconURL":  icon,
		"createGuildRequest.Password": password,
		"createGuildRequest.Capacity": capacity,
		"createGuildRequest.MinLevel": guildMinLevel,

		"updateGuildRequest.Name":            "nonnull," + name,
		"updateGuildRequest.DescriptionHTML": desc,
		"updateGuildRequest.IconURL":         icon,
		"updateGuildRequest.Password":        password,
		"updateGuildRequest.Capacity":        capacity,
		"updateGuildRequest.MinLevel":        guildMinLevel,

		"listGuildsQuery.Q":      fmt.Sprintf("maxLength=%d", domain.MaxNameLen),
		"listGuildsQuery.Limit":  limit,
		"listGuildsQuery.Cursor": cursor,

		"membershipQuery.Limit":     limit,
		"membershipQuery.Cursor":    cursor,
		"listMatchRunsQuery.Limit":  limit,
		"listMatchRunsQuery.Cursor": cursor,

		"createAnnouncementRequest.Title":    "minLength=1",
		"updateAnnouncementRequest.Title":    "nonnull," + annTitle,
		"updateAnnouncementRequest.BodyHTML": "nonnull," + annBody,

		"bossConfigItemRequest.MaxMembers": members,
		"bossConfigItemRequest.MinLevel":   bossMinLevel,
		"jobSlotInputRequest.JobClassIDs":  "minItems=1",
		"jobSlotInputRequest.Count":        members,
		"jobSlotInputRequest.MaxCount":     members,
		"preferenceItemRequest.BossIDs":    "minItems=1",
		"preferenceItemRequest.TimeSlots":  "minItems=1",

		"bossOverrideRequest.MinMembers": "nonnull," + members,
		"bossOverrideRequest.MinLevel":   "nonnull," + bossMinLevel,
	}, testkit.ContractLimitTags(m.Routes()))

	// 時段上限無法用 contract 宣告，核對 doc 使用的數字與常數一致。
	require.Equal(t, 335, gamecalendar.SlotsPerWeek-1)
}

// binding 直接驗證的界線也會輸出到契約，數字要與領域常數一致。
func TestBindingLimitTags(t *testing.T) {
	jobSlots := fmt.Sprintf("max=%d,dive", domain.MaxBossMembers)
	require.Equal(t, map[string]string{
		"createGuildRequest.DescriptionHTML": fmt.Sprintf("max=%d", domain.MaxDescriptionHTMLLen),
		"createAnnouncementRequest.Title":    fmt.Sprintf("required,max=%d", domain.MaxAnnouncementTitleLen),
		"createAnnouncementRequest.BodyHTML": fmt.Sprintf("required,max=%d", domain.MaxAnnouncementHTMLLen),
		"joinGuildRequest.Password":          fmt.Sprintf("omitempty,max=%d", domain.MaxPasswordLen),
		"reviewJoinRequest.Reason":           fmt.Sprintf("omitempty,max=%d", domain.MaxReviewReasonLen),
		"jobSlotInputRequest.JobClassIDs":    fmt.Sprintf("required,max=%d", domain.MaxJobClassIDs),
		"bossConfigItemRequest.JobSlots":     jobSlots,
		"bossOverrideRequest.JobSlots":       jobSlots,
		"generateRunRequest.Revision":        "required,gt=0",
		"partyOverrideRequest.PartyIndex":    "required,min=0",
		"partyOverrideRequest.CharacterIDs":  fmt.Sprintf("required,min=1,max=%d,dive,omitnil,uuid,ne=00000000-0000-0000-0000-000000000000", domain.MaxBossMembers),
		"replacePreferencesRequest.Items":    fmt.Sprintf("required,max=%d,dive", domain.MaxPreferenceItems),
		"preferenceItemRequest.BossIDs":      fmt.Sprintf("required,max=%d,dive,uuid", domain.MaxPreferenceBossIDs),
		"preferenceItemRequest.TimeSlots":    fmt.Sprintf("required,max=%d", gamecalendar.SlotsPerWeek),
	}, testkit.BindingLimitTags((&Module{}).Routes()))
}
