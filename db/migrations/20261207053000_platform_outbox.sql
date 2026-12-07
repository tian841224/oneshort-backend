-- 用途：建立即時事件 outbox 資料表 platform.outbox_events 與派送、保留清理所需的索引。
-- 業務寫入用例在同一個交易內寫入待派送事件並呼叫 pg_notify('outbox', '')，
-- 由 worker leader 依 id 順序發布至 Redis。

-- +goose Up
CREATE TABLE platform.outbox_events (
    id           bigint      GENERATED ALWAYS AS IDENTITY,
    room         text        NOT NULL,
    type         text        NOT NULL,
    data         jsonb       NOT NULL,
    created_at   timestamptz NOT NULL,
    published_at timestamptz,
    failed_at    timestamptz,
    attempts     integer     NOT NULL DEFAULT 0,
    last_error   text,
    CONSTRAINT outbox_events_pk PRIMARY KEY (id),
    CONSTRAINT outbox_events_room_ck CHECK (char_length(room) > 0),
    CONSTRAINT outbox_events_type_ck CHECK (char_length(type) > 0),
    CONSTRAINT outbox_events_attempts_ck CHECK (attempts >= 0),
    CONSTRAINT outbox_events_state_ck CHECK (NOT (published_at IS NOT NULL AND failed_at IS NOT NULL))
);

-- 派送者依 id 順序拉取尚未發布且未標記失敗的事件。
CREATE INDEX outbox_events_pending_idx
    ON platform.outbox_events (id)
    WHERE published_at IS NULL AND failed_at IS NULL;

-- 保留清除工作刪除 3 天前已發布或已失敗的事件。
CREATE INDEX outbox_events_finished_idx
    ON platform.outbox_events (COALESCE(published_at, failed_at))
    WHERE published_at IS NOT NULL OR failed_at IS NOT NULL;

-- +goose Down
DROP TABLE platform.outbox_events;
