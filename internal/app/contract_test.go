package app

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

// 各模組回傳路由的方法（Routes、DirectRoutes、BugReportRoutes…）都要出現在契約的路由群組；
// 新增路由分組卻漏加時，它的路由就不會匯出，也躲過漏填型別的檢查。
func TestContractRouteGroups_CoverAllModuleRoutes(t *testing.T) {
	inContract := map[string]bool{}
	for _, g := range ContractRouteGroups() {
		for _, r := range g.Routes {
			inContract[r.Method+" "+r.Path] = true
		}
	}

	c := reflect.ValueOf(contractContainer()).Elem()
	routesType := reflect.TypeFor[[]httpx.Route]()
	found := 0
	for i := range c.NumField() {
		mod := c.Field(i)
		if mod.Kind() != reflect.Pointer || mod.Type().Elem().Name() != "Module" {
			continue
		}
		require.Falsef(t, mod.IsNil(), "contractContainer 沒有建立 %s", c.Type().Field(i).Name)
		for j := range mod.NumMethod() {
			m := mod.Type().Method(j)
			if m.Type.NumIn() != 1 || m.Type.NumOut() != 1 || m.Type.Out(0) != routesType {
				continue
			}
			found++
			for _, r := range mod.Method(j).Call(nil)[0].Interface().([]httpx.Route) {
				require.Truef(t, inContract[r.Method+" "+r.Path], "%s.%s 的 %s %s 不在 ContractRouteGroups", mod.Type(), m.Name, r.Method, r.Path)
			}
		}
	}
	require.GreaterOrEqual(t, found, 12, "應找到各模組全部的路由方法")
}
