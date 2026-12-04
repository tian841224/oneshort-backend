-- 用途：刪掉 raid_targets 裡沿用舊系統 UUID 的列，讓 seed-catalog 改寫入新的 UUIDv7。
-- 什麼時候會用到：Tian 2026-12-04 決定 BOSS／組隊任務不沿用舊 UUID（docs/catalog/README §4）。
-- Demo 資料庫已用舊 UUID seed 過，而 raid_targets.name 是唯一值，不先刪掉的話新 UUID 會撞名稱導致 seed 失敗。
-- 目前沒有任何表參照 catalog.raid_targets，刪除不會影響其他資料；接著執行的 seed-catalog 會補回全部目標。

-- +goose Up
DELETE FROM catalog.raid_targets
WHERE id IN (
    '53144de1-7ebd-5d1d-b902-da0108b6f79b',
    '656afd30-b86c-5987-9cf7-91620d9e2fb8',
    '01aeb8da-917b-530e-b280-775ea3ab47ca',
    '7ad1ff8c-c0db-5e41-acbe-37ea7486c833',
    'd1da991e-21b4-4352-a92b-2c8cbdb2d753',
    'e93fec5f-e325-4154-aa82-9406a1d0663d',
    '5be5faa5-fca7-45e5-9fe1-cb2644c96381',
    '6200bb5a-51e7-5647-93e7-719dc5efeb48',
    '670dbd7a-b357-47ef-a626-556f484dee68',
    'bb4bad80-479d-4638-b522-25127b90578e',
    '6638efdc-b834-5558-8c3e-2a349870f6a4',
    '66a2397e-1450-5ddd-89d1-def000baf455',
    'ecc5cd09-72d1-51b4-ac3e-2cabc22c5511',
    '2986911b-721f-502f-90e0-31403d686667',
    '14f5d262-65cb-5199-b89c-267db0511bb0',
    'e7239cc7-4dba-5cc6-a9bc-e6d334990ed1',
    'f9f53b1a-2804-50bd-baef-df5b515882ec'
);

-- +goose Down
-- 不還原：舊 UUID 的列由舊版 db/catalog/raid_targets.json 的 seed-catalog 重新寫入。
SELECT 1;
