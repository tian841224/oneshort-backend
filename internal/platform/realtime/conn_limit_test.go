// 用途：驗證單機連線計數的容量邊界、既有連線續租及釋放後重新使用名額。

package realtime

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestConnLimiter_KeepsActiveBucketsAtCapacity(t *testing.T) {
	l := newConnLimiter(nil, testkit.NewClock(), newTestLogger(), time.Minute, "")
	for i := range connLimitMaxLocalBuckets {
		require.True(t, l.Acquire(t.Context(), fmt.Sprintf("ip:%d", i), "active", 1))
	}
	require.False(t, l.Acquire(t.Context(), "ip:overflow", "new", 1))
	require.False(t, l.Acquire(t.Context(), "ip:0", "extra", 1))
	require.True(t, l.Acquire(t.Context(), "ip:0", "active", 1))

	l.Release(t.Context(), "ip:0", "active")
	require.True(t, l.Acquire(t.Context(), "ip:overflow", "new", 1))
}
