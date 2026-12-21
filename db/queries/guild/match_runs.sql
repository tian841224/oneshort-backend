-- 用途：鎖定配對名冊、保存草案與建隊結果，並分頁查詢配對歷史和每週尚未處理的公會。

-- name: ListGuildsForWeeklyMatch :many
SELECT g.id
FROM guild.guilds AS g
WHERE g.is_active AND g.id > sqlc.arg(after_id)::uuid
  AND g.created_at <= sqlc.arg(scheduled_for)::timestamptz
  AND NOT EXISTS (
      SELECT 1 FROM guild.guild_match_runs AS r
      WHERE r.guild_id = g.id AND r.cycle_start = sqlc.arg(cycle_start)::timestamptz AND r.mode = 'SCHEDULED'
  )
ORDER BY g.id
LIMIT sqlc.arg(batch_size)::integer;

-- name: GetWeeklyMatchGuildForUpdate :one
SELECT require_discord
FROM guild.guilds
WHERE id = sqlc.arg(guild_id) AND is_active
FOR UPDATE SKIP LOCKED;

-- name: GetWeeklyMatchState :one
SELECT
    EXISTS (SELECT 1 FROM guild.guild_match_runs AS prior
            WHERE prior.guild_id = sqlc.arg(guild_id) AND prior.cycle_start = sqlc.arg(cycle_start) AND prior.mode = 'SCHEDULED') AS processed,
    EXISTS (SELECT 1 FROM guild.guild_match_runs AS active
            WHERE active.guild_id = sqlc.arg(guild_id) AND active.cycle_start = sqlc.arg(cycle_start) AND active.status IN ('DRAFT','GENERATED')) AS occupied;

-- name: ListWeeklyMatchKeys :many
SELECT c.id AS character_id, c.account_id
FROM guild.guild_member_preferences AS p
JOIN identity.character_profiles_v AS c ON c.id = p.character_id
JOIN guild.active_members_v AS gm ON gm.guild_id = p.guild_id AND gm.account_id = c.account_id
WHERE p.guild_id = sqlc.arg(guild_id) AND c.deleted_at IS NULL;

-- name: ListMatchRosterKeys :many
SELECT c.id AS character_id, c.account_id
FROM identity.character_profiles_v AS c
JOIN guild.active_members_v AS gm ON gm.account_id = c.account_id
WHERE gm.guild_id = sqlc.arg(guild_id) AND c.deleted_at IS NULL AND c.id = ANY(sqlc.arg(character_ids)::uuid[]);

-- name: FindMatchPlanForLock :one
-- 只預讀取得鎖所需的名冊。寫入前仍會重驗操作者的身分與職務。
SELECT r.plan
FROM guild.guild_match_runs AS r
JOIN guild.active_members_v AS gm ON gm.guild_id = r.guild_id
WHERE r.guild_id = sqlc.arg(guild_id) AND r.id = sqlc.arg(run_id) AND r.status = 'DRAFT'
  AND gm.account_id = sqlc.arg(account_id) AND gm.role IN ('LEADER', 'OFFICER');

-- name: FindCurrentMatchDraft :one
SELECT * FROM guild.guild_match_runs
WHERE guild_id = sqlc.arg(guild_id) AND cycle_start = sqlc.arg(cycle_start) AND status = 'DRAFT';

-- name: GetMatchRunForUpdate :one
SELECT * FROM guild.guild_match_runs
WHERE guild_id = sqlc.arg(guild_id) AND id = sqlc.arg(run_id)
FOR UPDATE;

-- name: CancelCurrentMatchDraft :exec
UPDATE guild.guild_match_runs SET status = 'CANCELLED', revision = revision + 1
WHERE guild_id = sqlc.arg(guild_id) AND cycle_start = sqlc.arg(cycle_start) AND status = 'DRAFT';

-- name: InsertMatchRun :one
INSERT INTO guild.guild_match_runs (id, guild_id, cycle_start, mode, status, plan, revision, created_by, created_at, generated_at)
VALUES (sqlc.arg(id), sqlc.arg(guild_id), sqlc.arg(cycle_start), sqlc.arg(mode), sqlc.arg(status), sqlc.arg(plan), 1,
        sqlc.narg(created_by), sqlc.arg(created_at), sqlc.narg(generated_at))
RETURNING *;

-- name: FinishMatchDraft :one
UPDATE guild.guild_match_runs
SET status = sqlc.arg(status), plan = sqlc.arg(plan), generated_at = sqlc.narg(generated_at), revision = revision + 1
WHERE guild_id = sqlc.arg(guild_id) AND id = sqlc.arg(run_id) AND status = 'DRAFT' AND revision = sqlc.arg(revision)
RETURNING *;

-- name: ListGeneratedMatchRuns :many
-- 隊伍關團滿保留期限後會連同對照被刪除，只回傳仍存在的隊伍及其在計畫中的位置。
SELECT r.id, r.cycle_start, r.mode, r.generated_at::timestamptz AS generated_at, r.plan,
       ARRAY(SELECT rp.party_id FROM guild.guild_match_run_parties AS rp
             WHERE rp.run_id = r.id ORDER BY rp.party_index)::uuid[] AS party_ids,
       ARRAY(SELECT rp.party_index FROM guild.guild_match_run_parties AS rp
             WHERE rp.run_id = r.id ORDER BY rp.party_index)::integer[] AS party_indexes
FROM guild.guild_match_runs AS r
WHERE r.guild_id = sqlc.arg(guild_id) AND r.status = 'GENERATED'
  AND (sqlc.narg(after_at)::timestamptz IS NULL OR (r.generated_at,r.id) < (sqlc.narg(after_at)::timestamptz,sqlc.narg(after_id)::uuid))
ORDER BY r.generated_at DESC, r.id DESC
LIMIT sqlc.arg(page_limit)::integer;

-- name: InsertMatchRunParties :execrows
-- 一次登記整批隊伍；草案已不是 GENERATED 時一筆都不寫，回傳 0。
INSERT INTO guild.guild_match_run_parties (run_id, party_index, party_id)
SELECT r.id, t.party_index, t.party_id
FROM guild.guild_match_runs AS r,
     (SELECT unnest(sqlc.arg(party_indexes)::integer[]) AS party_index, unnest(sqlc.arg(party_ids)::uuid[]) AS party_id) AS t
WHERE r.guild_id = sqlc.arg(guild_id) AND r.id = sqlc.arg(run_id) AND r.status = 'GENERATED';
