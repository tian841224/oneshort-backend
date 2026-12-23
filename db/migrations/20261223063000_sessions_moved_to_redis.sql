-- 用途：登入 session 改存 Redis，移除資料表。套用後所有人都須重新登入，待確認的 Discord 升級也須重新授權。
-- +goose Up
DELETE FROM identity.pending_discord_upgrades;
ALTER TABLE identity.pending_discord_upgrades DROP CONSTRAINT pending_discord_upgrades_session_id_fk;
DROP TABLE identity.sessions;

-- +goose Down
-- 只還原結構。Redis 內的 session 不搬回資料庫，降版後同樣須重新登入。
CREATE TABLE identity.sessions (
    id                   uuid        NOT NULL,
    token_hash           bytea       NOT NULL,
    account_id           uuid        NOT NULL,
    current_character_id uuid,
    created_at           timestamptz NOT NULL,
    last_seen_at         timestamptz NOT NULL,
    expires_at           timestamptz NOT NULL,
    absolute_expires_at  timestamptz,
    revoked_at           timestamptz,
    user_agent           text,
    ip                   inet,
    CONSTRAINT sessions_pk PRIMARY KEY (id),
    CONSTRAINT sessions_token_hash_uq UNIQUE (token_hash),
    CONSTRAINT sessions_account_id_fk FOREIGN KEY (account_id) REFERENCES identity.accounts (id) ON DELETE CASCADE,
    CONSTRAINT sessions_current_character_id_fk FOREIGN KEY (current_character_id) REFERENCES identity.characters (id) ON DELETE SET NULL,
    CONSTRAINT sessions_token_hash_ck CHECK (octet_length(token_hash) = 32),
    CONSTRAINT sessions_expires_at_ck CHECK (
        absolute_expires_at IS NULL OR expires_at <= absolute_expires_at
    ),
    CONSTRAINT sessions_user_agent_ck CHECK (char_length(user_agent) <= 512)
);
CREATE INDEX sessions_account_id_idx ON identity.sessions (account_id);
CREATE INDEX sessions_expires_at_idx ON identity.sessions (expires_at);
CREATE INDEX sessions_revoked_at_idx ON identity.sessions (revoked_at)
    WHERE revoked_at IS NOT NULL;
CREATE INDEX sessions_current_character_id_idx ON identity.sessions (current_character_id)
    WHERE current_character_id IS NOT NULL;

DELETE FROM identity.pending_discord_upgrades;
ALTER TABLE identity.pending_discord_upgrades
    ADD CONSTRAINT pending_discord_upgrades_session_id_fk FOREIGN KEY (session_id) REFERENCES identity.sessions (id) ON DELETE CASCADE;
