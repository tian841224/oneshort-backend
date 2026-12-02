package app_test

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-server/internal/catalog/app"
	"github.com/tian841224/oneshort-server/internal/catalog/domain"
	"github.com/tian841224/oneshort-server/internal/testkit"
)

// Unit tests: business branches with a fake store, no database (docs/framework/08 §1).
// Query use cases never open a transaction, so pool and tx can be nil.
func newUnitService(store *fakeStore) *app.Service {
	return app.NewService(nil, nil, store, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestListRaidTargets_FiltersByKind(t *testing.T) {
	store := &fakeStore{targets: []domain.RaidTarget{
		{ID: uuid.New(), Kind: domain.RaidTargetBoss, Name: "A", IsEnabled: true, SortOrder: 1},
		{ID: uuid.New(), Kind: domain.RaidTargetGroup, Name: "B", IsEnabled: true, SortOrder: 2},
		{ID: uuid.New(), Kind: domain.RaidTargetBoss, Name: "C", IsEnabled: false, SortOrder: 3},
	}}
	svc := newUnitService(store)
	boss := "BOSS"

	got, err := svc.ListRaidTargets(context.Background(), app.ListRaidTargetsInput{Kind: &boss})

	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "A", got[0].Name)
}

func TestListRaidTargets_RejectsUnknownKind(t *testing.T) {
	svc := newUnitService(&fakeStore{})
	bad := "RAID"

	_, err := svc.ListRaidTargets(context.Background(), app.ListRaidTargetsInput{Kind: &bad})

	testkit.RequireCode(t, err, domain.ErrRaidTargetKindInvalid.Code)
}
