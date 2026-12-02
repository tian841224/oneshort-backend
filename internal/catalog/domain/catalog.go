// Package domain holds catalog's business rules. catalog is read-only reference data, so
// its types are plain values with exported fields; modules with invariants model
// aggregates with unexported fields instead (docs/framework/03 §2.2).
package domain

import (
	"fmt"
	"regexp"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-server/internal/platform/apperr"
)

// RaidTargetKind is BOSS or GROUP.
type RaidTargetKind string

const (
	RaidTargetBoss  RaidTargetKind = "BOSS"
	RaidTargetGroup RaidTargetKind = "GROUP"
)

// Valid reports whether k is a known kind.
func (k RaidTargetKind) Valid() bool { return k == RaidTargetBoss || k == RaidTargetGroup }

// ParseRaidTargetKind converts external input. app calls it; httpapi passes raw strings
// and never imports domain.
func ParseRaidTargetKind(s string) (RaidTargetKind, error) {
	k := RaidTargetKind(s)
	if !k.Valid() {
		return "", ErrRaidTargetKindInvalid
	}
	return k, nil
}

// Map is a game map (TRAINING party target). ID is catalog-assigned and stable;
// GameMapID is the in-game id, which the source data does not keep unique.
type Map struct {
	ID        int32
	GameMapID int32
	Code      string
	Region    string
	Name      string
	IsHidden  bool
	SortOrder int32
}

// RaidTarget is a BOSS or GROUP party target.
type RaidTarget struct {
	ID        uuid.UUID
	Kind      RaidTargetKind
	Name      string
	IsEnabled bool
	SortOrder int16
}

// JobClass is a game job class.
type JobClass struct {
	ID   int16
	Name string
}

// Seed is the full reference data set written by seed-catalog.
type Seed struct {
	JobClasses  []JobClass
	Maps        []Map
	RaidTargets []RaidTarget
}

// Length limits (characters) shared with the CHECK constraints of the baseline migration.
const (
	maxJobClassName = 32
	maxMapText      = 64
	maxTargetName   = 64
)

var mapCode = regexp.MustCompile(`^[0-9]{5}$`)

// Validate checks every invariant before anything is written, so a bad file can never
// leave the catalog half-updated.
func (s Seed) Validate() error {
	var fields []apperr.FieldError
	bad := func(field, format string, args ...any) {
		fields = append(fields, apperr.FieldError{Field: field, Code: ErrSeedInvalid.Code, Message: fmt.Sprintf(format, args...)})
	}
	textOK := func(v string, maxLen int) bool {
		n := utf8.RuneCountInString(v)
		return n >= 1 && n <= maxLen
	}

	jobIDs := map[int16]bool{}
	for i, j := range s.JobClasses {
		f := fmt.Sprintf("job_classes[%d]", i)
		if jobIDs[j.ID] {
			bad(f, "duplicate id %d", j.ID)
		}
		jobIDs[j.ID] = true
		if !textOK(j.Name, maxJobClassName) {
			bad(f, "name must be 1-%d characters", maxJobClassName)
		}
	}

	mapIDs, codes := map[int32]bool{}, map[string]bool{}
	for i, m := range s.Maps {
		f := fmt.Sprintf("maps[%d]", i)
		if mapIDs[m.ID] {
			bad(f, "duplicate id %d", m.ID)
		}
		mapIDs[m.ID] = true
		if !mapCode.MatchString(m.Code) {
			bad(f, "code %q must be 5 digits", m.Code)
		}
		if codes[m.Code] {
			bad(f, "duplicate code %s", m.Code)
		}
		codes[m.Code] = true
		if !textOK(m.Region, maxMapText) || !textOK(m.Name, maxMapText) {
			bad(f, "region and name must be 1-%d characters", maxMapText)
		}
	}

	targetIDs, names := map[uuid.UUID]bool{}, map[string]bool{}
	for i, t := range s.RaidTargets {
		f := fmt.Sprintf("raid_targets[%d]", i)
		if t.ID == uuid.Nil || targetIDs[t.ID] {
			bad(f, "id must be a unique non-nil UUID")
		}
		targetIDs[t.ID] = true
		if !t.Kind.Valid() {
			bad(f, "kind %q must be BOSS or GROUP", t.Kind)
		}
		if names[t.Name] {
			bad(f, "duplicate name %s", t.Name)
		}
		names[t.Name] = true
		if !textOK(t.Name, maxTargetName) {
			bad(f, "name must be 1-%d characters", maxTargetName)
		}
	}

	if len(fields) > 0 {
		return ErrSeedInvalid.WithFields(fields...)
	}
	return nil
}
