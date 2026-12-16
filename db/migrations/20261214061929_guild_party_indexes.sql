-- 用途：統一成員參與期間，支援公會列表分頁及公開與公會隊伍的閒置掃描。

-- +goose Up
CREATE INDEX parties_guild_list_idx ON party.parties (guild_id, created_at DESC, id DESC)
WHERE guild_id IS NOT NULL;
CREATE INDEX parties_guild_status_idx ON party.parties (guild_id, status, created_at DESC, id DESC)
WHERE guild_id IS NOT NULL;
DROP INDEX party.parties_guild_id_idx;
DROP INDEX party.parties_lifecycle_idx;
CREATE INDEX parties_lifecycle_idx ON party.parties (status, last_activity_at, id)
WHERE status IN ('RECRUITING', 'ACTIVE', 'HIDDEN')
    AND (hidden_reason IS NULL OR hidden_reason = 'IDLE');

-- 舊資料可能在關團後仍保留未結束的席位。讀取時以關團時間為終點，不改寫原紀錄。
CREATE VIEW party.member_periods_v AS
SELECT m.id, m.party_id, m.slot_id, m.character_id, m.role, m.placeholder_label, m.joined_at,
       COALESCE(m.left_at, p.closed_at)::timestamptz AS left_at,
       CASE WHEN m.left_at IS NULL AND p.closed_at IS NOT NULL THEN 'PARTY_CLOSED'
            ELSE m.leave_reason END::text AS leave_reason,
       m.left_revision, m.member_count_at_leave, m.quick_password_verified, m.chat_after_id
FROM party.party_members AS m
JOIN party.parties AS p ON p.id = m.party_id
WHERE p.closed_at IS NULL OR m.left_at IS NOT NULL OR m.joined_at <= p.closed_at;

-- +goose Down
DROP VIEW party.member_periods_v;
DROP INDEX party.parties_lifecycle_idx;
CREATE INDEX parties_lifecycle_idx ON party.parties (status, last_activity_at, id)
WHERE scope = 'PUBLIC' AND status IN ('RECRUITING', 'ACTIVE', 'HIDDEN')
    AND (hidden_reason IS NULL OR hidden_reason = 'IDLE');
CREATE INDEX parties_guild_id_idx ON party.parties (guild_id) WHERE guild_id IS NOT NULL;
DROP INDEX party.parties_guild_status_idx;
DROP INDEX party.parties_guild_list_idx;
