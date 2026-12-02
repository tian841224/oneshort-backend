// Package catalog is the public contract of the catalog module (read-only reference
// data: maps, BOSS/GROUP targets, job classes). Other modules import only this package;
// the implementation is wired in internal/catalog/module.
package catalog

import (
	"context"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-server/internal/platform/db"
)

// API is everything catalog offers to other modules. Adding a method adds a cross-module
// contract: register it in docs/design/06 §1.
//
// Lookups follow the cross-module convention (docs/framework/03 §2.1):
// Find* returns (value, found, err) — absence is a normal result the caller turns into
// its own error; err is always an unexpected failure.
type API interface {
	FindRaidTarget(ctx context.Context, q db.Querier, id uuid.UUID) (RaidTarget, bool, error)
	FindRaidTargetByName(ctx context.Context, q db.Querier, name string) (RaidTarget, bool, error)
	FindMap(ctx context.Context, q db.Querier, id int32) (Map, bool, error)
	FindMapByName(ctx context.Context, q db.Querier, name string) (Map, bool, error)
	HasJobClass(ctx context.Context, q db.Querier, id int16) (bool, error)
}

// RaidTargetKind is BOSS or GROUP.
type RaidTargetKind string

const (
	RaidTargetBoss  RaidTargetKind = "BOSS"
	RaidTargetGroup RaidTargetKind = "GROUP"
)

// RaidTarget is a BOSS or GROUP party target.
type RaidTarget struct {
	ID        uuid.UUID
	Kind      RaidTargetKind
	Name      string
	IsEnabled bool
}

// Map is a TRAINING party target.
type Map struct {
	ID       int32
	Code     string
	Region   string
	Name     string
	IsHidden bool
}
