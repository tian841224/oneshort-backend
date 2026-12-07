// 用途：驗證 platform/page 的 limit 範圍檢查、cursor 解碼與驗證，以及 Build 的游標編碼與空陣列輸出。

package page

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

type sampleKey struct {
	CreatedAt time.Time `json:"created_at"`
	ID        uuid.UUID `json:"id"`
}

func (k sampleKey) Valid() bool {
	return !k.CreatedAt.IsZero() && k.ID != uuid.Nil
}

type sampleItem struct {
	CreatedAt time.Time
	ID        uuid.UUID
}

func TestNewRequest_ValidatesLimitAndCursor(t *testing.T) {
	t.Parallel()

	id1 := uuid.Must(uuid.NewV7())
	ts1 := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
	validRaw, err := json.Marshal(sampleKey{CreatedAt: ts1, ID: id1})
	require.NoError(t, err)
	validCursor := base64.RawURLEncoding.EncodeToString(validRaw)

	emptyObjCursor := base64.RawURLEncoding.EncodeToString([]byte(`{}`))
	unknownFieldCursor := base64.RawURLEncoding.EncodeToString([]byte(`{"created_at":"2026-12-07T08:00:00Z","id":"` + id1.String() + `","extra":1}`))
	trailingCursor := base64.RawURLEncoding.EncodeToString(append(validRaw, []byte(`{"x":1}`)...))
	oversized := strings.Repeat("a", maxCursorLen+1)

	intPtr := func(v int) *int { return &v }
	strPtr := func(v string) *string { return &v }

	cases := map[string]struct {
		limit     *int
		cursor    *string
		wantLimit int
		wantAfter *sampleKey
		wantField string
	}{
		"預設 limit 與空游標": {
			limit:     nil,
			cursor:    nil,
			wantLimit: DefaultLimit,
		},
		"空白游標視為第一頁": {
			limit:     intPtr(10),
			cursor:    strPtr(""),
			wantLimit: 10,
		},
		"最大 limit 與合法游標": {
			limit:     intPtr(MaxLimit),
			cursor:    strPtr(validCursor),
			wantLimit: MaxLimit,
			wantAfter: &sampleKey{CreatedAt: ts1, ID: id1},
		},
		"最小 limit 1": {
			limit:     intPtr(1),
			cursor:    nil,
			wantLimit: 1,
		},
		"limit 為 0": {
			limit:     intPtr(0),
			wantField: "limit",
		},
		"limit 負數": {
			limit:     intPtr(-1),
			wantField: "limit",
		},
		"limit 超過上限": {
			limit:     intPtr(MaxLimit + 1),
			wantField: "limit",
		},
		"游標非 base64": {
			cursor:    strPtr("%%%not-base64%%%"),
			wantField: "cursor",
		},
		"游標超過長度上限": {
			cursor:    strPtr(oversized),
			wantField: "cursor",
		},
		"游標為空物件未通過 Validator": {
			cursor:    strPtr(emptyObjCursor),
			wantField: "cursor",
		},
		"游標含未知欄位": {
			cursor:    strPtr(unknownFieldCursor),
			wantField: "cursor",
		},
		"游標含多餘 trailing token": {
			cursor:    strPtr(trailingCursor),
			wantField: "cursor",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req, err := NewRequest[sampleKey](tc.limit, tc.cursor)
			if tc.wantField != "" {
				testkit.RequireCode(t, err, apperr.CodeRequestValidationFailed)
				ae, ok := apperr.As(err)
				require.True(t, ok)
				require.Len(t, ae.Fields, 1)
				require.Equal(t, tc.wantField, ae.Fields[0].Field)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantLimit, req.Limit)
			if tc.wantAfter == nil {
				require.Nil(t, req.After)
			} else {
				require.NotNil(t, req.After)
				require.True(t, req.After.CreatedAt.Equal(tc.wantAfter.CreatedAt))
				require.Equal(t, tc.wantAfter.ID, req.After.ID)
			}
		})
	}
}

func TestBuild_PaginationAndEmptySlice(t *testing.T) {
	t.Parallel()

	keyOf := func(it sampleItem) sampleKey {
		return sampleKey(it)
	}

	t.Run("nil rows 回傳空陣列與 null cursor", func(t *testing.T) {
		t.Parallel()
		p, err := Build[sampleItem, sampleKey](nil, 20, keyOf)
		require.NoError(t, err)
		require.NotNil(t, p.Items)
		require.Empty(t, p.Items)
		require.Nil(t, p.NextCursor)

		raw, err := json.Marshal(p)
		require.NoError(t, err)
		require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(raw))
	})

	t.Run("剛好等於 limit 時沒有下一頁", func(t *testing.T) {
		t.Parallel()
		rows := []sampleItem{
			{CreatedAt: time.Unix(100, 0).UTC(), ID: uuid.Must(uuid.NewV7())},
			{CreatedAt: time.Unix(90, 0).UTC(), ID: uuid.Must(uuid.NewV7())},
		}
		p, err := Build(rows, 2, keyOf)
		require.NoError(t, err)
		require.Len(t, p.Items, 2)
		require.Nil(t, p.NextCursor)
	})

	t.Run("超過 limit 時裁切並可解回最後一筆的鍵值", func(t *testing.T) {
		t.Parallel()
		rows := []sampleItem{
			{CreatedAt: time.Unix(100, 0).UTC(), ID: uuid.Must(uuid.NewV7())},
			{CreatedAt: time.Unix(90, 0).UTC(), ID: uuid.Must(uuid.NewV7())},
			{CreatedAt: time.Unix(80, 0).UTC(), ID: uuid.Must(uuid.NewV7())},
		}
		p, err := Build(rows, 2, keyOf)
		require.NoError(t, err)
		require.Len(t, p.Items, 2)
		require.NotNil(t, p.NextCursor)

		req, err := NewRequest[sampleKey](nil, p.NextCursor)
		require.NoError(t, err)
		require.NotNil(t, req.After)
		require.True(t, req.After.CreatedAt.Equal(rows[1].CreatedAt))
		require.Equal(t, rows[1].ID, req.After.ID)
	})

	t.Run("無效 limit 回傳錯誤", func(t *testing.T) {
		t.Parallel()
		_, err := Build([]sampleItem{}, 0, keyOf)
		require.Error(t, err)
	})
}
