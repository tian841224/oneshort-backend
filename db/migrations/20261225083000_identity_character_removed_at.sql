-- 用途：區分角色「已停用」與「已刪除」。既有資料不回填，維持為已停用。

-- +goose Up
ALTER TABLE identity.characters
    ADD COLUMN removed_at timestamptz,
    ADD CONSTRAINT characters_removed_at_ck CHECK (
        removed_at IS NULL OR (deleted_at IS NOT NULL AND player_code IS NULL AND NOT is_primary)
    );

-- +goose Down
-- 先擋住寫入，避免檢查後到移除欄位之間有新刪除紀錄遺失。
LOCK TABLE identity.characters IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM identity.characters WHERE removed_at IS NOT NULL) THEN
        RAISE EXCEPTION '仍有已刪除的角色紀錄，無法降版';
    END IF;
END
$$;
-- +goose StatementEnd
ALTER TABLE identity.characters DROP COLUMN removed_at;
