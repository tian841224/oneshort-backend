-- 用途：儲存公會公告，依公會及建立順序讀取近期公告，作者帳號刪除時保留內文。

-- +goose Up
CREATE TABLE guild.guild_announcements (
    id                uuid        NOT NULL,
    guild_id          uuid        NOT NULL,
    title             text        NOT NULL,
    body_html         text        NOT NULL,
    pinned            boolean     NOT NULL DEFAULT false,
    author_account_id uuid,
    created_at        timestamptz NOT NULL,
    updated_at        timestamptz NOT NULL,
    CONSTRAINT guild_announcements_pk PRIMARY KEY (id),
    CONSTRAINT guild_announcements_guild_id_fk FOREIGN KEY (guild_id) REFERENCES guild.guilds (id) ON DELETE CASCADE,
    CONSTRAINT guild_announcements_author_account_id_fk FOREIGN KEY (author_account_id) REFERENCES identity.accounts (id) ON DELETE SET NULL,
    CONSTRAINT guild_announcements_title_ck CHECK (
        char_length(title) BETWEEN 1 AND 128
        AND btrim(title, U&'\0009\000A\000B\000C\000D\0020\0085\00A0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000') <> ''
    ),
    CONSTRAINT guild_announcements_body_html_ck CHECK (char_length(body_html) BETWEEN 1 AND 20000),
    CONSTRAINT guild_announcements_updated_at_ck CHECK (updated_at >= created_at)
);
CREATE INDEX guild_announcements_list_idx ON guild.guild_announcements (guild_id, created_at DESC, id DESC);
CREATE INDEX guild_announcements_author_account_id_idx ON guild.guild_announcements (author_account_id)
    WHERE author_account_id IS NOT NULL;

-- +goose Down
DROP TABLE guild.guild_announcements;
