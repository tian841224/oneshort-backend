// 用途：session 撤銷廣播的單元測試，驗證本實例的 WebSocket 連線不必等控制頻道發布成功就會關閉。

package app

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type fakeRemoteSessions struct {
	revoked     []uuid.UUID
	invalidated []uuid.UUID
	err         error
}

func (f *fakeRemoteSessions) PublishSessionRevoked(_ context.Context, id uuid.UUID) error {
	f.revoked = append(f.revoked, id)
	return f.err
}

func (f *fakeRemoteSessions) PublishAccountSessionsInvalidated(_ context.Context, id uuid.UUID) error {
	f.invalidated = append(f.invalidated, id)
	return f.err
}

type fakeLocalSessions struct{ closed []uuid.UUID }

func (f *fakeLocalSessions) CloseSession(id uuid.UUID) { f.closed = append(f.closed, id) }

func TestSessionBroadcaster_ClosesLocalConnectionsEvenWhenPublishFails(t *testing.T) {
	remote := &fakeRemoteSessions{err: errors.New("redis 無法連線")}
	local := &fakeLocalSessions{}
	b := sessionBroadcaster{remote: remote, local: func() localSessions { return local }}
	id := uuid.New()

	err := b.PublishSessionRevoked(t.Context(), id)

	require.Error(t, err)
	require.Equal(t, []uuid.UUID{id}, local.closed)
	require.Equal(t, []uuid.UUID{id}, remote.revoked)
}

func TestSessionBroadcaster_WithoutGatewayOnlyPublishes(t *testing.T) {
	remote := &fakeRemoteSessions{}
	b := sessionBroadcaster{remote: remote, local: func() localSessions { return nil }}
	account := uuid.New()

	require.NoError(t, b.PublishSessionRevoked(t.Context(), uuid.New()))
	require.NoError(t, b.PublishAccountSessionsInvalidated(t.Context(), account))
	require.Len(t, remote.revoked, 1)
	require.Equal(t, []uuid.UUID{account}, remote.invalidated)
}
