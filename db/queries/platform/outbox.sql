-- 用途：outbox（internal/platform/outbox）存取 platform.outbox_events 的 SQL。
-- sqlc 會依這些查詢產生 internal/platform/outbox/sqlcgen 裡的 Go 函式；改完要執行 `make generate`。
-- 「-- name: 查詢名 :one|:many|:exec|:execrows」是 sqlc 的必要格式，不能改。

-- InsertOutboxEvents 批次寫入待派送事件，回傳撤銷快速通道所需的事件與識別碼。
-- name: InsertOutboxEvents :many
WITH inserted AS (
    INSERT INTO platform.outbox_events (room, type, data, created_at)
    SELECT
        unnest(@rooms::text[]),
        unnest(@types::text[]),
        unnest(@payloads::jsonb[]),
        @created_at::timestamptz
    RETURNING id, room, type, data, created_at
)
SELECT id, room, data, created_at
FROM inserted
WHERE type = @revocation_type::text
ORDER BY id;

-- NotifyOutbox 在交易提交時送出 outbox 頻道通知，喚醒派送者。
-- name: NotifyOutbox :exec
SELECT pg_notify('outbox', '');

-- ListPendingOutboxEvents 依 id 順序無鎖讀取一批待派送事件。
-- name: ListPendingOutboxEvents :many
SELECT id, room, type, data, created_at, attempts
FROM platform.outbox_events
WHERE published_at IS NULL AND failed_at IS NULL
ORDER BY id
LIMIT @batch_size::integer;

-- MarkOutboxEventsPublished 批次標記事件已發布至 Redis。
-- name: MarkOutboxEventsPublished :exec
UPDATE platform.outbox_events
SET published_at = @published_at::timestamptz,
    last_error   = NULL
WHERE id = ANY(@ids::bigint[])
  AND published_at IS NULL
  AND failed_at IS NULL;

-- MarkOutboxEventsFailed 批次標記過期事件為已失敗（不再個別發布）。
-- name: MarkOutboxEventsFailed :exec
UPDATE platform.outbox_events
SET failed_at  = @failed_at::timestamptz,
    last_error = @last_error::text
WHERE id = ANY(@ids::bigint[])
  AND published_at IS NULL
  AND failed_at IS NULL;

-- RecordOutboxEventFailures 批次遞增發布失敗次數並記錄錯誤原因，待下輪重試。
-- name: RecordOutboxEventFailures :exec
UPDATE platform.outbox_events AS e
SET attempts   = e.attempts + 1,
    last_error = v.last_error
FROM (
    SELECT
        unnest(@ids::bigint[]) AS id,
        unnest(@last_errors::text[]) AS last_error
) AS v
WHERE e.id = v.id
  AND e.published_at IS NULL
  AND e.failed_at IS NULL;

-- GetPendingOutboxStats 查詢目前未發布事件的總數與最舊建立時間，供監控指標使用。
-- name: GetPendingOutboxStats :one
SELECT
    COUNT(*)::bigint AS pending_count,
    COALESCE(
        (SELECT created_at
         FROM platform.outbox_events
         WHERE published_at IS NULL AND failed_at IS NULL
         ORDER BY id
         LIMIT 1),
        to_timestamp(0)
    )::timestamptz AS oldest_created_at
FROM platform.outbox_events
WHERE published_at IS NULL AND failed_at IS NULL;

-- DeleteExpiredOutboxEvents 分批刪除早於 cutoff 且已發布或已失敗的事件。
-- name: DeleteExpiredOutboxEvents :execrows
DELETE FROM platform.outbox_events
WHERE id IN (
    SELECT id
    FROM platform.outbox_events
    WHERE (published_at IS NOT NULL OR failed_at IS NOT NULL)
      AND COALESCE(published_at, failed_at) < @cutoff::timestamptz
    ORDER BY COALESCE(published_at, failed_at)
    LIMIT @batch_size::integer
    FOR UPDATE SKIP LOCKED
);
