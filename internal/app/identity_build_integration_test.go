//go:build integration

// 用途：驗證完整服務在身分模組缺少必要依賴時拒絕啟動。

package app_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/platform/config"
	"github.com/tian841224/oneshort-backend/internal/platform/observability"
)

func TestBuild_RejectsIncompleteIdentityDependencies(t *testing.T) {
	base := newContainer(t)
	for name, remove := range map[string]func(*config.Config){
		"pin-pepper":      func(c *config.Config) { c.PINPepper = "" },
		"oauth-signature": func(c *config.Config) { c.DiscordClientSecret = "" },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := base.Config
			remove(&cfg)
			c, err := app.Build(t.Context(), app.Platform{
				Config:  cfg,
				Logger:  base.Logger,
				Clock:   base.Clock,
				Pool:    base.Pool,
				Redis:   base.Redis,
				Metrics: observability.NewMetrics(string(cfg.AppEnv)),
				Discord: discord.NewFake(frontend + "/auth/discord/callback"),
			})
			if c != nil {
				t.Cleanup(func() { _ = c.Close() })
			}
			require.Error(t, err)
			require.Nil(t, c)
		})
	}
}
