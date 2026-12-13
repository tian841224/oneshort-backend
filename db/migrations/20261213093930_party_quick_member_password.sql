-- 用途：入隊時保留快速隊伍的密碼驗證，離隊或房間改密碼時清除。
-- +goose Up
ALTER TABLE party.party_members
    ADD COLUMN quick_password_verified boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT party_members_quick_password_ck CHECK (
        NOT quick_password_verified OR (character_id IS NOT NULL AND left_at IS NULL)
    );

-- +goose Down
ALTER TABLE party.party_members DROP COLUMN quick_password_verified;
