-- 用途：歷史資料只保留七天，補上每日清理條件需要的部分索引。

-- +goose NO TRANSACTION
-- +goose Up
-- 中途失敗的 CONCURRENTLY 會留下 INVALID 索引，IF NOT EXISTS 會略過它，所以先刪再建。
DROP INDEX CONCURRENTLY IF EXISTS party.parties_closed_at_idx;
DROP INDEX CONCURRENTLY IF EXISTS guild.guild_match_runs_retention_idx;
DROP INDEX CONCURRENTLY IF EXISTS identity.bans_lifted_at_idx;
DROP INDEX CONCURRENTLY IF EXISTS identity.bans_banned_until_idx;
DROP INDEX CONCURRENTLY IF EXISTS platform.job_runs_finished_at_idx;
CREATE INDEX CONCURRENTLY parties_closed_at_idx ON party.parties (closed_at, id) WHERE status = 'CLOSED';
-- 草案與取消紀錄依週期起點清理；已生成的紀錄以沒有隊伍對照為條件，不需要這個索引。
CREATE INDEX CONCURRENTLY guild_match_runs_retention_idx ON guild.guild_match_runs (cycle_start) WHERE status <> 'GENERATED';
CREATE INDEX CONCURRENTLY bans_lifted_at_idx ON identity.bans (lifted_at) WHERE lifted_at IS NOT NULL;
CREATE INDEX CONCURRENTLY bans_banned_until_idx ON identity.bans (banned_until) WHERE lifted_at IS NULL AND banned_until IS NOT NULL;
CREATE INDEX CONCURRENTLY job_runs_finished_at_idx ON platform.job_runs (finished_at) WHERE status <> 'RUNNING';

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS platform.job_runs_finished_at_idx;
DROP INDEX CONCURRENTLY IF EXISTS identity.bans_banned_until_idx;
DROP INDEX CONCURRENTLY IF EXISTS identity.bans_lifted_at_idx;
DROP INDEX CONCURRENTLY IF EXISTS guild.guild_match_runs_retention_idx;
DROP INDEX CONCURRENTLY IF EXISTS party.parties_closed_at_idx;
