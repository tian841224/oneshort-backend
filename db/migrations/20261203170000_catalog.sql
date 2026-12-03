-- 用途：建立 catalog schema，放地圖、BOSS／組隊任務目標、職業三張參照資料表。
-- 什麼時候會用到：`oneshort migrate up` 建表；資料由 `oneshort seed-catalog` 從 db/catalog/*.json 寫入，
-- migration 本身不放資料。編號規則與資料來源見 docs/catalog/README.md。
-- 不另建索引：三張表都只有幾百列、列表一次回傳整張表，循序掃描就夠快。
-- 約束命名規則：<資料表>_<欄位>_<pk|fk|uq|ck|ex|idx>（docs/framework/04 §5.4）。

-- +goose Up
CREATE SCHEMA catalog;

-- 職業：id 直接用遊戲職業代碼（例如 112 英雄、1100 聖魂劍士）。
CREATE TABLE catalog.job_classes (
    id   smallint NOT NULL,
    name text     NOT NULL,
    CONSTRAINT job_classes_pk PRIMARY KEY (id),
    CONSTRAINT job_classes_id_ck CHECK (id >= 0),
    CONSTRAINT job_classes_name_ck CHECK (char_length(name) BETWEEN 1 AND 32)
);

-- 地圖：id = 地區代碼 × 1000 + 地區內流水號，是我們自己指派、上線後不能改的主鍵；
-- code 是 id 補零成 5 碼。game_map_id 是遊戲內的地圖 ID，來源沒有就留空，也不保證唯一。
-- 地圖名稱可以重複（不同地區有同名地圖）。
CREATE TABLE catalog.maps (
    id          integer NOT NULL,
    game_map_id integer,
    code        text    NOT NULL,
    region      text    NOT NULL,
    name        text    NOT NULL,
    is_hidden   boolean NOT NULL DEFAULT false,
    sort_order  integer NOT NULL,
    CONSTRAINT maps_pk PRIMARY KEY (id),
    CONSTRAINT maps_code_uq UNIQUE (code),
    CONSTRAINT maps_id_ck CHECK (id BETWEEN 1001 AND 99999),
    CONSTRAINT maps_code_ck CHECK (code = lpad(id::text, 5, '0')),
    CONSTRAINT maps_region_ck CHECK (char_length(region) BETWEEN 1 AND 64),
    CONSTRAINT maps_name_ck CHECK (char_length(name) BETWEEN 1 AND 64)
);

-- BOSS 與組隊任務（GROUP）目標，取代舊的 raid_boss_options。id 沿用舊 UUID，上線後不能改。
-- 名稱跨種類唯一，因為隊伍可以用名稱回查目標。
CREATE TABLE catalog.raid_targets (
    id         uuid     NOT NULL,
    kind       text     NOT NULL,
    name       text     NOT NULL,
    is_enabled boolean  NOT NULL DEFAULT true,
    sort_order smallint NOT NULL,
    CONSTRAINT raid_targets_pk PRIMARY KEY (id),
    CONSTRAINT raid_targets_name_uq UNIQUE (name),
    CONSTRAINT raid_targets_kind_ck CHECK (kind IN ('BOSS', 'GROUP')),
    CONSTRAINT raid_targets_name_ck CHECK (char_length(name) BETWEEN 1 AND 64)
);

-- 公開 view：其他模組只能 JOIN 這三個 view，不能直接讀上面的表（AGENTS.md 鐵則 3）。
CREATE VIEW catalog.job_classes_v AS
    SELECT id, name FROM catalog.job_classes;
CREATE VIEW catalog.maps_v AS
    SELECT id, game_map_id, code, region, name, is_hidden, sort_order FROM catalog.maps;
CREATE VIEW catalog.raid_targets_v AS
    SELECT id, kind, name, is_enabled, sort_order FROM catalog.raid_targets;

-- +goose Down
DROP SCHEMA catalog CASCADE;
