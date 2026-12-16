-- 用途：移除不再使用的 identity.auth_throttles 資料表（PIN 錯誤節流改用 Redis 儲存）。

-- +goose Up
DROP TABLE identity.auth_throttles;

-- +goose Down
CREATE TABLE identity.auth_throttles (
    key               text        NOT NULL,
    failures          integer     NOT NULL,
    window_started_at timestamptz NOT NULL,
    locked_until      timestamptz,
    CONSTRAINT auth_throttles_pk PRIMARY KEY (key),
    CONSTRAINT auth_throttles_key_ck CHECK (char_length(key) BETWEEN 1 AND 128),
    CONSTRAINT auth_throttles_failures_ck CHECK (failures >= 0)
);
