-- 用途：保存問題回報與處理進度。清除訪客帳號時保留回報本身。

-- +goose Up
CREATE TABLE moderation.bug_reports (
    id                  uuid        NOT NULL,
    title               text        NOT NULL,
    description         text        NOT NULL,
    contact             text,
    status              text        NOT NULL DEFAULT 'OPEN',
    developer_reply     text,
    reporter_account_id uuid,
    created_at          timestamptz NOT NULL,
    updated_at          timestamptz NOT NULL,
    CONSTRAINT bug_reports_pk PRIMARY KEY (id),
    CONSTRAINT bug_reports_reporter_account_id_fk FOREIGN KEY (reporter_account_id) REFERENCES identity.accounts (id) ON DELETE SET NULL,
    CONSTRAINT bug_reports_status_ck CHECK (status IN ('OPEN', 'IN_PROGRESS', 'COMPLETED')),
    CONSTRAINT bug_reports_updated_at_ck CHECK (updated_at >= created_at),
    CONSTRAINT bug_reports_title_ck CHECK (
        char_length(title) BETWEEN 1 AND 128
        AND btrim(title, U&'\0009\000A\000B\000C\000D\0020\0085\00A0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000') <> ''
    ),
    CONSTRAINT bug_reports_description_ck CHECK (
        char_length(description) BETWEEN 1 AND 2000
        AND btrim(description, U&'\0009\000A\000B\000C\000D\0020\0085\00A0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000') <> ''
    ),
    CONSTRAINT bug_reports_contact_ck CHECK (
        char_length(contact) BETWEEN 1 AND 128
        AND btrim(contact, U&'\0009\000A\000B\000C\000D\0020\0085\00A0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000') <> ''
    ),
    CONSTRAINT bug_reports_developer_reply_ck CHECK (
        char_length(developer_reply) BETWEEN 1 AND 2000
        AND btrim(developer_reply, U&'\0009\000A\000B\000C\000D\0020\0085\00A0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000') <> ''
    )
);

CREATE INDEX bug_reports_created_idx ON moderation.bug_reports (created_at DESC, id DESC);
CREATE INDEX bug_reports_status_created_idx ON moderation.bug_reports (status, created_at DESC, id DESC);
CREATE INDEX bug_reports_reporter_idx ON moderation.bug_reports (reporter_account_id) WHERE reporter_account_id IS NOT NULL;

-- +goose Down
DROP TABLE moderation.bug_reports;
