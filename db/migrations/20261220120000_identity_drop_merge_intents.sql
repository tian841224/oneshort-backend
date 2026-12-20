-- 用途：帳號合併已移除，刪除一次性合併確認 token 表。

-- +goose Up
DROP TABLE identity.merge_intents;

-- +goose Down
CREATE TABLE identity.merge_intents (
    token_hash        bytea       NOT NULL,
    source_account_id uuid        NOT NULL,
    target_account_id uuid        NOT NULL,
    expires_at        timestamptz NOT NULL,
    CONSTRAINT merge_intents_pk PRIMARY KEY (token_hash),
    CONSTRAINT merge_intents_source_account_id_fk FOREIGN KEY (source_account_id) REFERENCES identity.accounts (id) ON DELETE CASCADE,
    CONSTRAINT merge_intents_target_account_id_fk FOREIGN KEY (target_account_id) REFERENCES identity.accounts (id) ON DELETE CASCADE,
    CONSTRAINT merge_intents_token_hash_ck CHECK (octet_length(token_hash) = 32),
    CONSTRAINT merge_intents_accounts_ck CHECK (source_account_id <> target_account_id)
);

CREATE INDEX merge_intents_expires_at_idx ON identity.merge_intents (expires_at);

CREATE INDEX merge_intents_source_account_id_idx
    ON identity.merge_intents (source_account_id);

CREATE INDEX merge_intents_target_account_id_idx
    ON identity.merge_intents (target_account_id);
