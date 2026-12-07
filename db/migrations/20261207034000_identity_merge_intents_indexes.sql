-- 用途：為 identity.merge_intents 的來源與目標帳號外鍵補上索引，
-- 避免刪除帳號（ON DELETE CASCADE）或合併後清理憑證時全表掃描。

-- +goose Up
CREATE INDEX merge_intents_source_account_id_idx
    ON identity.merge_intents (source_account_id);

CREATE INDEX merge_intents_target_account_id_idx
    ON identity.merge_intents (target_account_id);

-- +goose Down
DROP INDEX IF EXISTS identity.merge_intents_target_account_id_idx;
DROP INDEX IF EXISTS identity.merge_intents_source_account_id_idx;
