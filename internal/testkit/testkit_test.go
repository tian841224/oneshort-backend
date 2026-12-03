// 用途：testkit 自己的單元測試，驗證假時鐘、錯誤碼比對與同時執行。

package testkit_test

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestClock_StartsAtDefaultNowAndAdvances(t *testing.T) {
	c := testkit.NewClock()
	require.Equal(t, testkit.DefaultNow, c.Now())

	c.Advance(90 * time.Minute)
	require.Equal(t, testkit.DefaultNow.Add(90*time.Minute), c.Now())

	at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.FixedZone("UTC+8", 8*3600))
	c.Set(at)
	require.True(t, c.Now().Equal(at))
	require.Equal(t, time.UTC, c.Now().Location())

	var zero testkit.Clock
	require.Equal(t, testkit.DefaultNow, zero.Now())
}

func TestRequireCode_ComparesCodes(t *testing.T) {
	err := apperr.ErrRouteNotFound.WithCause(errors.New("detail"))

	testkit.RequireCode(t, err, apperr.ErrRouteNotFound.Code)
}

func TestRunConcurrently_RunsEveryCallAndKeepsOrder(t *testing.T) {
	var running, peak atomic.Int32
	errs := testkit.RunConcurrently(8, func(i int) error {
		n := running.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		running.Add(-1)
		if i%2 == 1 {
			return errors.New("odd")
		}
		return nil
	})

	require.Len(t, errs, 8)
	for i, err := range errs {
		if i%2 == 1 {
			require.Error(t, err)
		} else {
			require.NoError(t, err)
		}
	}
	require.Greater(t, peak.Load(), int32(1), "calls must overlap")
}
