-- 用途：角色頭像連結。只存使用者貼上的 HTTPS 圖片直連，伺服器不存圖片副本；
-- 建立與更新時由程式實際讀取一次，顯示時由後端代理重新讀取並檢查。

-- +goose Up
ALTER TABLE identity.characters
    ADD COLUMN avatar_url text,
    ADD CONSTRAINT characters_avatar_url_ck CHECK (avatar_url IS NULL OR char_length(avatar_url) <= 512);

-- +goose Down
ALTER TABLE identity.characters DROP COLUMN avatar_url;
