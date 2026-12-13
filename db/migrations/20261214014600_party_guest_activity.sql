-- 用途：列出訪客結束身分時要鎖定的隊伍，讓過期排程也能補處理尚未釋放的資格。

-- +goose Up
CREATE VIEW party.guest_activity_v AS
SELECT c.account_id, a.party_id
FROM identity.character_profiles_v AS c
CROSS JOIN LATERAL (
    SELECT party_id FROM party.party_members WHERE character_id = c.id AND left_at IS NULL
    UNION ALL
    SELECT party_id FROM party.party_applications WHERE character_id = c.id AND status = 'PENDING'
    UNION ALL
    SELECT party_id FROM party.party_visitors WHERE character_id = c.id
    UNION ALL
    SELECT party_id FROM party.party_password_grants WHERE account_id = c.account_id
) AS a
WHERE c.account_kind = 'GUEST';

-- +goose Down
DROP VIEW party.guest_activity_v;
