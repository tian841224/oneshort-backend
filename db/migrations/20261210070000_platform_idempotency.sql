-- 用途：建立冪等鍵資料表 platform.idempotency_keys。
-- 帶 Idempotency-Key 的寫入請求在業務交易內先插入一列（帳號 × 鍵 × 請求雜湊），唯一鍵保證同一個鍵最多執行一次；
-- 交易 commit 後再補上回應的狀態碼與內容，之後相同的請求直接重放。紀錄保留 24 小時後由排程清除。
-- 時間欄位不設預設值，一律由程式以注入的 clock 寫入。
-- 約束命名規則：<資料表>_<欄位或用途>_<pk|fk|uq|ck|ex|idx>。

-- +goose Up
CREATE TABLE platform.idempotency_keys (
    account_id            uuid        NOT NULL,
    idempotency_key       uuid        NOT NULL,
    request_hash          bytea       NOT NULL,
    created_at            timestamptz NOT NULL,
    response_status       smallint,
    response_content_type text,
    response_body         bytea,
    completed_at          timestamptz,
    CONSTRAINT idempotency_keys_pk PRIMARY KEY (account_id, idempotency_key),
    CONSTRAINT idempotency_keys_request_hash_ck CHECK (octet_length(request_hash) = 32),
    CONSTRAINT idempotency_keys_response_status_ck CHECK (response_status IS NULL OR response_status BETWEEN 200 AND 599),
    -- 回應的四個欄位一起出現：沒有 completed_at 就代表還在處理中或無法重放。
    CONSTRAINT idempotency_keys_response_ck CHECK (
        (response_status IS NULL) = (completed_at IS NULL)
        AND (response_status IS NULL) = (response_content_type IS NULL)
        AND (response_status IS NULL) = (response_body IS NULL)
    )
);

-- 24 小時保留清除依建立時間掃描。
CREATE INDEX idempotency_keys_created_at_idx ON platform.idempotency_keys (created_at);

-- +goose Down
DROP TABLE platform.idempotency_keys;
