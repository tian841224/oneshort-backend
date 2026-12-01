// Package catalogdata embeds the reference data written by `oneshort seed-catalog`.
//
// Files: job_classes.json, maps.json, raid_targets.json. Seeding is an idempotent
// upsert and never deletes: to retire an entry, set is_hidden / is_enabled instead of
// removing it. raid_targets ids are fixed UUIDs (other tables reference them).
package catalogdata

import "embed"

// FS holds the JSON files.
//
//go:embed *.json
var FS embed.FS
