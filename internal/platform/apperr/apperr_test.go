// 用途：apperr 的單元測試，驗證狀態碼對應、errors.Is 比對與 With* 不會改到原值。

package apperr_test

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

func TestKindHTTPStatus(t *testing.T) {
	cases := []struct {
		kind apperr.Kind
		want int
	}{
		{apperr.KindInternal, http.StatusInternalServerError},
		{apperr.KindInvalid, http.StatusBadRequest},
		{apperr.KindUnauthenticated, http.StatusUnauthorized},
		{apperr.KindForbidden, http.StatusForbidden},
		{apperr.KindNotFound, http.StatusNotFound},
		{apperr.KindMethodNotAllowed, http.StatusMethodNotAllowed},
		{apperr.KindConflict, http.StatusConflict},
		{apperr.KindTooLarge, http.StatusRequestEntityTooLarge},
		{apperr.KindRateLimited, http.StatusTooManyRequests},
		{apperr.KindUnavailable, http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		require.Equal(t, tc.want, tc.kind.HTTPStatus())
	}
}

func TestErrorIs_MatchesCopiesByCode(t *testing.T) {
	base := apperr.NotFound("CATALOG_MAP_NOT_FOUND", "找不到地圖")
	wrapped := fmt.Errorf("store: %w", base.WithCause(errors.New("no rows")))

	require.ErrorIs(t, wrapped, base)
	require.Equal(t, "CATALOG_MAP_NOT_FOUND", apperr.CodeOf(wrapped))
	require.NotErrorIs(t, wrapped, apperr.NotFound("CATALOG_RAID_TARGET_NOT_FOUND", "x"))
}

func TestWithCopies_DoNotMutateOriginal(t *testing.T) {
	base := apperr.Invalid("X_INVALID", "bad")
	_ = base.WithFields(apperr.FieldError{Field: "name", Code: "X_INVALID"})
	_ = base.WithCause(errors.New("cause"))
	_ = base.WithMessage("other")

	require.Empty(t, base.Fields)
	require.NoError(t, base.Cause)
	require.Equal(t, "bad", base.Message)
}

func TestCodeOf_NonAppErrorIsEmpty(t *testing.T) {
	require.Empty(t, apperr.CodeOf(errors.New("plain")))
	_, ok := apperr.As(errors.New("plain"))
	require.False(t, ok)
}
