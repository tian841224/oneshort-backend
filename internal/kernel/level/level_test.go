// 用途：等級範圍的單元測試，確認兩端都包含在內。

package level_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/kernel/level"
)

func TestValid(t *testing.T) {
	for n, want := range map[int]bool{0: false, 1: true, 100: true, 200: true, 201: false, -1: false} {
		require.Equalf(t, want, level.Valid(n), "level %d", n)
	}
}
