// 用途：確認契約宣告的頻道格式與領域層實際驗證的規則一致。

package party

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/kernel/level"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestChannelContractPatternMatchesDomain(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeFor[createPartyRequest](),
		reflect.TypeFor[updatePartyRequest](),
		reflect.TypeFor[detailResponse](),
		reflect.TypeFor[summaryResponse](),
	} {
		f, ok := typ.FieldByName("Channel")
		require.True(t, ok, typ.String())
		require.Equal(t, "pattern="+domain.ChannelPattern, f.Tag.Get("contract"), typ.String())
	}
}

func TestContractFieldLimitsMatchDomain(t *testing.T) {
	title := fmt.Sprintf("minLength=1,maxLength=%d", domain.MaxTitleLen)
	note := fmt.Sprintf("maxLength=%d", domain.MaxNoteLen)
	customName := fmt.Sprintf("minLength=1,maxLength=%d", domain.MaxCustomName)
	password := fmt.Sprintf("maxLength=%d", domain.MaxPasswordLen)
	slotNote := fmt.Sprintf("maxLength=%d", domain.MaxSlotNoteLen)
	jobs := fmt.Sprintf("maxItems=%d", domain.MaxJobClassIDs)
	levelRange := fmt.Sprintf("minimum=%d,maximum=%d", level.Min, level.Max)
	placeholder := fmt.Sprintf("minLength=1,maxLength=%d", domain.MaxPlaceholderLabel)
	limit := fmt.Sprintf("minimum=1,maximum=%d", page.MaxLimit)
	cursor := fmt.Sprintf("maxLength=%d", page.MaxCursorLen)
	channel := "pattern=" + domain.ChannelPattern

	want := map[string]string{
		"createPartyRequest.Title":            title,
		"createPartyRequest.Note":             note,
		"createPartyRequest.TargetCustomName": customName,
		"createPartyRequest.Channel":          channel,
		"createPartyRequest.Password":         password,
		"createPartyRequest.Slots":            fmt.Sprintf("minItems=1,maxItems=%d", domain.MaxSlots),

		"slotRequest.JobClassIDs": jobs,
		"slotRequest.MinLevel":    levelRange,
		"slotRequest.MaxLevel":    levelRange,
		"slotRequest.Note":        slotNote,

		"updatePartyRequest.TargetCustomName": customName,
		"updatePartyRequest.Title":            "nonnull," + title,
		"updatePartyRequest.Note":             note,
		"updatePartyRequest.Channel":          channel,
		"updatePartyRequest.Password":         password,

		"slotEditRequest.JobClassIDs":      jobs,
		"slotEditRequest.MinLevel":         levelRange,
		"slotEditRequest.MaxLevel":         levelRange,
		"slotEditRequest.Note":             slotNote,
		"slotEditRequest.PlaceholderLabel": placeholder,

		"partyHistoryQuery.Limit":        limit,
		"partyHistoryQuery.Cursor":       cursor,
		"listApplicationsQuery.Limit":    limit,
		"listApplicationsQuery.Cursor":   cursor,
		"listMyApplicationsQuery.Limit":  limit,
		"listMyApplicationsQuery.Cursor": cursor,
		"lobbyFilters.Level":             levelRange,
		"lobbyFilters.JobClassID":        "minimum=0",
		"lobbyFilters.Target":            fmt.Sprintf("maxLength=%d", domain.MaxCustomName),
		"listPartiesQuery.Limit":         limit,
		"listPartiesQuery.Cursor":        cursor,
	}
	require.Equal(t, want, testkit.ContractLimitTags((&Module{}).Routes()))
}

// binding 直接驗證的界線也會輸出到契約，數字要與領域常數一致。
func TestBindingFieldLimitsMatchDomain(t *testing.T) {
	password := fmt.Sprintf("max=%d", domain.MaxPasswordLen)
	require.Equal(t, map[string]string{
		"verifyPasswordRequest.Password":       "required," + password,
		"visitRequest.Password":                password,
		"joinRequest.Password":                 password,
		"applyRequest.Password":                password,
		"replacePartyRequest.Revision":         "required,gt=0",
		"replacePartyRequest.BaseSlots":        fmt.Sprintf("required,min=1,max=%d,dive", domain.MaxSlots),
		"replacePartyRequest.Slots":            fmt.Sprintf("required,min=1,max=%d,dive,required", domain.MaxSlots),
		"replacePartyRequest.RemovedMemberIDs": fmt.Sprintf("max=%d", domain.MaxSlots),
	}, testkit.BindingLimitTags((&Module{}).Routes()))
}

// 席位條件的語意要寫進契約說明：前端選角時依此預檢，最終資格仍由伺服器判斷。
func TestSlotConditionDocsDescribeMatching(t *testing.T) {
	scope := "只在申請、加入或換到其他席位時檢查；隊長席位與隊長放入自己的角色不受此限"
	want := map[string][]string{
		"JobClassIDs": {"空陣列代表不限職業", "符合其中任一個", "只比對職業 ID 完全相同", "不依轉職線", scope},
		"MinLevel":    {"角色等級大於或等於這個值", "含邊界", "null 代表不限下限", scope},
		"MaxLevel":    {"角色等級小於或等於這個值", "含邊界", "null 代表不限上限", scope},
	}
	for _, typ := range []reflect.Type{
		reflect.TypeFor[slotRequest](),
		reflect.TypeFor[slotEditRequest](),
		reflect.TypeFor[slotResponse](),
		reflect.TypeFor[SlotSummary](),
		reflect.TypeFor[Vacancy](),
	} {
		for field, phrases := range want {
			f, ok := typ.FieldByName(field)
			require.True(t, ok, "%s.%s", typ, field)
			for _, p := range phrases {
				require.Contains(t, f.Tag.Get("doc"), p, "%s.%s", typ, field)
			}
		}
	}
}
