// 用途：page 套件的單元測試，驗證 cursor 能正確來回轉換、最後一頁沒有 cursor、不合法輸入會被拒絕。

package page_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// key 是測試用的排序鍵。
type key struct {
	CreatedAt time.Time `json:"c"`
	ID        int       `json:"i"`
}

func TestBuildAndNewRequest_RoundTripTheCursor(t *testing.T) {
	rows := []key{{time.Unix(3, 0).UTC(), 3}, {time.Unix(2, 0).UTC(), 2}, {time.Unix(1, 0).UTC(), 1}}

	p, err := page.Build(rows, 2, func(k key) key { return k })
	require.NoError(t, err)
	require.Len(t, p.Items, 2)
	require.NotNil(t, p.NextCursor)

	req, err := page.NewRequest[key](nil, p.NextCursor)
	require.NoError(t, err)
	require.Equal(t, page.DefaultLimit, req.Limit)
	require.Equal(t, rows[1], *req.After)
}

func TestBuild_LastPageHasNoCursor(t *testing.T) {
	p, err := page.Build([]int(nil), 20, func(i int) int { return i })

	require.NoError(t, err)
	require.NotNil(t, p.Items)
	require.Nil(t, p.NextCursor)
}

func TestNewRequest_RejectsBadInput(t *testing.T) {
	zero, tooBig, bad := 0, page.MaxLimit+1, "%%%"

	_, err := page.NewRequest[key](&zero, nil)
	testkit.RequireCode(t, err, apperr.CodeRequestValidationFailed)
	_, err = page.NewRequest[key](&tooBig, nil)
	testkit.RequireCode(t, err, apperr.CodeRequestValidationFailed)
	_, err = page.NewRequest[key](nil, &bad)
	testkit.RequireCode(t, err, apperr.CodeRequestValidationFailed)
}
