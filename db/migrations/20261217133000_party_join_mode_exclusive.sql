-- 用途：一般與快速隊伍一律禁止密碼與審核並存，改由單一約束表達加入方式三選一。

-- +goose Up
ALTER TABLE party.parties
    DROP CONSTRAINT parties_quick_auth_ck,
    ADD CONSTRAINT parties_join_mode_ck CHECK (NOT (requires_password AND requires_approval));

-- +goose Down
ALTER TABLE party.parties
    DROP CONSTRAINT parties_join_mode_ck,
    ADD CONSTRAINT parties_quick_auth_ck CHECK (NOT (kind = 'QUICK' AND requires_password AND requires_approval));
