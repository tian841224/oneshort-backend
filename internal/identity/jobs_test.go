// 用途：identity 排程工作的單元測試，驗證工作名稱與執行間隔。

package identity_test

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

func TestJobs_Configuration(t *testing.T) {
	m := identity.New(identity.Deps{
		Clock:     clock.System{},
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		PINPepper: "test-pepper",
	})

	jobs := m.Jobs()
	_, err := scheduler.New(nil, nil, nil, nil, jobs)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	require.Equal(t, "identity.guest-expiry", jobs[0].Name)
	require.Equal(t, 5*time.Minute, jobs[0].Every)
}
