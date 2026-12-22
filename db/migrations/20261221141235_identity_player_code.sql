-- 用途：玩家代碼只在會員角色填寫後占用，停用仍保留；訪客與尚未補填的舊角色使用 NULL。

-- +goose Up
ALTER TABLE identity.characters
    ADD COLUMN player_code text COLLATE "C",
    ADD CONSTRAINT characters_player_code_ck CHECK (player_code ~ '^[A-Z0-9]{6,8}$');

CREATE UNIQUE INDEX characters_player_code_uq ON identity.characters (player_code)
    WHERE player_code IS NOT NULL;

-- +goose Down
-- 先擋住寫入，避免檢查後到移除欄位之間有新代碼遺失。
LOCK TABLE identity.characters IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM identity.characters WHERE player_code IS NOT NULL) THEN
        RAISE EXCEPTION '仍有角色使用玩家代碼，無法降版';
    END IF;
END
$$;
-- +goose StatementEnd
ALTER TABLE identity.characters DROP COLUMN player_code;
