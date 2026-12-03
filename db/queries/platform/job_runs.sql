-- 用途：排程器（internal/platform/scheduler）存取 platform.job_runs 的 SQL。
-- sqlc 會依這些查詢產生 internal/platform/scheduler/sqlcgen 裡的 Go 函式；改完要執行 `make generate`。
-- 「-- name: 查詢名 :one|:many|:exec」是 sqlc 的必要格式，不能改。

-- ClaimJobRun 搶下這次觸發的執行權：新增一筆紀錄，或接手可以重試的紀錄
-- （FAILED、PARTIAL，或狀態仍是 RUNNING 但前一個 leader 在 stale_before 之前就沒再處理）。
-- 已成功、正在執行或重試次數用完時，不回傳任何列。
-- name: ClaimJobRun :one
INSERT INTO platform.job_runs AS r (job, scheduled_for, started_at, status, attempts)
VALUES (@job, @scheduled_for, @started_at, 'RUNNING', 1)
ON CONFLICT (job, scheduled_for) DO UPDATE
SET started_at  = EXCLUDED.started_at,
    finished_at = NULL,
    status      = 'RUNNING',
    error       = NULL,
    attempts    = r.attempts + 1
WHERE r.attempts < @max_attempts::integer
  AND (r.status IN ('FAILED', 'PARTIAL')
       OR (r.status = 'RUNNING' AND r.started_at < @stale_before::timestamptz))
RETURNING r.attempts;

-- FinishJobRun 記錄這次執行的結果（成功、部分成功或失敗）。
-- name: FinishJobRun :exec
UPDATE platform.job_runs
SET finished_at = @finished_at::timestamptz,
    status      = @status,
    error       = sqlc.narg('error')
WHERE job = @job AND scheduled_for = @scheduled_for AND attempts = @attempts;
