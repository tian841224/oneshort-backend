// 用途：核對 identity 請求型別的 contract 欄位限制與驗證程式使用的常數一致。

package identity

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/kernel/level"
	"github.com/tian841224/oneshort-backend/internal/platform/imagefetch"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestContractLimitTags(t *testing.T) {
	m := &Module{}
	routes := append(m.Routes(), m.DevRoutes()...)
	name := fmt.Sprintf("minLength=1,maxLength=%d", MaxCharacterNameLen)
	nameOpt := "nonnull," + name
	job := "minimum=0"
	jobOpt := "nonnull," + job
	lvl := fmt.Sprintf("minimum=%d,maximum=%d", level.Min, level.Max)
	lvlOpt := "nonnull," + lvl
	pin := fmt.Sprintf("pattern=^[0-9]{%d,%d}$", minPINLen, maxPINLen)
	code := fmt.Sprintf("minLength=%d,maxLength=%d", minCodeLen, maxCodeLen)
	playerCode := fmt.Sprintf("minLength=%d,maxLength=%d,pattern=^[A-Za-z0-9]{%d,%d}$", minPlayerCodeLen, maxPlayerCodeLen, minPlayerCodeLen, maxPlayerCodeLen)
	imageURL := fmt.Sprintf("maxLength=%d", imagefetch.MaxURLLen)

	require.Equal(t, map[string]string{
		"discordUpgradeRequest.PlayerCode":  playerCode,
		"discordUpgradeRequest.Name":        name,
		"discordUpgradeRequest.JobClassID":  job,
		"discordUpgradeRequest.Level":       lvl,
		"createGuestRequest.Name":           name,
		"createGuestRequest.JobClassID":     job,
		"createGuestRequest.Level":          lvl,
		"createCharacterRequest.Name":       name,
		"createCharacterRequest.JobClassID": job,
		"createCharacterRequest.Level":      lvl,
		"updateCharacterRequest.Name":       nameOpt,
		"updateCharacterRequest.JobClassID": jobOpt,
		"updateCharacterRequest.Level":      lvlOpt,
		"updatePINRequest.PIN":              pin,
		"updatePINRequest.CurrentPIN":       pin,
		"quickLoginRequest.PIN":             pin,
		"quickLoginRequest.PlayerCode":      playerCode,
		"quickLoginRequest.Name":            name,
		"quickLoginRequest.JobClassID":      job,
		"quickLoginRequest.Level":           lvl,
		"devSessionRequest.Name":            name,
		"devSessionRequest.JobClassID":      job,
		"devSessionRequest.Level":           lvl,
		"quickLoginStatusQuery.Code":        code,
		"quickLoginRequest.Code":            code,
		"createCharacterRequest.Code":       code,
		"createCharacterRequest.PlayerCode": playerCode,
		"updateCharacterRequest.PlayerCode": "nonnull," + playerCode,
		"updateCharacterRequest.Code":       "nonnull," + code,
		"devSessionRequest.Code":            code,
		"createCharacterRequest.AvatarURL":  imageURL,
		"updateCharacterRequest.AvatarURL":  imageURL,
		"mediaPreviewRequest.URL":           imageURL,
	}, testkit.ContractLimitTags(routes))
}

// 公開查詢路由依 IP 限流：訪客帳號很便宜，依帳號計算會讓每個訪客各有一份額度，可用來大量查詢角色代碼。
func TestPublicLookupRoutesRateLimitedByIP(t *testing.T) {
	want := map[string]bool{"/auth/quick-login/status": false, "/auth/discord/authorize": false}
	for _, rt := range (&Module{}).Routes() {
		if _, ok := want[rt.Path]; ok {
			require.True(t, rt.RateLimit.ByIP(), "%s 必須依 IP 限流", rt.Path)
			want[rt.Path] = true
		}
	}
	for path, found := range want {
		require.True(t, found, "找不到路由 %s", path)
	}
}
