-- 用途：第一個資料庫 migration，建立平台基礎設施用的 platform schema。
-- 什麼時候會用到：`make migrate`（或部署時的 migrate 步驟）會依檔名時間順序執行所有 migration。
-- 各業務模組之後會用自己的 migration 建立自己的 schema（docs/roadmap.md）。
-- 約束命名規則：<資料表>_<欄位>_<pk|fk|uq|ck|ex|idx>（docs/framework/04 §5.4）。
-- 下方 goose 的 Up 標記後面是升級時執行的 SQL，Down 標記後面是降版時執行的 SQL
-- （註解裡不能再寫出完整的 goose 標記，否則 goose 會解析失敗）。

-- +goose Up
CREATE SCHEMA platform;

-- 排程工作的執行紀錄：每個排程工作每次觸發一列。
-- 主鍵（工作名稱＋預定時間）可防止兩台機器同時執行同一次觸發，
-- 也讓重啟後的 leader 找到漏跑或失敗的觸發補跑（docs/framework/06 §4.2）。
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
