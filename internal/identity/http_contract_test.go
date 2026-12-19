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
	imageURL := fmt.Sprintf("maxLength=%d", imagefetch.MaxURLLen)

	require.Equal(t, map[string]string{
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
		"quickLoginRequest.PIN":             pin,
		"quickLoginRequest.Name":            name,
		"quickLoginRequest.JobClassID":      job,
		"quickLoginRequest.Level":           lvl,
		"devSessionRequest.Name":            name,
		"devSessionRequest.JobClassID":      job,
		"devSessionRequest.Level":           lvl,
		"quickLoginStatusQuery.Code":        code,
		"quickLoginRequest.Code":            code,
		"createCharacterRequest.Code":       code,
		"updateCharacterRequest.Code":       "nonnull," + code,
		"devSessionRequest.Code":            code,
		"createCharacterRequest.AvatarURL":  imageURL,
		"updateCharacterRequest.AvatarURL":  imageURL,
		"mediaPreviewRequest.URL":           imageURL,
	}, testkit.ContractLimitTags(routes))
}
