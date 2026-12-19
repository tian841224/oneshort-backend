// 用途：驗證契約限制清單會走訪路由宣告的請求、查詢、路徑參數與巢狀型別，只列出帶上下限或 pattern 的欄位。

package testkit

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

type tagSlot struct {
	Level *int16 `json:"level" contract:"minimum=1,maximum=200"`
	Note  string `json:"note"`
}

type tagCreate struct {
	Title string               `json:"title" contract:"minLength=1,maxLength=64"`
	Slots []*tagSlot           `json:"slots" contract:"minItems=1,maxItems=6"`
	Name  opt.Optional[string] `json:"name" contract:"nonnull"`
	Inner opt.Optional[tagOpt] `json:"inner"`
}

type tagOpt struct {
	Code string `json:"code" contract:"pattern=^[0-9]{1,4}$"`
}

type tagQuery struct {
	Limit *int `form:"limit" contract:"minimum=1,maximum=100"`
}

type tagURI struct {
	ID string `uri:"id" binding:"required,uuid"`
}

type tagBound struct {
	Title    string   `json:"title" binding:"required,max=128"`
	Revision int      `json:"revision" binding:"required,gt=0"`
	IDs      []string `json:"ids" binding:"required,min=1,max=6,dive,uuid"`
	Note     string   `json:"note" binding:"omitempty"`
}

type tagFrame struct {
	Body string `json:"body" contract:"maxLength=2000"`
}

func TestContractLimitTags(t *testing.T) {
	routes := []httpx.Route{
		{Method: http.MethodPost, Request: tagCreate{}, Query: tagQuery{}, URI: tagURI{}},
		{Method: http.MethodPut, Request: tagCreate{}},
	}
	require.Equal(t, map[string]string{
		"tagCreate.Title": "minLength=1,maxLength=64",
		"tagCreate.Slots": "minItems=1,maxItems=6",
		"tagSlot.Level":   "minimum=1,maximum=200",
		"tagOpt.Code":     "pattern=^[0-9]{1,4}$",
		"tagQuery.Limit":  "minimum=1,maximum=100",
		"tagFrame.Body":   "maxLength=2000",
	}, ContractLimitTags(routes, tagFrame{}), "只有 nonnull 的欄位不列；同一型別只列一次")
}

func TestBindingLimitTags(t *testing.T) {
	routes := []httpx.Route{{Method: http.MethodPost, Request: tagBound{}, URI: tagURI{}}}
	require.Equal(t, map[string]string{
		"tagBound.Title":    "required,max=128",
		"tagBound.Revision": "required,gt=0",
		"tagBound.IDs":      "required,min=1,max=6,dive,uuid",
	}, BindingLimitTags(routes), "只列出 binding 含上下限規則的欄位")
}
