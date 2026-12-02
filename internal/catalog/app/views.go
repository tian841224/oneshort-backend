package app

import "github.com/google/uuid"

// Views shared by several use cases live here; a view used by one use case lives in
// that use case's file.

// MapView is a map as shown to clients.
type MapView struct {
	ID     int32
	Code   string
	Region string
	Name   string
}

// RaidTargetView is a BOSS/GROUP target as shown to clients.
type RaidTargetView struct {
	ID        uuid.UUID
	Kind      string
	Name      string
	SortOrder int16
}

// JobClassView is a job class as shown to clients.
type JobClassView struct {
	ID   int16
	Name string
}
