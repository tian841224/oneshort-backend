-- Baseline: platform infrastructure.
-- Each module adds its own schema in a later migration (docs/roadmap.md).
-- Constraint names: <table>_<columns>_<pk|fk|uq|ck|ex|idx> (docs/framework/04 §5.4).

-- +goose Up
CREATE SCHEMA platform;

-- One row per cron job firing. The primary key keeps two leaders from running the same
-- firing at once and lets a restarted leader find missed or failed firings
-- (docs/framework/06 §4.2).
CREATE TABLE platform.job_runs (
    job           text        NOT NULL,
    scheduled_for timestamptz NOT NULL,
    started_at    timestamptz NOT NULL,
    finished_at   timestamptz,
    status        text        NOT NULL,
    error         text,
    attempts      integer     NOT NULL DEFAULT 1,
    CONSTRAINT job_runs_pk PRIMARY KEY (job, scheduled_for),
    CONSTRAINT job_runs_status_ck CHECK (status IN ('RUNNING', 'SUCCEEDED', 'PARTIAL', 'FAILED')),
    CONSTRAINT job_runs_attempts_ck CHECK (attempts >= 1),
    CONSTRAINT job_runs_finished_ck CHECK ((status = 'RUNNING') = (finished_at IS NULL))
);

-- +goose Down
DROP SCHEMA platform CASCADE;
