-- 用途：移除只供已停用的封禁、已關閉隊伍與配對紀錄清理使用的部分索引。

-- +goose NO TRANSACTION
-- +goose Up
DROP INDEX CONCURRENTLY IF EXISTS party.parties_closed_at_idx;
DROP INDEX CONCURRENTLY IF EXISTS guild.guild_match_runs_retention_idx;
DROP INDEX CONCURRENTLY IF EXISTS identity.bans_lifted_at_idx;
DROP INDEX CONCURRENTLY IF EXISTS identity.bans_banned_until_idx;

-- +goose Down
-- 中途失敗的 CONCURRENTLY 會留下 INVALID 索引，所以先刪再建。
DROP INDEX CONCURRENTLY IF EXISTS party.parties_closed_at_idx;
DROP INDEX CONCURRENTLY IF EXISTS guild.guild_match_runs_retention_idx;
DROP INDEX CONCURRENTLY IF EXISTS identity.bans_lifted_at_idx;
DROP INDEX CONCURRENTLY IF EXISTS identity.bans_banned_until_idx;
CREATE INDEX CONCURRENTLY parties_closed_at_idx ON party.parties (closed_at, id) WHERE status = 'CLOSED';
CREATE INDEX CONCURRENTLY guild_match_runs_retention_idx ON guild.guild_match_runs (cycle_start) WHERE status <> 'GENERATED';
CREATE INDEX CONCURRENTLY bans_lifted_at_idx ON identity.bans (lifted_at) WHERE lifted_at IS NOT NULL;
CREATE INDEX CONCURRENTLY bans_banned_until_idx ON identity.bans (banned_until) WHERE lifted_at IS NULL AND banned_until IS NOT NULL;
