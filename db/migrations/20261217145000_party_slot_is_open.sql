-- 用途：為隊伍席位新增單一位置招募開關（is_open），保留席位順序與條件而不刪除席位。

-- +goose Up
ALTER TABLE party.party_slots
    ADD COLUMN is_open boolean NOT NULL DEFAULT true;
ALTER TABLE party.party_slots
    ALTER COLUMN is_open DROP DEFAULT;

-- +goose Down
ALTER TABLE party.party_slots
    DROP COLUMN is_open;
