-- InsertIdempotencyKey 在業務交易內登記冪等鍵。同一個鍵已存在（另一個相同請求正在執行或已完成）時回傳 0 列；
-- 對方交易尚未結束時，這個語句會等到對方 commit 或 rollback 才有結果。
-- name: InsertIdempotencyKey :execrows
INSERT INTO platform.idempotency_keys (account_id, idempotency_key, request_hash, created_at)
VALUES (@account_id, @idempotency_key, @request_hash, @created_at)
ON CONFLICT ON CONSTRAINT idempotency_keys_pk DO NOTHING;

-- FindIdempotencyKey 取得帳號的冪等鍵紀錄；尚未補上回應時 completed_at 為 NULL。
-- name: FindIdempotencyKey :one
SELECT request_hash, response_status, response_content_type, response_body
FROM platform.idempotency_keys
WHERE account_id = @account_id AND idempotency_key = @idempotency_key;

-- CompleteIdempotencyKey 在交易 commit 後補上回應。只更新還沒有回應的紀錄。
-- name: CompleteIdempotencyKey :execrows
UPDATE platform.idempotency_keys
SET response_status = @response_status,
    response_content_type = @response_content_type,
    response_body = @response_body,
    completed_at = @completed_at
WHERE account_id = @account_id
  AND idempotency_key = @idempotency_key
  AND completed_at IS NULL;

-- DeleteExpiredIdempotencyKeys 分批刪除建立時間早於 cutoff 的紀錄。
-- name: DeleteExpiredIdempotencyKeys :execrows
DELETE FROM platform.idempotency_keys
WHERE (account_id, idempotency_key) IN (
    SELECT account_id, idempotency_key
    FROM platform.idempotency_keys
    WHERE created_at < @cutoff::timestamptz
    ORDER BY created_at
    LIMIT @batch_size::integer
    FOR UPDATE SKIP LOCKED
);
