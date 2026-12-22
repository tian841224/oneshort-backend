package app

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// 管理功能由獨立後台提供，玩家端後端的任何路由群組（含未掛載者）與契約都不得再出現。
func TestContract_HasNoAdminSurface(t *testing.T) {
	for _, g := range ContractRouteGroups() {
		for _, r := range g.Routes {
			require.False(t, strings.HasPrefix(r.Path, "/admin") || strings.HasPrefix(r.Path, "/webhooks"), "%s %s", r.Method, r.Path)
			require.NotEqual(t, "admin", string(r.Access), "%s %s", r.Method, r.Path)
		}
	}
	spec, err := os.ReadFile("../../api/openapi.json")
	require.NoError(t, err)
	for _, removed := range []string{`"/admin`, `/webhooks/`, `is_admin`, `"admin"`, `ACCESS_ADMIN_REQUIRED`, `IDENTITY_BAN_`} {
		require.NotContains(t, string(spec), removed)
	}
}
