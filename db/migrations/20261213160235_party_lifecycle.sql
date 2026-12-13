-- 用途：支援閒置隊伍分批掃描，提供訪客清除所需的隊伍關閉時間。

-- +goose Up
CREATE INDEX parties_lifecycle_idx ON party.parties (status, last_activity_at, id)
WHERE scope = 'PUBLIC' AND status IN ('RECRUITING', 'ACTIVE', 'HIDDEN')
    AND (hidden_reason IS NULL OR hidden_reason = 'IDLE');

CREATE VIEW party.character_participation_v AS
SELECT m.character_id, p.closed_at
FROM party.party_members AS m
JOIN party.parties AS p ON p.id = m.party_id
WHERE m.character_id IS NOT NULL;

-- +goose Down
DROP VIEW party.character_participation_v;
DROP INDEX party.parties_lifecycle_idx;
