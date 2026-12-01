// Package migrations embeds the goose SQL migrations.
//
// File naming: <UTC timestamp YYYYMMDDHHMMSS>_<snake_case_description>.sql (goose timestamp
// versions avoid collisions between parallel branches). Every file has +goose Up and
// +goose Down sections; merged files are never edited (docs/framework/04 §3).
package migrations

import "embed"

// FS holds every *.sql migration in this directory.
//
//go:embed *.sql
var FS embed.FS
