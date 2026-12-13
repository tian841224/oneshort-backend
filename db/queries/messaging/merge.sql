-- 用途：沿用登入交易搬移訪客通知與純文字聊天，保留原有識別碼、內容及時間。

-- name: MoveGuestNotifications :exec
UPDATE messaging.notifications
SET account_id = sqlc.arg(target_account_id)
WHERE account_id = sqlc.arg(guest_account_id);

-- name: MoveGuestNotificationActors :exec
UPDATE messaging.notifications
SET actor_character_id = sqlc.arg(target_character_id)
WHERE actor_character_id = sqlc.arg(guest_character_id);

-- name: MoveGuestChatMessages :exec
UPDATE messaging.chat_messages
SET sender_character_id = sqlc.arg(target_character_id)
WHERE sender_character_id = sqlc.arg(guest_character_id)
  AND channel_type IN ('LOBBY', 'PARTY');
