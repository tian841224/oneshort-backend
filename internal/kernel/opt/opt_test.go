// 用途：opt 套件的單元測試，驗證三態值（沒傳、null、有值）的行為與 JSON 解析。

package opt_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
)

func TestOptional_ThreeStates(t *testing.T) {
	current := "old"

	absent := opt.Absent[string]()
	require.False(t, absent.IsSet())
	require.Equal(t, &current, absent.Apply(&current))

	null := opt.Null[string]()
	require.True(t, null.IsSet())
	require.True(t, null.IsNull())
	require.Nil(t, null.Apply(&current))

	set := opt.Of("new")
	v, ok := set.Value()
	require.True(t, ok)
	require.Equal(t, "new", v)
	require.Equal(t, "new", *set.Apply(&current))
}

func TestOptional_UnmarshalJSONDistinguishesAbsentNullAndValue(t *testing.T) {
	type patch struct {
		Note opt.Optional[string] `json:"note"`
	}
	var absent, null, set patch
	require.NoError(t, json.Unmarshal([]byte(`{}`), &absent))
	require.NoError(t, json.Unmarshal([]byte(`{"note":null}`), &null))
	require.NoError(t, json.Unmarshal([]byte(`{"note":"hi"}`), &set))

	require.False(t, absent.Note.IsSet())
	require.True(t, null.Note.IsNull())
	v, ok := set.Note.Value()
	require.True(t, ok)
	require.Equal(t, "hi", v)

	var bad patch
	require.Error(t, json.Unmarshal([]byte(`{"note":1}`), &bad))
}
