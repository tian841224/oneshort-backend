-- 用途：依台北日期保存每日最高在線連線數與首次達到的時間。

-- +goose Up
CREATE SCHEMA stats;

CREATE TABLE stats.daily_stats (
    day         date        NOT NULL,
    peak_online integer     NOT NULL,
    peak_at     timestamptz,
    CONSTRAINT daily_stats_pk PRIMARY KEY (day),
    CONSTRAINT daily_stats_peak_ck CHECK (
        isfinite(day) AND (
            (peak_online = 0 AND peak_at IS NULL)
            OR (peak_online > 0 AND peak_at IS NOT NULL
                AND (peak_at AT TIME ZONE 'Asia/Taipei')::date = day)
        )
    )
);

-- +goose Down
DROP TABLE stats.daily_stats;
DROP SCHEMA stats;
