// 用途：驗證沒有 WebSocket Gateway 的背景工作也能處理本機撤銷。

package app

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestCloseLocalSession_WithoutGateway(t *testing.T) {
	worker := &Container{}
	require.NotPanics(t, func() { worker.closeLocalSession(uuid.New()) })
}
