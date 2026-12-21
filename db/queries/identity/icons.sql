-- 用途：鎖定角色後儲存或清除圖示，僅公開讀取啟用中的圖示。

-- name: PutCharacterIcon :execrows
INSERT INTO identity.character_icons AS stored (character_id, content_type, data)
VALUES (sqlc.arg(character_id), sqlc.arg(content_type), sqlc.arg(data))
ON CONFLICT (character_id) DO UPDATE
SET content_type = EXCLUDED.content_type, data = EXCLUDED.data
WHERE stored.version IS DISTINCT FROM EXCLUDED.version;

-- name: DeleteCharacterIcon :execrows
DELETE FROM identity.character_icons WHERE character_id = sqlc.arg(character_id);

-- name: GetActiveCharacterIcon :one
SELECT i.content_type, i.data
FROM identity.character_icons AS i
JOIN identity.characters AS p ON p.id = i.character_id
WHERE i.character_id = sqlc.arg(character_id) AND p.deleted_at IS NULL;

-- name: GetCharacterIconVersion :one
SELECT version FROM identity.character_icons WHERE character_id = sqlc.arg(character_id);
