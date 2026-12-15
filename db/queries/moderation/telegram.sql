-- 用途：在指令交易內登記 Telegram 更新，查詢管理員可讀的回報並分批清理舊編號。

-- name: RecordTelegramUpdate :execrows
INSERT INTO moderation.telegram_updates (update_id, received_at)
VALUES ($1, $2)
ON CONFLICT ON CONSTRAINT telegram_updates_pk DO NOTHING;

-- name: DeleteExpiredTelegramUpdates :execrows
-- 先取定量編號再按主鍵刪除，避免共用查詢計畫逐批掃描整張表。
DELETE FROM moderation.telegram_updates
WHERE update_id = ANY(ARRAY(
    SELECT update_id FROM moderation.telegram_updates
    WHERE received_at < @cutoff::timestamptz
    ORDER BY received_at, update_id
    LIMIT @batch_size::integer
    FOR UPDATE SKIP LOCKED
));

-- name: ListUnfinishedBugReports :many
-- 各狀態先透過索引取最新十筆，避免近期大量結案時必須逐一略過。
SELECT * FROM moderation.bug_reports
WHERE id IN (
    (SELECT id FROM moderation.bug_reports WHERE status = 'OPEN'
     ORDER BY created_at DESC, id DESC LIMIT 10)
    UNION ALL
    (SELECT id FROM moderation.bug_reports WHERE status = 'IN_PROGRESS'
     ORDER BY created_at DESC, id DESC LIMIT 10)
)
ORDER BY created_at DESC, id DESC
LIMIT 10;

-- name: FindBugReportsInRange :many
-- 僅需區分找不到、唯一符合與不只一筆。
SELECT * FROM moderation.bug_reports
WHERE id BETWEEN @first_id::uuid AND @last_id::uuid
ORDER BY id
LIMIT 2;
