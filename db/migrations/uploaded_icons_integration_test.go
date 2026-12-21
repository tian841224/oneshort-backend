//go:build integration

// 用途：圖示表的容量與格式約束，及有上傳資料時的降版保護。
package migrations_test

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

func TestUploadedIconsMigration(t *testing.T) {
	const before = 20261221110000
	const insertCharacterIcon = `INSERT INTO identity.character_icons (character_id,content_type,data) VALUES ($1,$2,$3)`
	const insertGuildIcon = `INSERT INTO guild.guild_icons (guild_id,content_type,data) VALUES ($1,$2,$3)`
	for _, owner := range []string{"character", "guild"} {
		t.Run(owner, func(t *testing.T) {
			ctx := t.Context()
			pool := identityDB(t)
			migrator, err := db.NewMigrator(pool)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, migrator.Close()) })
			require.NoError(t, migrator.DownTo(ctx, before))
			require.NoError(t, migrator.Up(ctx))
			for _, tc := range []struct {
				mime       string
				size       int
				constraint string
			}{
				{"image/svg+xml", 1, "content_type_ck"},
				{"image/png", 0, "data_ck"},
				{"image/png", 524289, "data_ck"},
			} {
				err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
					if owner == "guild" {
						return exec(tx, insertGuildIcon, mustGuild(t, tx, nil), tc.mime, make([]byte, tc.size))
					}
					return exec(tx, insertCharacterIcon, f.memberChar, tc.mime, make([]byte, tc.size))
				})
				require.True(t, db.IsCheckViolation(err, owner+"_icons_"+tc.constraint), "%v", err)
			}
			err = inTx(t, pool, func(tx pgx.Tx, f fixture) error {
				data := make([]byte, 524288)
				if owner == "guild" {
					mustExec(t, tx, insertGuildIcon, mustGuild(t, tx, nil), "image/png", data)
				} else {
					mustExec(t, tx, insertCharacterIcon, f.memberChar, "image/png", data)
				}
				return tx.Commit(ctx)
			})
			require.NoError(t, err)
			require.ErrorContains(t, migrator.DownTo(ctx, before), "uploaded icons still exist")
			var characters, guilds int
			require.NoError(t, pool.QueryRow(ctx, `SELECT
            (SELECT count(*) FROM identity.character_icons WHERE octet_length(data)=524288),
            (SELECT count(*) FROM guild.guild_icons WHERE octet_length(data)=524288)`).Scan(&characters, &guilds))
			require.Equal(t, 1, characters+guilds)
		})
	}
}
