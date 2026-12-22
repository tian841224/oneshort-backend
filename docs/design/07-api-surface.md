# 07 — API 全覽

- 前綴：`/api/v3`（下表省略）。WebSocket：`/ws`。
- 存取等級（每個路由在程式碼宣告 `httpx.Route.Access`，文件中同一個 operation 標相同的 `x-access`，由 `httpx.Mount` 統一檢查）：
  - `public`：不需 session（有 session 時仍會解析 principal。Telegram webhook 獨立驗證，不使用 cookie）
  - `session`：訪客或會員
  - `member`：只限會員
  - `admin`：管理員
- 資源層級的授權（隊長、公會幹部、本人）一律在 domain policy 檢查，不寫在這張表。
- 詳細欄位以各模組 `http.go`（及 `http_*.go`）的 Go struct 與 `Routes()` 的型別宣告為準，由 `make contract` 匯出為 `api/openapi.json`；本表是設計索引，兩者不一致時以程式碼為準並修正本表。
- 下表依**資源路徑**分組，不等於實作模組。實作模組（= OpenAPI `tags`）的例外：
  - `/parties/{partyId}/messages`、`/me/direct-rooms*`、`/lobby/messages`、`/guilds/{guildId}/messages`、`/me/notifications*` → **messaging**
  - `/parties/{partyId}/guide*`、`/catalog/*/{id}/guide`、`/admin/guides*` → **guide**（後續規劃，不在目前開發計畫內）
  - `/admin/*`（guides 以外）、`/announcements*`、`/notice`、`/bug-reports`、`/webhooks/telegram` → **moderation**
  - 其餘依路徑第一段對應模組（`/parties`、`/me/applications`、`/me/party-history`、`/activity` → party；`/guilds`、`/me/guilds` → guild；`/guest-sessions`、`/auth`、`/me`、`/me/session`、`/me/pin`、`/me/characters`、`/me/identities`、`/characters`、`/dev` → identity；`/catalog` → catalog；`/stats` → stats）

## 1. 新 API 清單

### identity

| Method | Path | 存取 | 說明 |
|---|---|---|---|
| POST | `/guest-sessions` | public | 建立拋棄式訪客（暱稱、職業、等級） |
| GET | `/auth/discord/authorize` | public | 產生 state＋PKCE，回授權 URL |
| GET | `/auth/discord/callback` | public | 登入或非訪客註冊回 200。登入既有會員時，原訪客收到 `guest_ended` 提示。僅未綁定 Discord 的訪客回 202、`upgrade_id`、`upgrade_expires_at` 與短效授權 cookie，仍為訪客。未綁定 Discord 遭封禁時回 403，結束原訪客才帶 `X-Oneshort-Session: changed` |
| POST | `/auth/discord/upgrade` | session | 原訪客傳入 `upgrade_id`、確認的 `name`、`job_class_id`、`level` 與 `player_code`。成功回 200 並換發 session，玩家代碼重複可在期限內重送。若 Discord 已綁至他人則回 409，保留訪客。仍未綁定且遭封禁時優先回 403 `IDENTITY_ACCOUNT_BANNED`，結束原訪客、釋放隊伍資格並帶 `X-Oneshort-Session: changed` |
| GET | `/auth/quick-login/status` | public | `?account_name=` 註冊帳號狀態，`AVAILABLE` 或 `REQUIRES_PIN` |
| POST | `/auth/quick-login` | public | `intent`、`account_name`、`pin` 必填。`intent=register` 建立沒有角色的會員，訪客則須另帶角色資料及 `player_code` 原地升級，註冊帳號占用回 409 `IDENTITY_ACCOUNT_NAME_TAKEN` 並保留訪客。`intent=login` 只登入既有帳號並選用主角色，沒有啟用角色時 `character` 為 `null`。規則見 [身分與登入 §4.2](02-identity-and-session.md) |
| POST | `/auth/logout` | public | 撤銷目前 session（已過期也撤銷），清除 cookie，回 204。訪客同時結束全部 session、離隊並取消申請 |
| GET | `/me` | session | `account`（`id`、`kind`、`is_admin`、僅本人可看的 `account_name`，未設定時 `null`）、`character`（目前角色，含 `player_code`、`updated_at` 與 `icon_version`；沒有時 `null`）、`login_methods`（`pin`、`discord`）、`session`（`expires_at`、`absolute_expires_at`） |
| PATCH | `/me/session` | session | 切換目前角色（同時設為主角色，無玩家代碼的會員角色須先編輯補填） |
| PUT | `/me/pin` | member | 設定或變更 PIN。已有 PIN 時必填 `current_pin`（錯誤次數與快速登入共用節流），第一次設定不需要，但必填 `account_name`，撞號回 409 且不寫入 PIN，設定後不能變更。成功回 204；變更既有 PIN 時撤銷帳號所有 session 並清除 cookie，須重新登入，第一次設定保留 session |
| GET | `/me/characters` | session | 我的角色，包含停用角色、`icon_version` 和 `player_code` |
| POST | `/me/characters` | member | 建立角色，`player_code` 必填，另可傳 `icon_base64`。帳號沒有啟用角色時自動成為主角色與目前角色 |
| PATCH | `/me/characters/{characterId}` | session | 會員編輯或重新啟用無碼角色時補填 `player_code`。改碼立即釋放舊碼，停用保留。`icon_base64` 傳 `null` 清除圖示。訪客只能改自己的訪客角色且不可填玩家代碼 |
| DELETE | `/me/characters/{characterId}` | member | 軟刪除並釋放玩家代碼，不影響帳號登入 |
| GET | `/characters/{characterId}/avatar` | public | 讀取啟用角色的上傳圖示，無圖或角色不可用回 404 |
| POST | `/me/identities/discord` | member | 綁定 Discord。該 Discord 已綁在其他帳號回 409 `IDENTITY_DISCORD_TAKEN`，帳號已綁另一個 Discord 回 409 `IDENTITY_DISCORD_ALREADY_LINKED`，Discord 身分遭封禁時回 403 `IDENTITY_ACCOUNT_BANNED` |
| DELETE | `/me/identities/discord` | member | 解除綁定 |
| POST | `/dev/sessions` | public | 只在 `APP_ENV=local` 掛載 |

**角色與公會 ICON（C175）**　建立與編輯採嚴格 JSON，移除 `avatar_url`、`icon_url` 和 `POST /media/previews`。前端使用本機圖檔預覽，上傳前提醒使用者檔案會公開，避免包含個資。`icon_base64` 使用標準 Base64，不含 data URI 前綴。限 PNG、JPEG、GIF、WebP，檔案最多 512 KiB，長寬各不超過 4096 像素。超出檔案大小或格式錯誤時，欄位錯誤分別為 `MEDIA_IMAGE_TOO_LARGE`、`MEDIA_IMAGE_UNREADABLE`。建立時省略或傳 `null` 使用內建圖示，編輯時省略保留、傳 `null` 清除。`icon_version` 為 `null` 時直接顯示內建圖示，否則在讀取網址附加 `?v=<icon_version>`，404 時回到內建圖示。有版本的清單不需額外探測是否有圖。圖檔公開快取最長 1 小時，替換或清除不會收回已快取的副本。

角色及公會合計每個來源 IP 每分鐘可上傳 10 次。上傳超額或解碼等待額滿時回 429 `REQUEST_RATE_LIMITED`，請依 `Retry-After` 提示重試。省略或清除 ICON 不使用上傳額度。

若在升級後以相同的 `Idempotency-Key` 重送舊版已完成的 `POST /me/characters`、`PATCH /me/characters/{characterId}`、`PATCH /me/session`、`POST /guilds` 或 `PATCH /guilds/{guildId}`，會收到 409 `IDEMPOTENCY_KEY_MISMATCH`。前端須先重新讀取角色、目前工作階段或公會，確認先前操作結果。不要自動換鍵重送。

### catalog

| Method | Path | 存取 | 說明 |
|---|---|---|---|
| GET | `/catalog/maps` | public | 地圖 |
| GET | `/catalog/raid-targets` | public | BOSS／任務目標 |
| GET | `/catalog/job-classes` | public | 職業 |
| GET | `/catalog/raid-targets/{targetId}/guide` | session | 目標攻略 |
| GET | `/catalog/maps/{mapId}/guide` | session | 地圖攻略 |

### party

| Method | Path | 存取 | 說明 |
|---|---|---|---|
| GET | `/parties` | public | 預設公開，附 `preview{vacancy_count,vacancies,members}`，密碼房驗證前也能預覽，欄位見 design/03。`mine=true` 與 `guild_id` 互斥。公會模式限現任會員，預設 `RECRUITING` 與 `ACTIVE`（滿員或剩餘空席都已關閉），可指定 `status=CLOSED` 查歷史，卡片另含 `note`、`slots[].occupied` 與席位條件（design/03 §6）。篩選含 `kind`、`type`、`status`、`time_scope`、`target`、`job_class_id`、`level` |
| POST | `/parties/quick-join` | session | 用目前角色與公開列表篩選跨頁選房。送 JSON 篩選條件或 `{}`，回 200 與 `party_id`、`slot_id`。無合格房間回 409 `PARTY_NO_COMPATIBLE_SLOT`，已有即時隊伍回 409 `PARTY_ACTIVITY_CONFLICT`。見 [隊伍 §15](03-party.md#15-開放房頻道與跨房快速加入) |
| POST | `/parties` | session | 建立隊伍，回 201 詳情。開放、密碼、審核三選一（C157）。`scope=GUILD` 只允許現任會員建立 `STANDARD`，必填 `guild_id`。公開隊伍不得指定公會。`slots[i].character_id`（選填）可在建立時把建立者的其他啟用角色放進第 2 席起的指定席位，細節見 design/03 §4 |
| GET | `/parties/{partyId}` | public | 公會隊伍另附 `guild_id`，限現任會員。詳情（依 viewer 遮罩密碼、頻道，`viewer.is_visitor` 表示有公開一般或快速隊伍的看房資格，不能據此判斷能否聊天）。目前隊伍訂閱撤銷時重讀，關團當時在隊的帳號可在 72 小時內讀 `status=CLOSED`、`close_reason` 和唯讀席位 |
| PATCH | `/parties/{partyId}` | session | 編輯房間，回 200 詳情（不含密碼）。切換加入方式須同次清除舊限制，合併後若密碼與審核並存回 400 `PARTY_INVALID`。隊長與公會管理者可依 ID 編輯隱藏隊伍，傳 `hidden: true` 手動隱藏可見的隊伍，`hidden: false` 恢復顯示。狀態不符回 409 `PARTY_VISIBILITY_CONFLICT` |
| PUT | `/parties/{partyId}` | session | 隊長可編輯隊伍，公會隊伍另允許該公會的會長與幹部，必帶 `revision`、`base_slots`、`slots`，可用 `removed_member_ids` 明確移出。回 200 詳情（不含密碼），版本或席位衝突回 409（design/03 §13） |
| DELETE | `/parties/{partyId}` | session | 隊長或該公會會長、幹部可關團，回 204。關團後一律唯讀，詳情限關團時在隊者於 72 小時內查看，公會隊伍需保有會員資格 |
| POST | `/parties/{partyId}/liveness` | session | 一般隊伍成員或快速隊伍房主確認仍在，回 204。過期提醒回 404 `PARTY_IDLE_ACTION_EXPIRED`，快速隊伍的一般成員回 403 |
| POST | `/parties/{partyId}/password-checks` | session | 驗證密碼，`password` 必填，限 1～20 字，格式錯誤回 400 `REQUEST_VALIDATION_FAILED`。成功回 204，並授予 24 小時的詳情檢視權與密碼房直接加入授權，不授予看房或隊聊資格（C158）；限流 `party_password`（只計錯誤） |
| PUT | `/parties/{partyId}/visitors/me` | session | 契約名稱 `partyEnterQuickParty` 適用於公開一般與快速隊伍。送 `{character_id, password?}`，成功回 204。開放房或通過進房驗證的密碼房可取得隊聊起點，審核房看房者無隊聊權。僅有 `password-checks` 授權時仍須帶入進房密碼（design/03 §14） |
| DELETE | `/parties/{partyId}/visitors/me` | session | 離房，回 204。移除本帳號的看房紀錄並撤銷狀態與隊聊訂閱，沒有看房紀錄也回 204 |
| POST | `/parties/{partyId}/members` | session | 直接加入 `{character_id, slot_id?, password?}`，開放房與通過密碼驗證的密碼房（含一般與快速房）皆支援，回 204（C158）；指定 `slot_id` 時僅驗證並入該席，關閉時回 409 `PARTY_SLOT_CLOSED`，不屬本隊回 404，不改配其他格；審核房回 409 `PARTY_JOIN_METHOD_INVALID` |
| DELETE | `/parties/{partyId}/members/me` | session | `?character_id=角色ID` 或 `?all=true`，保留隊長，回 204。離隊後仍在可聊天的房間內時繼續隊聊，離房才收回資格 |
| DELETE | `/parties/{partyId}/members/{memberId}` | session | 踢出成員或移除手動佔位 |
| GET | `/parties/{partyId}/applications` | session | 待審申請（管理者；`limit`、`cursor`，依申請先後） |
| POST | `/parties/{partyId}/applications` | session | 申請 `{character_id, preferred_slot_id?, password?}`；免審核時同交易自動接受。審核制遇同帳號跨即時隊伍衝突，回 201 與 `status=CANCELLED` |
| PATCH | `/parties/{partyId}/applications/{applicationId}` | session | 審核 `{action: accept\|reject}`，接受時若仍有跨即時隊伍衝突，回 200 與 `status=CANCELLED` |
| DELETE | `/parties/{partyId}/applications/{applicationId}` | session | 申請人取消 |
| POST | `/parties/{partyId}/slots` | session | 隊長可新增席位，公會隊伍另允許該公會的會長與幹部。可手動佔位，直接放入自己的角色限隊長，回 201（design/03 §12） |
| PATCH | `/parties/{partyId}/slots/{slotId}` | session | 隊長可更新席位與切換未佔用席位的 `is_open`，公會隊伍另允許該公會的會長與幹部，回 200（design/03 §12、C158） |
| DELETE | `/parties/{partyId}/slots/{slotId}` | session | 刪除席位 |
| GET | `/parties/{partyId}/messages` | session | 在隊帳號及有隊聊資格的看房者，限本次有效起點之後、24 小時內最新 100 則。無權或已關團回 404 `PARTY_NOT_FOUND`。即時訂閱 `party:{id}:chat`，發送走 `chat.send`（C73、C156） |
| GET | `/parties/{partyId}/guide` | session | 隊伍攻略與 widget 狀態 |
| PUT | `/parties/{partyId}/guide/states/{widgetId}` | session | 更新 widget 狀態（`base_revision`） |
| GET | `/me/applications` | session | 帳號所有角色的待審申請（可帶 `party_id`），附 `party` 摘要。公會隊伍附 `guild_id` 並限現任會員。包含隱藏房，不因此開放詳情 |
| GET | `/me/party-history` | session | 仍在隊或離隊未滿 7 天的參與歷史，按隊合併。公會資格失效後先排除該公會隊伍，再計算 `total` ，另附離隊當時或目前的 `member_count` |
| GET | `/activity/recent` | public | 依建立時間取大廳仍可見的最新 5 筆公開隊伍摘要，附相同的 `preview` |

### messaging

`/me/direct-rooms` 及其子路由在前端接入前僅整合測試掛載，一般啟動不開放。

| Method | Path | 存取 | 說明 |
|---|---|---|---|
| GET | `/me/notifications` | session | 通知列表 |
| GET | `/me/notifications/unread-count` | session | 未讀數 |
| PATCH | `/me/notifications/{notificationId}` | session | `{read: true}` |
| PATCH | `/me/notifications` | session | 批次更新：`{read: true}` = 全部標記已讀 |
| DELETE | `/me/notifications/{notificationId}` | session | 刪除 |
| DELETE | `/me/notifications` | session | `?status=read` 刪除所有已讀 |
| GET | `/lobby/messages` | public | 大廳聊天歷史，最新 100 則、最多 24 小時（發送走 WebSocket `chat.send`） |
| POST | `/me/direct-rooms` | session | 以對方 `character_id` 建立或取得帳號間唯一聊天室。回 200 與清單單筆，已離開的組合回 409 `MESSAGING_DIRECT_CLOSED` |
| GET | `/me/direct-rooms` | session | 依 `updated_at, id` 倒序，以 `limit,cursor` 翻頁。`items[]` 含 `id, peer{id,player_code,name,job_class_id,level}, peer_left, unread_count, updated_at`。訪客清除後 `peer` 為 null |
| GET | `/me/direct-rooms/{roomId}/messages` | session | 本人未離開即可往前查 7 天內的 `message_id, sender, body, created_at`。每頁由舊到新。兩種清單皆回 `items, next_cursor` |
| PATCH | `/me/direct-rooms/{roomId}/read` | session | `message_id` 為正整數的十進位字串，推進本帳號已讀位置，回 204。對方已離開後仍可標記 |
| DELETE | `/me/direct-rooms/{roomId}` | session | 本人離開，重複操作回 204。雙方永久停止收送，另一方仍能查閱舊訊息及離開 |

### guild

| Method | Path | 存取 | 說明 |
|---|---|---|---|
| GET | `/guilds` | public | 列表，含 `icon_version` |
| POST | `/guilds` | member | 建立，可傳 `icon_base64` |
| GET | `/guilds/{guildId}` | public | 詳情，含 `icon_version` |
| PATCH | `/guilds/{guildId}` | member | 更新設定，含 `icon_base64`（區分 omitted／null／value） |
| DELETE | `/guilds/{guildId}` | member | 解散 |
| GET | `/guilds/{guildId}/icon` | public | 讀取啟用公會的上傳圖示，無圖或公會不可用回 404 |
| GET | `/me/guilds` | member | 已加入的有效公會，摘要另含 `my_role`、`joined_at`。依加入時間由新到舊，使用 `limit`、`cursor` |
| POST | `/guilds/{guildId}/join-requests` | member | `OPEN` 或 `APPROVAL` 送 `{}`，`PASSWORD` 送 `{password}`。回 201 與 `status`，直接加入為 `JOINED`，送審或重送待審為 `PENDING`。入會方式或密碼變更回 409 `GUILD_JOIN_SETTINGS_CHANGED`，請重讀設定。密碼錯誤達限額回 429 `REQUEST_RATE_LIMITED` 與 `Retry-After` |
| GET | `/guilds/{guildId}/join-requests` | member | 會長與幹部查看所有待審申請。以 `limit`、`cursor` 由新到舊分頁，每筆含 `id, account_id, display_name, player_code, created_at` |
| PATCH | `/guilds/{guildId}/join-requests/{requestId}` | member | 會長與幹部審核，`action` 為 `accept` 或 `reject`，拒絕可附 `reason`（最多 500 字）。成功回 204，滿員回 409 `GUILD_FULL` 並保留待審。等鎖期間申請已移轉時回 404 `GUILD_JOIN_REQUEST_NOT_FOUND`，請重讀待審列表 |
| GET | `/guilds/{guildId}/members` | member | 現任成員名單，依加入時間由新到舊，以 `limit`、`cursor` 分頁，每筆含 `account_id, role, display_name, player_code, joined_at` |
| PATCH | `/guilds/{guildId}/members/{accountId}` | member | 會長變更其他成員職務，`role` 為 `OFFICER` 或 `MEMBER`，回 204 |
| DELETE | `/guilds/{guildId}/members/{accountId}` | member | 會長可踢幹部或成員，幹部只能踢一般成員，回 204 |
| DELETE | `/guilds/{guildId}/members/me` | member | 離會，回 204。會長離會時自動交接，最後一人離開時解散 |
| POST | `/guilds/{guildId}/leadership-transfers` | member | 會長指定其他現任成員的 `account_id`，原會長轉為 `MEMBER`，成功回 204 |
| GET | `/guilds/{guildId}/messages` | member | 現任成員可讀加入前的公會聊天。限最近 7 天內最新 100 則，`limit` 預設 20（1–100），`cursor` 往前翻，每頁由舊到新。發送走 WebSocket `chat.send` |
| GET | `/guilds/{guildId}/announcements` | member | 現任成員讀取最新 50 則，僅在這 50 則內置頂優先。回傳 `{items, next_cursor: null}` |
| POST | `/guilds/{guildId}/announcements` | member | 會長、幹部建立公告。必填 `title`、`body_html`，`pinned` 預設 `false`。內文原文含 U+0000 回 400 `GUILD_INVALID`，原文超過 20000 字回 400 `REQUEST_VALIDATION_FAILED`。成功回 201 和公告 |
| PATCH | `/guilds/{guildId}/announcements/{announcementId}` | member | 至少提供 `title`、`body_html`、`pinned` 其中一項。會長可修改全部，幹部修改他人公告時只能傳 `pinned`。內文原文含 U+0000 回 400 `GUILD_INVALID`，原文超過 20000 字回 400 `REQUEST_VALIDATION_FAILED`。成功回 200 和公告 |
| DELETE | `/guilds/{guildId}/announcements/{announcementId}` | member | 會長可刪除任一公告，幹部只能刪除自己的。成功回 204 |
| GET | `/guilds/{guildId}/me/calendar` | member | 現任成員查本人所有啟用角色的公會預約 BOSS 場次，從台灣時間今天零時至下週結束 |
| GET | `/guilds/{guildId}/me/preferences` | member | 我的角色偏好與下個配對週期確認（過濾停用角色，附 `cycle_start`、`cycle_end`） |
| PUT | `/guilds/{guildId}/me/preferences` | member | 整份取代本人啟用角色偏好與週期確認（每角色一筆，空清單全清空），重放須仍為成員 |
| GET | `/guilds/{guildId}/boss-configs` | member | 現任成員讀取公會 BOSS 設定 `items` 及共用的 `require_discord` |
| PUT | `/guilds/{guildId}/boss-configs` | member | 會長與幹部整份取代 `items`。`require_discord` 省略時保留原值，不接受 `null` |
| GET | `/guilds/{guildId}/match-candidates` | member | `?boss_id=`（選填）成員角色設定總覽（會長與幹部） |
| POST | `/guilds/{guildId}/match-runs` | member | 會長與幹部試算或取代草案。必填 `dry_run`，可指定 `cycle`（預設 `NEXT`，補配用 `CURRENT`）、`boss_ids` 與 BOSS `overrides` |
| GET | `/guilds/{guildId}/match-runs` | member | 現任成員分頁查仍存在的生成批次及隊伍摘要，`parties` 只含尚未刪除的隊伍（關團滿 7 天即刪除），整批隊伍都刪除後，批次在下一次每日清理才消失，期間列表可能回傳 `parties: []` 的批次。`status` 可省略，只接受 `GENERATED` |
| GET | `/guilds/{guildId}/match-runs/current-draft` | member | 會長與幹部讀取指定週期的草案與版本。`cycle` 預設 `NEXT`，可用 `CURRENT` |
| POST | `/guilds/{guildId}/match-runs/{runId}/generation` | member | 會長與幹部以 `revision` 確認草案。可在 `overrides` 指定 `party_index`、`leader_character_id` 和完整的 `character_ids` |

### moderation

**尚未開放的端點**　私訊的五條路由、`/stats/online-characters`、問題回報的五條路由、 `/admin/bans`、`/admin/parties` 與 `/admin/guilds` 下的七條路由，以及 `/admin/stats` 與 `/stats/summary`，目前只在整合測試掛載。一般啟動的本機、Demo 和正式環境都沒有這些路由。下列存取等級與回應是前端接入時的契約。後續新管理 API 也等前端接入時才開放（C127、C141）。

系統公告回傳 `id`、`content`、`pinned`、`created_at`。跑馬燈回傳 `id`、`content`、`created_at`。管理端另回 `active` 與 `created_by`（作者帳號已刪除時為 `null`）。公告內容是最多 4000 字的 Markdown，跑馬燈是最多 240 字的純文字。兩者均保留原文，不接受全空白、U+0000 或 `null`。寫入只接受一份 JSON 物件，欄位名區分大小寫。未宣告或重複的欄位、無效 UTF-8、不完整的 Unicode 代理對及尾端多餘資料都回 400。單筆查無回 404（`MODERATION_ANNOUNCEMENT_NOT_FOUND` 或 `MODERATION_NOTICE_NOT_FOUND`）。

兩種公告列表都接受 `limit`、`cursor`，回傳 `items` 和 `next_cursor`，空列表回 `{"items":[],"next_cursor":null}`。最新三則有效置頂排在最前面，其餘依時間排序，兩段都以建立時間及 ID 由大到小排列。第四則起仍保留 `pinned=true`。前端依回傳順序顯示，勿按 `pinned` 重新分組。收到 `system.announcements.changed` 時從第一頁重讀，收到 `system.notice.updated` 時重讀跑馬燈。

回報的公開欄位為 `id`、`title`、`description`、`status`、`developer_reply`（可為 `null`）、`created_at`、`updated_at`。只有管理列表和詳情另含 `contact`、`reporter_account_id`、`visibility`、`hidden_at`、`hidden_by`、`hidden_reason`，除 `visibility` 外皆可為 `null`。兩種列表均使用 `limit`、`cursor`，回傳 `items`、`next_cursor`。排序依 `created_at DESC, id DESC`，公開清單先篩選 `PUBLIC`，再取最新 50 筆並套用游標。

- 提交前提醒「標題與描述會公開，請勿填入個人資料。需要聯絡時，請填在聯絡方式欄位。」全欄位以純文字呈現。標題 128 字、描述 2000 字、聯絡方式 128 字。聯絡方式可省略、為 `null` 或全空白，其他文字不可全空白。
- 已登入訪客和會員提交時可帶 `Idempotency-Key`，重送同樣計入 IP 限流。已辨識的 session 在寫入或重放時失效回 401。匿名忽略冪等鍵。
- `status` 使用 `OPEN`（初始值）、`IN_PROGRESS` 或 `COMPLETED`。省略欄位時保持原值，`developer_reply` 可多行、最多 2000 字，傳 `null` 清除。相同更新保留 `updated_at`。寫入沿用上方的嚴格 JSON 驗證。業務欄位不合法回 400 `MODERATION_BUG_REPORT_INVALID`，管理查詢或更新單筆查無回 404 `MODERATION_BUG_REPORT_NOT_FOUND`。
- `visibility` 預設為 `PUBLIC`。改為 `HIDDEN` 時可傳 `hidden_reason`（1–500 字，不能全空白，`null` 清除，省略保留）。恢復 `PUBLIC` 會清除目前的隱藏資訊。其他更新不得夾帶原因。

封禁、隊伍與公會的管理列表均接受 `limit` 和 `cursor`。預設 20 筆，上限 100 筆。依建立時間與 ID 由大到小排序，回傳 `items`、`next_cursor`。封禁的兩種目標篩選互斥，其餘篩選條件可合併使用。寫入可帶 `Idempotency-Key`，重放前需重驗現有管理資格。

- 封禁回傳 `id`、該輪的 `discord_id` 或 `account_id`、`reason`、`status`、`banned_by`、`banned_until`、`created_at`、`lifted_by`、`lifted_at`。Discord ID 用十進位正整數字串（1 至 64 位，無前導零），避免前端數值精度損失。永久封禁的 `banned_until` 為 `null`，尚未解禁的兩個 `lifted_*` 欄位為 `null`，已刪除的管理員 ID 也可為 `null`。狀態為 `ACTIVE`、`EXPIRED` 或 `LIFTED`。
- 新增封禁使用嚴格 JSON。理由省略、`null` 或全空白時回 `null`，其餘原樣保存並以純文字呈現，最多 500 字。期限省略或 `null` 為永久，指定時必須晚於目前時間。業務欄位無效回 400 `IDENTITY_BAN_INVALID`。目標為本人或其他管理員回 403 `IDENTITY_BAN_ADMIN_PROTECTED`，同種目標已有有效封禁回 409 `IDENTITY_BAN_CONFLICT`。
- 隊伍摘要含 `id`、`title`、`kind`、`type`、`target_name`、`scope`、`guild_id`、`status`、`created_at`、`closed_at`、`close_reason`。管理員強制關閉時原因為 `ADMIN`，個人通知不顯示管理員身分。
- 公會摘要含 `id`、`name`、`is_active`、`member_count`、`created_at`、`disbanded_at`。仍啟用的公會解散時間為 `null`。列表包含已解散的公會，成員數為 0。

| Method | Path | 存取 | 說明 |
|---|---|---|---|
| GET | `/announcements` | public | 分頁列出有效公告 |
| GET | `/announcements/latest` | public | 彈窗用的最新有效公告，按建立時間取一則，忽略置頂 |
| GET | `/notice` | public | 目前有效的跑馬燈 |
| GET | `/bug-reports` | public | 分頁列出最新 50 筆公開回報，含描述和開發者回覆 |
| POST | `/bug-reports` | public | 必填 `title`、`description`，可傳 `contact`。回 201 和公開欄位。每個 IP 每分鐘 3 次 |
| POST | `/webhooks/telegram` | public | Telegram 伺服器專用。未設定 token 回 404，驗證 `X-Telegram-Bot-Api-Secret-Token`，僅處理指定管理員的私訊（[C134–C139](08-confirmed-decisions.md#1-已確認決策)） |
| GET | `/admin/stats` | admin | 即時回傳 `total_users`、`active_parties`，非關閉隊伍皆計入。僅整合測試掛載 |
| GET | `/admin/bans` | admin | 封禁歷史，不列出解除或到期超過 7 天的輪次（讀取期限，過期列由每日清理刪除），永久與仍有效者照常列出，支援 `discord_id` 或 `account_id` 精確比對和 `status` 篩選 |
| POST | `/admin/bans` | admin | `discord_id` 或 `account_id` 必填其一，可傳 `reason`、`banned_until`。僅 Discord 身分可預先封禁，成功回 201 與該筆紀錄 |
| DELETE | `/admin/bans/{banId}` | admin | 只解除指定輪次。成功、已到期或已解除回 204。查無回 404 `IDENTITY_BAN_NOT_FOUND`，結束超過 7 天而已被清理的輪次也回 404 |
| GET | `/admin/parties` | admin | 包含隱藏、公會與已關閉隊伍（關團滿 7 天者在下一次每日清理刪除，無讀取期限），可依 `status` 和 `guild_id` 篩選 |
| DELETE | `/admin/parties/{partyId}` | admin | 強制關閉，成功回 204。已關閉或查無回 404 `PARTY_NOT_FOUND` |
| GET | `/admin/guilds` | admin | 全部公會。可依名稱片段 `q` 和啟用狀態 `is_active` 篩選 |
| DELETE | `/admin/guilds/{guildId}` | admin | 強制解散。成功、已解散或查無都回 204 |
| GET | `/admin/announcements` | admin | 分頁列出所有公告。已停用者依時間排序，不佔置頂名額 |
| POST | `/admin/announcements` | admin | 必填 `content`，可傳 `pinned`（預設 `false`）、`active`（預設 `true`）。成功回 201 與公告 |
| GET | `/admin/announcements/primary` | admin | 與 `/announcements/latest` 指向同一則 |
| PUT | `/admin/announcements/primary` | admin | 只傳 `content`。覆寫最新有效公告的內容回 200，沒有有效公告時新增有效的一般公告回 201。兩者都回傳公告 |
| PATCH | `/admin/announcements/{announcementId}` | admin | 至少指定 `content`、`pinned`、`active` 其中一項。成功回 200 與公告 |
| DELETE | `/admin/announcements/{announcementId}` | admin | 永久刪除指定公告回 204，查無回 404 |
| DELETE | `/admin/announcements` | admin | 永久清除所有公告，包含停用者。原本為空也回 204 |
| GET | `/admin/notice` | admin | 目前有效的跑馬燈及管理欄位 |
| PUT | `/admin/notice` | admin | 只傳 `content`。停用原跑馬燈並新增一則，回 200 與新跑馬燈 |
| DELETE | `/admin/notice` | admin | 停用目前跑馬燈，原本為空也回 204 |
| GET | `/admin/bug-reports` | admin | 分頁查詢全部回報，可用 `status` 篩選 |
| GET | `/admin/bug-reports/{reportId}` | admin | 回報詳情，包含管理欄位 |
| PATCH | `/admin/bug-reports/{reportId}` | admin | 至少提供 `status`、`developer_reply` 或 `visibility` 其中一項。回 200 和公開欄位 |
| GET | `/admin/guides` | admin | 攻略目標列表 |
| GET | `/admin/guides/raid-targets/{targetId}` | admin | 讀取 BOSS 攻略 |
| PUT | `/admin/guides/raid-targets/{targetId}` | admin | 覆寫 BOSS 攻略 |
| GET | `/admin/guides/maps/{mapId}` | admin | 讀取地圖攻略 |
| PUT | `/admin/guides/maps/{mapId}` | admin | 覆寫地圖攻略 |
| DELETE | `/admin/guides/{guideId}` | admin | 刪除攻略 |

### stats、基礎設施

| Method | Path | 存取 | 說明 |
|---|---|---|---|
| GET | `/stats/online` | public | 目前在線連線數（`{"online_count"}`；Redis 異常時降級回 `0`） |
| GET | `/stats/online-characters` | public | 前端接入前僅整合測試掛載。線上角色依 ID 升序，`name, job_class_id, min_level, max_level` 先篩選再以 `limit,cursor` 分頁。`items[]` 只含 `id, player_code, name, job_class_id, level`，另有 `next_cursor`。無法讀取回 503 `STATS_PRESENCE_UNAVAILABLE` |
| GET | `/stats/summary` | public | 僅回 `total_users`，約每分鐘更新。前端接入前僅整合測試掛載 |
| GET | `/livez`、`/readyz` | — | 存活、就緒（不在 `/api/v3` 下） |
| GET | `/metrics` | — | Prometheus（非本機需 bearer token） |
| GET | `/ws` | — | WebSocket 客戶端操作 `subscribe`、`unsubscribe`、`chat.send`（見 design/05 §2.3）。`chat.send` 是唯一的聊天發送方式。私訊用 `direct:{roomId}` 送 `body`，收到 `direct.room_changed` 後重讀清單。隊伍用 `party:{id}:chat`，以目前選取的在隊角色發言。公會用 `guild:{id}`，限現任成員以目前角色傳送 `body_html`，原文含 U+0000 回 `REQUEST_VALIDATION_FAILED` |

## 2. 不實作

| 項目 | 原因 |
|---|---|
| blocklist 三個端點、ready-check | 未納入本專案目前的 API 範圍 |
