//go:build integration

// 用途：透過 session 切換驗證本機撤銷和控制頻道廣播，以及未建立 Gateway 時的行為。

package identity_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

type failingSessionPublisher struct {
	recordingBroadcaster
	err      error
	onRevoke func()
}

func (f *failingSessionPublisher) PublishSessionRevoked(ctx context.Context, id uuid.UUID) error {
	if f.onRevoke != nil {
		f.onRevoke()
	}
	if err := f.recordingBroadcaster.PublishSessionRevoked(ctx, id); err != nil {
		return err
	}
	return f.err
}

func newSessionModule(t *testing.T, remote identity.SessionBroadcaster, closeLocal func(uuid.UUID)) (*identity.Module, *bytes.Buffer, *db.Pool) {
	t.Helper()
	pool := newDB(t)
	tx := db.NewRunner(pool, db.Hooks{})
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	rdb := testkit.NewRedis(t)
	return identity.New(identity.Deps{
		Pool: pool, Tx: tx, Redis: rdb, Clock: testkit.NewClock(), Logger: logger, PINPepper: "test-pin-pepper",
		PINThrottlePrefix: uniqueThrottlePrefix(t, rdb),
		Sessions:          remote, CloseLocalSession: closeLocal, AllowDevSessions: true,
	}), &logs, pool
}

func loginSession(t *testing.T, m *identity.Module) (string, principal.Principal) {
	t.Helper()
	res, err := m.CreateDevSession(t.Context(), principal.Principal{}, identity.CreateDevSessionInput{AccountName: "LOCAL1"})
	require.NoError(t, err)
	p, err := m.Resolve(t.Context(), res.Token)
	require.NoError(t, err)
	require.True(t, p.HasSession())
	return res.Token, p
}

func TestSessionBroadcaster_ClosesLocalConnectionsEvenWhenPublishFails(t *testing.T) {
	remote := &failingSessionPublisher{err: errors.New("redis 無法連線")}
	var closed []uuid.UUID
	m, logs, _ := newSessionModule(t, remote, func(id uuid.UUID) { closed = append(closed, id) })
	token, p := loginSession(t, m)

	require.NoError(t, m.Logout(t.Context(), token))
	require.Contains(t, logs.String(), remote.err.Error())
	require.Equal(t, []uuid.UUID{p.SessionID}, closed)
	require.Equal(t, []uuid.UUID{p.SessionID}, remote.sessions())
}

func TestSessionBroadcaster_WithoutGatewayOnlyPublishes(t *testing.T) {
	remote := &recordingBroadcaster{}
	m, _, _ := newSessionModule(t, remote, nil)
	_, p := loginSession(t, m)
	_, err := m.CreateDevSession(t.Context(), p, identity.CreateDevSessionInput{AccountName: "LOCAL1"})
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{p.SessionID}, remote.sessions())
}

func TestSessionBroadcaster_AllLocalConnectionsCloseBeforePublishing(t *testing.T) {
	ctx := t.Context()
	var closed []uuid.UUID
	remote := &failingSessionPublisher{err: errors.New("redis 無法連線")}
	m, _, pool := newSessionModule(t, remote, func(id uuid.UUID) { closed = append(closed, id) })
	_, first := loginSession(t, m)
	_, second := loginSession(t, m)
	require.NotEqual(t, first.SessionID, second.SessionID)
	ids := []uuid.UUID{first.SessionID, second.SessionID}
	ip := netip.MustParseAddr("203.0.113.5")
	pin := "1234"
	remote.onRevoke = func() { require.ElementsMatch(t, ids, closed) }
	_, err := pool.Exec(ctx, `UPDATE identity.accounts SET pin_hash = NULL, account_name = NULL WHERE id = $1`, first.AccountID)
	require.NoError(t, err)
	changed, err := m.UpdatePIN(ctx, first, identity.UpdatePINInput{PIN: pin, AccountName: ptrStr("LOCAL1"), IP: ip})
	require.NoError(t, err)
	require.False(t, changed)
	require.Empty(t, closed)
	require.Empty(t, remote.sessions())

	changed, err = m.UpdatePIN(ctx, first, identity.UpdatePINInput{PIN: "5678", CurrentPIN: &pin, IP: ip})
	require.NoError(t, err)
	require.True(t, changed)
	require.ElementsMatch(t, ids, remote.sessions())
}
