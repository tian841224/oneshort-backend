-- 用途：暫存已辨認但尚未由訪客確認的 Discord 身分。每個 session 僅允許最近一次授權。
-- +goose Up
CREATE TABLE identity.pending_discord_upgrades (
    session_id uuid NOT NULL,
    upgrade_id uuid NOT NULL,
    token_hash bytea NOT NULL,
    subject text NOT NULL,
    expires_at timestamptz NOT NULL,

    CONSTRAINT pending_discord_upgrades_pk PRIMARY KEY (session_id),
    CONSTRAINT pending_discord_upgrades_session_id_fk FOREIGN KEY (session_id) REFERENCES identity.sessions (id) ON DELETE CASCADE,
    CONSTRAINT pending_discord_upgrades_token_hash_ck CHECK (octet_length(token_hash) = 32),
    CONSTRAINT pending_discord_upgrades_subject_ck CHECK (subject <> '')
);

CREATE INDEX pending_discord_upgrades_expires_at_idx ON identity.pending_discord_upgrades (expires_at);

-- +goose Down
-- 尚未確認者可重新發起授權。
DROP TABLE identity.pending_discord_upgrades;
