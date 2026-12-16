-- 用途：為 identity 排程清理查詢建立所需索引，加速訪客過期掃描、訪客清除、過期或撤銷 session 清除與合併憑證清除。

-- +goose Up
CREATE INDEX accounts_active_guests_idx ON identity.accounts (id)
    WHERE kind = 'GUEST' AND guest_expired_at IS NULL;

CREATE INDEX accounts_expired_guests_idx ON identity.accounts (id)
    WHERE kind = 'GUEST' AND guest_expired_at IS NOT NULL;

CREATE INDEX sessions_expires_at_idx ON identity.sessions (expires_at);

CREATE INDEX sessions_revoked_at_idx ON identity.sessions (revoked_at)
    WHERE revoked_at IS NOT NULL;

CREATE INDEX merge_intents_expires_at_idx ON identity.merge_intents (expires_at);

-- +goose Down
DROP INDEX identity.merge_intents_expires_at_idx;
DROP INDEX identity.sessions_revoked_at_idx;
DROP INDEX identity.sessions_expires_at_idx;
DROP INDEX identity.accounts_expired_guests_idx;
DROP INDEX identity.accounts_active_guests_idx;
