// 用途：確認契約宣告的頻道格式與領域層實際驗證的規則一致。

package party

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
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
