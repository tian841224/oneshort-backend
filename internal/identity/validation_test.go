// 用途：驗證完整身分服務的必要依賴與帳號生命週期接線檢查。

package identity_test

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/guild"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/moderation"
	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

type noopBroadcaster struct{}

func (noopBroadcaster) PublishSessionRevoked(context.Context, uuid.UUID) error { return nil }
func (noopBroadcaster) PublishAccountSessionsInvalidated(context.Context, uuid.UUID) error {
	return nil
}

func TestModuleValidation_RequiresServiceDependenciesAndWiring(t *testing.T) {
	pool := new(db.Pool)
	clk := testkit.NewClock()
	g, p, msg, mod := new(guild.Module), new(party.Module), new(messaging.Module), new(moderation.Module)
	deps := identity.Deps{
		Pool:                pool,
		Tx:                  db.NewRunner(pool, db.Hooks{}),
		Clock:               clk,
		Logger:              slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sessions:            noopBroadcaster{},
		Outbox:              outbox.NewWriter(clk),
		PINPepper:           "test-pin-pepper",
		Discord:             discord.NewFake("https://app.example/auth/discord/callback"),
		DiscordClientSecret: "test-discord-client-secret",
	}
	for name, remove := range map[string]func(*identity.Deps){
		"pool":        func(d *identity.Deps) { d.Pool = nil },
		"transaction": func(d *identity.Deps) { d.Tx = nil },
		"clock":       func(d *identity.Deps) { d.Clock = nil },
		"broadcast":   func(d *identity.Deps) { d.Sessions = nil },
		"outbox":      func(d *identity.Deps) { d.Outbox = nil },
		"pin-pepper":  func(d *identity.Deps) { d.PINPepper = "" },
		"discord":     func(d *identity.Deps) { d.Discord = nil },
		"oauth-state": func(d *identity.Deps) { d.DiscordClientSecret = "" },
	} {
		t.Run(name, func(t *testing.T) {
			incomplete := deps
			remove(&incomplete)
			m := identity.New(incomplete)
			m.Wire(g, p, msg, mod)
			require.Error(t, m.Validate())
		})
	}

	m := identity.New(deps)
	require.Error(t, m.Validate())
	m.Wire(g, p, msg, mod)
	require.NoError(t, m.Validate())
	require.Panics(t, func() { m.Wire(nil, p, msg, mod) })
	require.Panics(t, func() { m.Wire(g, nil, msg, mod) })
	require.Panics(t, func() { m.Wire(g, p, nil, mod) })
	require.Panics(t, func() { m.Wire(g, p, msg, nil) })
}
