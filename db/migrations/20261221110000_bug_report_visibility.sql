-- 用途：將問題回報的公開範圍與處理進度分開，保留每次隱藏及恢復的操作。
-- +goose Up
ALTER TABLE moderation.bug_reports
    ADD COLUMN visibility text NOT NULL DEFAULT 'PUBLIC',
    ADD COLUMN hidden_at timestamptz,
    ADD COLUMN hidden_by uuid,
    ADD COLUMN hidden_reason text,
    ADD CONSTRAINT bug_reports_hidden_by_fk FOREIGN KEY (hidden_by) REFERENCES identity.accounts (id),
    ADD CONSTRAINT bug_reports_visibility_ck CHECK (
        (visibility = 'PUBLIC' AND hidden_at IS NULL AND hidden_by IS NULL AND hidden_reason IS NULL)
        OR (visibility = 'HIDDEN' AND hidden_at IS NOT NULL AND hidden_by IS NOT NULL)
    ),
    ADD CONSTRAINT bug_reports_hidden_reason_ck CHECK (
        hidden_reason IS NULL OR (char_length(hidden_reason) BETWEEN 1 AND 500
        AND btrim(hidden_reason, U&'\0009\000A\000B\000C\000D\0020\0085\00A0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000') <> '')
    );
CREATE INDEX bug_reports_public_created_idx ON moderation.bug_reports (created_at DESC, id DESC) WHERE visibility = 'PUBLIC';
CREATE INDEX bug_reports_hidden_by_idx ON moderation.bug_reports (hidden_by) WHERE hidden_by IS NOT NULL;

CREATE TABLE moderation.bug_report_visibility_log (
    id bigint GENERATED ALWAYS AS IDENTITY,
    report_id uuid NOT NULL,
    actor_id uuid NOT NULL,
    visibility text NOT NULL,
    reason text,
    changed_at timestamptz NOT NULL,
    CONSTRAINT bug_report_visibility_log_pk PRIMARY KEY (id),
    CONSTRAINT bug_report_visibility_log_report_fk FOREIGN KEY (report_id) REFERENCES moderation.bug_reports (id),
    CONSTRAINT bug_report_visibility_log_actor_fk FOREIGN KEY (actor_id) REFERENCES identity.accounts (id),
    CONSTRAINT bug_report_visibility_log_visibility_ck CHECK (
        (visibility = 'PUBLIC' AND reason IS NULL) OR visibility = 'HIDDEN'
    ),
    CONSTRAINT bug_report_visibility_log_reason_ck CHECK (
        reason IS NULL OR (char_length(reason) BETWEEN 1 AND 500
        AND btrim(reason, U&'\0009\000A\000B\000C\000D\0020\0085\00A0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000') <> '')
    )
);
CREATE INDEX bug_report_visibility_log_report_idx ON moderation.bug_report_visibility_log (report_id, id DESC);
CREATE INDEX bug_report_visibility_log_actor_idx ON moderation.bug_report_visibility_log (actor_id);

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    LOCK TABLE moderation.bug_reports IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM moderation.bug_reports WHERE visibility = 'HIDDEN')
       OR EXISTS (SELECT 1 FROM moderation.bug_report_visibility_log) THEN
        RAISE EXCEPTION '尚有隱藏回報或操作紀錄，不能移除公開範圍設定';
    END IF;
END $$;
-- +goose StatementEnd
DROP TABLE moderation.bug_report_visibility_log;
ALTER TABLE moderation.bug_reports DROP COLUMN hidden_reason, DROP COLUMN hidden_by,
    DROP COLUMN hidden_at, DROP COLUMN visibility;
