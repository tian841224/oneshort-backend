-- 用途：限制封禁理由，支援跨狀態管理清單依建立時間分頁。

-- +goose Up
ALTER TABLE identity.bans ADD CONSTRAINT bans_reason_ck CHECK (
    reason IS NULL OR (
        char_length(reason) BETWEEN 1 AND 500
        AND btrim(reason, U&'\0009\000A\000B\000C\000D\0020\0085\00A0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000') <> ''
    )
);

CREATE INDEX bans_created_idx ON identity.bans (created_at DESC, id DESC);
CREATE INDEX parties_admin_list_idx ON party.parties (created_at DESC, id DESC);
CREATE INDEX guilds_admin_list_idx ON guild.guilds (created_at DESC, id DESC);

-- +goose Down
DROP INDEX guild.guilds_admin_list_idx;
DROP INDEX party.parties_admin_list_idx;
DROP INDEX identity.bans_created_idx;
ALTER TABLE identity.bans DROP CONSTRAINT bans_reason_ck;
