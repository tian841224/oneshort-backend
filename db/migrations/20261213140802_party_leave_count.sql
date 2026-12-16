-- 用途：保留角色離隊當下的佔位總數與隊伍版本，區分時間相同的不同批次。
-- +goose Up
ALTER TABLE party.party_members
    ADD COLUMN member_count_at_leave smallint,
    ADD COLUMN left_revision bigint,
    ADD CONSTRAINT party_members_member_count_at_leave_ck CHECK (
        member_count_at_leave IS NULL
        OR (character_id IS NOT NULL AND left_at IS NOT NULL AND member_count_at_leave BETWEEN 1 AND 6)
    ),
    ADD CONSTRAINT party_members_left_revision_ck CHECK (
        (member_count_at_leave IS NULL) = (left_revision IS NULL)
        AND (left_revision IS NULL OR left_revision > 0)
    );

-- +goose Down
ALTER TABLE party.party_members
    DROP COLUMN left_revision,
    DROP COLUMN member_count_at_leave;
