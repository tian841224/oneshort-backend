-- ClaimJobRun inserts a firing, or takes over one that may be retried: FAILED or
-- PARTIAL, or RUNNING but abandoned by a previous leader before stale_before.
-- It returns no row when the firing already succeeded, is running, or ran out of
-- attempts.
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

-- FinishJobRun records the outcome of the attempt that claimed the firing.
-- name: FinishJobRun :exec
UPDATE platform.job_runs
SET finished_at = @finished_at::timestamptz,
    status      = @status,
    error       = sqlc.narg('error')
WHERE job = @job AND scheduled_for = @scheduled_for AND attempts = @attempts;
