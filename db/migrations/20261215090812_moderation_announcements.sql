-- 用途：儲存系統公告與跑馬燈，限制同時啟用的跑馬燈，保留示範公告的建立紀錄。

-- +goose Up
CREATE SCHEMA moderation;

CREATE TABLE moderation.announcements (
    id         uuid        NOT NULL,
    content    text        NOT NULL,
    pinned     boolean     NOT NULL DEFAULT false,
    active     boolean     NOT NULL DEFAULT true,
    created_by uuid,
    created_at timestamptz NOT NULL,
    CONSTRAINT announcements_pk PRIMARY KEY (id),
    CONSTRAINT announcements_created_by_fk FOREIGN KEY (created_by) REFERENCES identity.accounts (id) ON DELETE SET NULL,
    CONSTRAINT announcements_content_ck CHECK (
        char_length(content) BETWEEN 1 AND 4000
        AND btrim(content, U&'\0009\000A\000B\000C\000D\0020\0085\00A0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000') <> ''
    )
);

CREATE INDEX announcements_pinned_idx ON moderation.announcements (created_at DESC, id DESC) WHERE active AND pinned;
CREATE INDEX announcements_active_idx ON moderation.announcements (created_at DESC, id DESC) WHERE active;
CREATE INDEX announcements_all_idx ON moderation.announcements (created_at DESC, id DESC);
CREATE INDEX announcements_created_by_idx ON moderation.announcements (created_by) WHERE created_by IS NOT NULL;

CREATE TABLE moderation.notices (
    id         uuid        NOT NULL,
    content    text        NOT NULL,
    active     boolean     NOT NULL DEFAULT true,
    created_by uuid,
    created_at timestamptz NOT NULL,
    CONSTRAINT notices_pk PRIMARY KEY (id),
    CONSTRAINT notices_created_by_fk FOREIGN KEY (created_by) REFERENCES identity.accounts (id) ON DELETE SET NULL,
    CONSTRAINT notices_content_ck CHECK (
        char_length(content) BETWEEN 1 AND 240
        AND btrim(content, U&'\0009\000A\000B\000C\000D\0020\0085\00A0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000') <> ''
    )
);

CREATE UNIQUE INDEX notices_active_uq ON moderation.notices (active) WHERE active;
CREATE INDEX notices_created_by_idx ON moderation.notices (created_by) WHERE created_by IS NOT NULL;

-- 刪除公告後仍須知道曾初始化過，避免部署重跑示範資料時復原已刪除的內容。
CREATE TABLE moderation.demo_announcement_seed (
    singleton boolean NOT NULL,
    CONSTRAINT demo_announcement_seed_pk PRIMARY KEY (singleton),
    CONSTRAINT demo_announcement_seed_singleton_ck CHECK (singleton)
);

-- +goose Down
DROP TABLE moderation.demo_announcement_seed;
DROP TABLE moderation.notices;
DROP TABLE moderation.announcements;
DROP SCHEMA moderation;
