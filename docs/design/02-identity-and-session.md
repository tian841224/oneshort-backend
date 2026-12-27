---
description: 身分、session、登入、角色與訪客生命週期的設計與業務規則；改動 identity 模組前先讀
covers:
  - internal/identity/
  - db/queries/identity/
  - db/migrations/20261214061821_guild_membership.sql
  - db/migrations/20261215133656_admin_lists_and_ban_reason.sql
  - db/migrations/20261220130000_history_retention_indexes.sql
  - db/migrations/20261223020000_drop_history_retention_indexes.sql
  - db/migrations/admin_lists_integration_test.go
  - db/migrations/20261215165127_telegram_system_account.sql
  - db/migrations/telegram_system_account_integration_test.go
  - db/migrations/20261222151221_remove_admin.sql
  - db/migrations/remove_admin_integration_test.go
  - internal/app/account_bans_integration_test.go
  - db/migrations/20261220100000_identity_lookup_indexes_and_avatar_https.sql
  - db/migrations/20261221141235_identity_player_code.sql
  - db/migrations/20261221141817_pending_discord_upgrade.sql
  - db/migrations/20261222060000_identity_account_name.sql
  - db/migrations/20261223063000_sessions_moved_to_redis.sql
  - db/migrations/20261225083000_identity_character_removed_at.sql
  - db/migrations/character_removed_at_integration_test.go
  - db/migrations/sessions_moved_to_redis_integration_test.go
  - internal/app/session_redis_integration_test.go
  - db/migrations/identity_integration_test.go
---

# 02 — 身分與 Session（identity 模組）

業務規則基準：本文附錄的[帳號與登入](#附錄帳號與登入業務規則)、[遊戲角色](#附錄遊戲角色業務規則)（只含業務邏輯）。本文定義新架構與刻意變更。

## 1. 身分模型

| 概念 | 說明 |
|---|---|
| Account（帳號） | 一個人。`kind` = `MEMBER`（正式會員）或 `GUEST`（拋棄式訪客） |
| Auth identity（登入方式） | 外部登入提供者綁定，目前只有 `DISCORD`。快速登入的註冊帳號與 PIN 直接存在 `accounts`，不另存 identity row |
| Character（角色） | 遊戲角色。會員可有多個；訪客恰好一個、沒有玩家代碼 |
| Session | 一次登入。只存在 Redis，cookie 只放隨機 token |
| Principal | 每個 request 解析出的呼叫者：`{AccountID, Kind, CharacterID, SessionID}`；未登入為匿名 principal |

## 2. 資料表（schema `identity`）

| 表 | 主要欄位 | 約束 |
|---|---|---|
| `accounts` | `id`, `kind`, `account_name`, `pin_hash`, `created_at`, `upgraded_at`, `guest_expired_at`, `merged_into` | `kind IN ('MEMBER','GUEST')`；`account_name` 只能是大寫英數字 4–16 碼，部分唯一（`WHERE account_name IS NOT NULL`），且與 `pin_hash` 同時為 NULL 或同時有值（`accounts_pin_account_name_ck`）；訪客兩者必為 NULL、沒有 `upgraded_at`；`guest_expired_at` 只有訪客有；`merged_into` 只有會員有、不能指向自己（被指向的帳號刪除時設 NULL） |
| `auth_identities` | `id`, `account_id`, `provider`, `subject`, `created_at` | `UNIQUE(provider, subject)`；`UNIQUE(account_id, provider)`（一個帳號只綁一個 Discord）；`provider IN ('DISCORD')`；帳號刪除時 cascade |
| `characters` | `id`, `account_id`, `player_code`, `name`, `job_class_id`, `level`, `is_primary`, `avatar_url`, `created_at`, `updated_at`, `deleted_at`, `removed_at` | `player_code` 允許空值，有值時必須是 6–8 碼大寫半形英數字且全域唯一，停用仍占用、刪除時清空。`removed_at` 區分已停用與不可逆軟刪除，受 `characters_removed_at_ck` 約束（非空時必滿足 `deleted_at IS NOT NULL AND player_code IS NULL AND NOT is_primary`）；既有資料不回填，維持為已停用（C185）。`avatar_url` 僅保留舊資料供降版，部分查詢仍讀取舊欄位，新版不再寫入、回傳或以此讀取圖示；`name` 1–20 字元（會員角色與訪客暱稱相同）；`job_class_id` 外鍵到 `catalog.job_classes`（`ON DELETE RESTRICT`）；每帳號最多一個未停用的主角色；`level` 1–200；帳號刪除時 cascade |
| `character_icons` | `character_id`, `content_type`, `data`, `version` | 每個角色至多一張，主鍵兼外鍵，刪除角色時一併刪除。檔案限 PNG、JPEG、GIF、WebP，1–524,288 位元組，版本由資料庫依檔案內容產生 SHA-256 十六進位字串 |
| `pending_discord_upgrades` | `session_id`, `upgrade_id`, `token_hash`, `subject`, `expires_at` | `session_id` 為主鍵，對應 Redis 中的 session，沒有外鍵。登出後授權無法再使用，到期後才清除。只存 32 bytes 的權杖雜湊，依 `expires_at` 索引分批清理 |
| `bans` | `id`, `provider`, `subject`, `account_id`, `reason`, `banned_by`, `banned_until`, `created_at`, `lifted_at`, `lifted_by` | `bans_target_ck` 限 `DISCORD` 配 `subject` 或 `ACCOUNT` 配 `account_id`（外鍵參照帳號，禁止連帶刪除），兩者互斥。`reason` 可為 NULL，有值時不得全空白且最多 500 字，受 `bans_reason_ck` 約束。`bans_created_idx` 支援依建立時間及 ID 由大到小分頁。同一種對象的同一個 ID 最多一筆有效封禁（「有效」取決於現在時間，無法寫成約束，由寫入封禁的獨立後台上鎖後檢查）；`banned_until` NULL = 永久、有值時要晚於 `created_at`；解除封禁保留紀錄，寫入 `lifted_at`／`lifted_by`（2026-12-04 Tian 確認）；`banned_by`、`lifted_by` 指向的帳號刪除時設 NULL。解除或到期的紀錄永久保留（C174） |
| `unlifted_account_bans_v` | `account_id`, `banned_until` | 合併帳號本身與目前綁定身分的未解除封禁，呼叫端以注入時間檢查是否到期 |

（`auth_throttles` 已於 2026-12-06 移除；PIN 錯誤節流改存 Redis，見 [ADR-DRAFT-15](../adr/ADR-DRAFT-15-redis-pin-throttling.md)。`sessions` 已於 2026-12-23 移除，session 改存 Redis，見 [§3](#3-session)。）

`identity.character_profiles_v` 提供最新角色資料與 `created_at`，供公會以建立時間決定同級角色的顯示順序。`identity.member_accounts_v` 僅列正式會員的 `id`，讓沒有角色的會員也能使用公會功能。欄位見 [01 §5](01-system-architecture.md#5-公開的唯讀-view跨模組讀取契約)。

時間欄位不設資料庫預設值，一律由程式以注入的 clock 寫入。索引只建外鍵連帶刪除與已知查詢需要的（`characters.account_id`、`bans(provider, subject)`、`bans(created_at DESC, id DESC)`、`accounts.merged_into`、外鍵查找用的部分索引（`bans_account_id_idx`、`bans_banned_by_idx`、`bans_lifted_by_idx`，都只收非 NULL 值）、以及清理排程用的部分與到期索引：`accounts_active_guests_idx`、`accounts_expired_guests_idx`），其他索引在寫對應查詢時再加。

**註冊帳號 `account_name`（C181）** 是會員快速登入時輸入的帳號，屬於帳號，與角色無關。正規化由 `internal/identity` 的 `NormalizeAccountName` 統一定義：去除前後空白 → 轉大寫，不做全形半形轉換，之後只能是 4–16 碼大寫英數字，否則回 400 `IDENTITY_ACCOUNT_NAME_INVALID`。註冊、登入、狀態查詢與首次設定 PIN 都使用這個函式，資料庫另以 `accounts_account_name_ck` 防止不合規的值寫入。

- 全站唯一，設定後不能變更。有 PIN 的帳號一定有註冊帳號，只用 Discord 的會員與訪客則為 `NULL`。
- 註冊帳號只有本人能在 `GET /me` 的 `account.account_name` 看到（未設定時為 `null`）。狀態查詢只回傳查詢者自己輸入的值，登入回應、公開資料、view、即時事件與日誌一律不得出現註冊帳號。
- 申領前先取得交易鎖，再以完整帳號檢查占用，避免唯一索引錯誤把帳號寫進資料庫日誌，見 [ADR-DRAFT-46](../adr/ADR-DRAFT-46-account-name-login.md)。
- migration 若發現已有 PIN 的帳號就中止，不替使用者決定註冊帳號。降版時若仍有註冊帳號也會中止。

**玩家代碼 `player_code`（C178）** 是玩家自行填寫的遊戲內代碼。先去除頭尾空白，檢查 6–8 個半形英數字後轉大寫。允許全字母或全數字，保留前導零，不折疊全形字或其他 Unicode 字元。與註冊帳號、PIN 各自獨立，不能用來登入。後端不呼叫外部服務驗證，不用它查登入狀態、綁定帳號或判斷帳號所有權。

- `characters_player_code_ck` 限定 `COLLATE "C"` 的 `^[A-Z0-9]{6,8}$`，`characters_player_code_uq` 對所有非空值建立唯一索引。申領代碼時先取得交易鎖，再以完整代碼檢查占用，避免資料庫將衝突鍵值記入日誌。並行申領只有一方成功，其餘回 409 `IDENTITY_PLAYER_CODE_TAKEN`，不透露持有人。見 [ADR-DRAFT-45](../adr/ADR-DRAFT-45-player-code-lock.md)。
- 訪客與舊角色未填時為 `NULL`，不上線回填。降版若仍有角色持有代碼，migration 會中止，避免遺失資料。
- 玩家代碼是公開資料（C181）。凡是顯示角色名稱的回應與即時事件都附 `player_code`，包含隊伍、公會、聊天、私訊、通知、線上角色與本人的角色資料。訪客或尚未填寫時為 `null`。唯一例外是聊天訊息的 `mention`，只含 `id` 與 `name`（C186）。
- 角色清單與帳號身分核對共用一個 `REPEATABLE READ` 唯讀快照，避免訪客升級之際由舊 session 讀到新會員資料。建角、編輯及切角在冪等重放前重新核對帳號狀態與種類，不符時回 401 `ACCESS_SESSION_REQUIRED`，不回放原回應。這三條路由使用 `player-code-v2` 區分回應版本，其他模組回應含角色資料的寫入路由使用 `player-code-v1`。以同鍵重送舊版操作時回 409 `IDEMPOTENCY_KEY_MISMATCH`，應先重新查詢狀態。

## 3. Session

| 項目 | 規則 |
|---|---|
| 儲存 | 只存 Redis。`identity:session:<sessionID>` 保存內容，`identity:account-sessions:<帳號ID>` 列出該帳號的有效 session 與到期時間。**是否有效只看後者**，刪除這一個 key 就能登出整個帳號。過期資料由 Redis 自動清除，見 [ADR-DRAFT-48](../adr/ADR-DRAFT-48-redis-sessions.md) |
| Token | 32 bytes 隨機值，base64url。Redis 只存 SHA-256，session ID 由同一個雜湊推導 |
| Cookie | `oneshort_session`，`HttpOnly`、`Secure`、`Path=/`；`SameSite=Lax`（各環境前後端同站）。寫入與清除只在 `platform/httpx` 的 `SetSessionCookie`／`ClearSessionCookie` |
| 訪客期限 | 滑動：最後活動 + 30 分鐘；無絕對上限 |
| 會員期限 | 滑動：最後活動 + 30 天；絕對上限：建立後 90 天 |
| 什麼算活動 | 帶此 session 的任何 HTTP request；WebSocket 心跳（伺服器收到客戶端的 pong） |
| 延展寫入節流 | 上次活動距今超過延展間隔才寫一次，訪客 1 分鐘、會員 10 分鐘；實際到期最多比理論值早一個間隔 |
| Cookie 期限 | 固定設長（訪客 30 天、會員到絕對上限），在 HTTP 延展時一併重設（公開快取的圖片與登入、升級回應除外，見下方說明）；**Redis 內的到期時間才是唯一有效性依據**。這樣只靠 WebSocket 延展時，瀏覽器的 cookie 也不會先過期 |
| 登入時重驗 | 若請求開始時帶有可用的 session，快速登入（含註冊）與 Discord 登入會在取得帳號鎖後重驗該帳號，已結束就回 401 `ACCESS_SESSION_REQUIRED`，不改訪客資料或席位。交易提交後以一次 Redis 操作建立新 session 並撤銷舊的。會員的舊 session 須仍有效，重複送出時只有一次成功。訪客只能結束或升級一次，由資料庫交易保證，不再檢查舊 session |
| 登入後複查 | 建立新 session 後重查封禁與 PIN。若登入期間剛好被封禁或變更 PIN，就刪除新 session 並拒絕登入 |
| 換發 token（輪換） | 只在本人的請求中發生：登入、訪客升級時發新 token 並撤銷舊的。切換目前角色不換 token |
| 撤銷 | 從 Redis 刪除，下一個請求立即失效。接著關閉本機的 WebSocket，再經 `rt:control` 逐筆廣播 `session.revoked`，讓其他 API 執行個體關閉連線。通知只影響連線多快關閉，漏收不影響撤銷結果 |
| 快取 | 不使用。每個請求直接查 Redis。解析器只短暫記住無效 token（見下方） |
| Redis 連不上 | 需要登入的功能、帶有 cookie 的公開寫入與登入本身回 503 `SYSTEM_SESSION_VERIFYING`，附 `Retry-After: 1`，不清除 cookie，恢復後仍是登入狀態。公開讀取改以未登入身分回應。與「查不到 session」分開處理，後者一律視為未登入 |
| 角色異動、封禁 | 不換 token。本人切換或停用目前角色時更新 Redis，下一個請求讀到新角色，進行中的請求沿用送出當下的角色。封禁在登入、綁定、解除綁定或升級時檢查，命中即撤銷該帳號所有 session。獨立後台可在封禁後立刻登出帳號（[附錄 §6](#6-封禁)） |
| 登出 | 撤銷目前 session 並清 cookie。沒有 cookie、token 不認得或已過期也回 204。訪客登出先在同一交易執行 §5.4 並釋放隊伍資格，再撤銷全部訪客 session。若中途失敗，可用同一個 token 重試。session 已過期的訪客由 `identity.guest-expiry` 結束身分 |

**在交易前檢查 session**　寫入功能先查 Redis 確認 session，再開始資料庫交易。交易內鎖定帳號後，只重驗帳號未結束或合併、身分種類未變、目前角色仍屬於該帳號且啟用，以及業務權限。通過檢查後才被撤銷的請求可能完成，之後的請求全部被擋。

**解析與延展的實作**（`internal/identity/session.go`、`session_store.go`）：
- 每個操作是一支 Lua 腳本，建立、換發、撤銷與延展不會只做一半。單次操作最多等 2 秒，任何 Redis 錯誤都轉成 `SYSTEM_SESSION_VERIFYING`。
- `Resolve`：由 token 的 SHA-256 推導 session ID，查詢後核對完整雜湊與到期時間。查不到回匿名 Principal，不回錯誤。
- `Touch`：上次活動距今不到延展間隔就不寫入。否則新的到期時間為「現在 + 滑動期限」，會員不超過絕對上限。有延展時回傳 cookie 應保留的時間（訪客 30 天、會員到絕對上限），HTTP 中介層以同一個 token 重設 cookie，不加 `X-Oneshort-Session`。已撤銷或過期的 session 不延展。延展失敗只記 warn log，不讓請求失敗。
- 到期判斷使用注入的時鐘，Redis 的 TTL 只負責回收空間。
- 登入、升級與建立訪客前，先以短效寫入檢查 Redis 能否建立 session。中斷或記憶體用完時直接回 503，不驗證 PIN、不建立帳號，也不結束訪客身分。
- 快速登入、Discord 回呼和升級確認由處理函式決定是否換發或清除憑證。中介層只在伺服器端延展，不回寫舊 session cookie，包含限流先回 429 的情況。成功切換身分才換發 cookie，封禁且已結束原訪客才要求清除。等待確認、撞碼與其他失敗回應不能用舊 cookie 覆蓋另一分頁已取得的會員憑證。
- 登出時中介層可能先延展並重設 cookie；`ClearSessionCookie` 會移除同一回應中先前寫入的 session cookie，回應只留下刪除指令。
- 可公開快取的圖片回應（`GET /characters/{characterId}/avatar`、`GET /guilds/{guildId}/icon` 的 200）由 `httpx.WritePublicImage` 輸出，會移除中介層延展時寫入的 `Set-Cookie`，避免共用快取把 session token 交給其他使用者。這次延展已寫入伺服器端，cookie 要等下一次延展（超過延展間隔後的非圖片請求）才重設；cookie 本來就設得長，有效性仍以 Redis 內的到期時間為準。
- 減少不必要的查詢：格式不可能是 session token 的 cookie（不是 `crypto.NewToken` 的 43 字元 base64url）直接當成沒登入，`Resolve`、`Logout` 都不查 Redis；查詢後確認無效的 token 由共用的 `principal.SessionParser` 以 SHA-256 記住 10 分鐘（最多 10,000 個），期間內再出現也直接當成沒登入，不查 Redis、不計入來源 IP 的無效 cookie 額度；session 解析由 `httpx.Mount` 放在每個一般路由的處理鏈裡。不存在的路徑（404）與方法不符的請求（405）都不解析 session。寫入請求的 Origin 檢查在解析之前。
- 使用帳號限流的路由須先解析 session。符合 token 格式的請求通過解析防洪後，會查一次 Redis。查無有效 session 時，解析器依上項規則記住無效 token 的摘要。依 IP 限流的公開路由在 session 解析前就檢查 IP 額度，超額時不查 Redis（[framework/07 §6](../framework/07-security.md#6-限流platformratelimit)）。
- HTTP 與 WebSocket 握手在同一執行個體共用解析防洪。相同 token 的並行請求各自通過來源 IP 檢查後，等待進行中的查詢。確認無效後只計入發起查詢的來源一次。Redis 連不上不算無效，也不會被記住。有效身分只能共用「在該請求抵達後才開始」的查詢結果。抵達前已開始的查詢可能讀到剛撤銷或切換前的身分，不可沿用，須等下一次查詢。

**不再有**：refresh token、access token、在 middleware 內輪換、平行 refresh 競態、session 世代號、撤銷 jti 清單。

## 4. 登入流程

### 4.1 建立訪客（`POST /api/v3/guest-sessions`）

- 只有在沒有有效 session 時允許；已登入回 409 `IDENTITY_ALREADY_AUTHENTICATED`（寫入交易前由 `policy.go` 的 `canCreateGuest` 判斷）。
- 輸入：`{name, job_class_id, level}`，三個欄位都必填（大廳訪客也一樣，刻意變更 C50）。暱稱以原始輸入計 1–20 字元，去除前後空白後保存、不能是空白；等級 1–200；職業不存在時由外鍵 `characters_job_class_id_fk` 擋下。不合法回 400 `IDENTITY_PROFILE_INVALID`，`errors[].field` 指出欄位。
- 同一交易建立 `accounts(kind=GUEST)` 與主角色（不接受註冊帳號或玩家代碼），提交後在 Redis 建立 session（滑動 30 分鐘、記錄 user agent 與來源 IP）。若此時 Redis 中斷則回 503，未取得 session 的訪客帳號由排程清除。
- 成功回 201 `{account: {id, kind}, character: {id, player_code, name, job_class_id, level}}`（`player_code` 固定為 `null`），設定 session cookie（期限 30 天）並加上 `X-Oneshort-Session: changed`；token 不出現在 body。
- 依 IP 限流：限流類別 `guest_create`（每小時 20 個、每 10 秒 1 個；數值是程式常數，見 [framework/07 §6](../framework/07-security.md#6-限流platformratelimit)）。
- **前端規則**：只在使用者要做需要身分的操作時呼叫（建隊、申請、加入、發言），單純瀏覽不建立。

### 4.2 快速登入（`POST /api/v3/auth/quick-login`：註冊帳號 + PIN）

- `GET /api/v3/auth/quick-login/status?account_name=...`：正規化後回傳 `{account_name, status}`，其中 `status` 為 `AVAILABLE`（未被使用）或 `REQUIRES_PIN`（已有會員使用）。結果只反映查詢當下，沒有保留帳號。
- `intent` 必填。`register` 只允許註冊或原地升級，`login` 只登入既有會員，兩者不會互相轉換（C180、C181）。`intent` 缺少、為 `null`、空字串或其他值，以及重複鍵、欄位大小寫錯誤等模糊請求都回 400 `REQUEST_VALIDATION_FAILED`。

| 請求用途與帳號狀態 | 呼叫者目前是訪客 | 呼叫者沒有 session |
|---|---|---|
| 註冊，帳號未使用 | **原地升級**（§5.2） | 建立新會員帳號，沒有角色，`character` 為 `null` |
| 註冊，帳號已被使用 | 回 409 `IDENTITY_ACCOUNT_NAME_TAKEN`，保留訪客 | 回相同的 409 |
| 登入，帳號不存在 | 回 401 `IDENTITY_INVALID_CREDENTIALS`，保留訪客 | 回相同的 401，不建立會員 |
| 登入，PIN 正確 | 結束訪客身分，登入原會員（§5.3） | 登入該帳號 |
| 登入，PIN 錯誤 | 回 401 `IDENTITY_INVALID_CREDENTIALS`，訪客 session 不受影響 | 回相同的 401 |

補充規則：
- **已登入的會員再走快速登入**（已確認 Q7）：視為切換帳號。依上表「呼叫者沒有 session」那一欄處理，成功才撤銷目前的會員 session。兩個帳號的資料不合併。Discord 登入同樣適用。
- **註冊**只需要註冊帳號與 PIN，成功後另以 `POST /me/characters` 建立第一個角色。
- **原地升級**必須另帶 `name`、`job_class_id`、`level`、`player_code`，前端先帶入原角色資料供本人確認或修改（§5.2）。非訪客註冊時帶了任一升級欄位就回 400 `REQUEST_VALIDATION_FAILED`，不建立會員，避免訪客身分失效後送出的角色資料被丟棄。登入時忽略這些欄位。
- **登入後的目前角色**是帳號的主角色。沒有主角色時改選其他啟用角色，完全沒有啟用角色時 `character` 為 `null`，仍可登入。異動、停用或刪除角色都不影響帳號登入。
- **註冊撞號**：無論帳號在送出前或寫入交易中被占用，都回 409。即使 PIN 相同，也不驗證對方 PIN、不消耗 PIN 嘗試次數、不切換 session。前端留在註冊視窗提示更換帳號。要登入既有帳號時，須另行返回登入。註冊帳號與玩家代碼同時撞號時，優先回報註冊帳號已被使用。同一訪客並行送出相同註冊帳號時，只有成功的一筆換發會員 session。另一筆的 409 不會重設或清除瀏覽器的 session cookie，即使中介層剛延展訪客 session 也相同。若另一筆在等候帳號鎖時失去舊訪客 session，會重查註冊帳號。已占用回 409 `IDENTITY_ACCOUNT_NAME_TAKEN`，仍可用則回 401 `ACCESS_SESSION_REQUIRED`。
- **其他錯誤碼**：註冊帳號不合法回 `IDENTITY_ACCOUNT_NAME_INVALID`；PIN 格式不正確回 `IDENTITY_PIN_INVALID`；被封禁回 `IDENTITY_ACCOUNT_BANNED`；觸發節流回 `IDENTITY_TOO_MANY_ATTEMPTS`。

PIN：先以伺服器端 pepper（`PIN_PEPPER`）計算 `HMAC-SHA256(pepper, pin)` 轉成 base64url（無填充），再以 `bcrypt`（`DefaultCost`）雜湊儲存（2026-12-06 Tian 確認）。PIN 為 4～6 位數字，見[附錄](#附錄帳號與登入業務規則)。

#### PIN 錯誤節流（刻意變更 C48，2026-12-02 Tian 確認）

PIN 錯誤節流**依來源 IP 與全站失敗次數限制可疑流量，不鎖定帳號**，避免攻擊者透過少量錯誤讓帳號持有人無法登入：

| 層 | key | 門檻（平常） | 結果 |
|---|---|---|---|
| 來源 × 帳號 | 來源 IP（IPv6 以 /64 計）+ 帳號 | 15 分鐘內失敗 5 次 | 這個來源對這個帳號鎖 15 分鐘；其他來源（包括本人）不受影響 |
| 來源 | 來源 IP（IPv6 以 /64 計） | 1 小時內失敗 20 次（不分帳號） | 這個來源的所有 PIN 登入鎖 1 小時（擋同一來源對很多帳號噴灑） |
| 全站 | 全部 PIN 失敗 | 5 分鐘內超過 100 次 | 進入「警戒」30 分鐘：上面兩層門檻減半（來源 × 帳號 2 次、來源 10 次）；同時觸發告警（[framework/11 §6](../framework/11-observability.md#6-告警規則grafana-alerting--telegram)） |

- 被鎖時回 429「嘗試次數過多」（`IDENTITY_TOO_MANY_ATTEMPTS`），附 `Retry-After`；不透露是哪一層。
- 登入成功清除「來源 × 帳號」的計數；「來源」層不清除（避免攻擊者夾雜自己的帳號重置計數）。
- **先預扣、再驗證**：驗證 PIN 前原子地檢查鎖定並把這次嘗試記入「來源」與「來源 × 帳號」兩層，已鎖定就直接拒絕；PIN 正確時退回同一視窗的預扣。各層退額後若低於鎖定當下的門檻，立即解除該層鎖定，即使觸發門檻的是另一筆並行請求。仍達門檻則維持鎖定。PIN 錯誤時保留計數並累加全站計數。並行請求因此拿不到超過門檻的驗證次數；計數視窗已換新時不退回。本人同時送出多個正確 PIN 時可能收到 429，其 `Retry-After` 是完整鎖定時間，實際可能在其他請求驗證通過後就解除。
- 計數與鎖定存於 Redis（key 格式 `pin_throttle:src_acct:{ip}:{account_id}`、`pin_throttle:src:{ip}`、`pin_throttle:global`），以 Lua 腳本搭配注入的 clock 原子更新並設定 TTL 自動過期；Redis 不可用時退回單機記憶體計算（2026-12-06 Tian 確認，見 [ADR-DRAFT-15](../adr/ADR-DRAFT-15-redis-pin-throttling.md)）。預扣、退回與失敗計數皆於資料庫交易外執行，錯誤嘗試不開啟寫入交易。記憶體內的鎖定優先於 Redis（寫入失敗期間建立的鎖定持續有效）。
- 每次成功預扣另存一筆 60 秒的操作紀錄，重送同一操作不重複預扣或退額。退額時若操作紀錄已過期或被淘汰，就保留計數至視窗結束，避免錯退其他嘗試。見 [ADR-DRAFT-43](../adr/ADR-DRAFT-43-pin-attempt-retries.md)。
- 門檻是程式常數（`internal/identity`）。PIN 位數與常見 PIN 不另外限制（Tian 確認）。
- 來源 IP 的取得規則見 [framework/07 §6](../framework/07-security.md#6-限流platformratelimit)；HTTP 層的 `login` 限流照常生效，與本節是兩道獨立的關卡。

### 4.3 Discord

- `GET /api/v3/auth/discord/authorize?intent=login|link`：產生 state 與 PKCE（S256）verifier，以 HMAC-SHA256 簽章放進短效 HttpOnly cookie（5 分鐘，`Path=/api/v3`），回傳授權 URL（`redirect_uri` 指向前端 `/auth/discord/callback`）。`link` 只允許會員呼叫。
- **state 綁定用途與防重放**：`intent` 與發起者（`link` 用帳號 ID，訪客 `login` 用原 session ID）跟 state 一起簽章存在 HttpOnly cookie 中，callback 與綁定入口會驗證簽章、時效、用途及發起者並立即清除 cookie，同時在 Redis（不可用時退回單機記憶體）以一次性消費紀錄防止重放：
  - `GET /auth/discord/callback` 只接受 `intent=login`。登入或非訪客註冊成功回 200，換發會員 session、附 `X-Oneshort-Session: changed`，`upgrade_id` 與 `upgrade_expires_at` 為 `null`。原地升級先回 202，保持原訪客 session。
  - `POST /me/identities/discord`（§4.5）只接受 `intent=link` 的 state，而且目前 session 的帳號必須是發起者。
  - 這可以避免把登入用的授權碼拿去綁定，或反過來。
- `GET /api/v3/auth/discord/callback`：驗 state、向 Discord 交換 token 並讀取 `/users/@me`（無效授權碼回 400 `IDENTITY_OAUTH_FAILED`、Discord 服務失敗回 503 `IDENTITY_DISCORD_UNAVAILABLE`），依下表處理（已登入會員再登入同樣視為切換帳號，撤銷舊 session、不合併資料）。

| Discord 帳號狀態 | 呼叫者目前是訪客 | 呼叫者沒有 session |
|---|---|---|
| 從未綁定 | 回 202 供訪客確認角色資料與補填玩家代碼，確認成功再綁定 | 建立新會員帳號（沒有角色，`character` 為 `null`） |
| 已綁定帳號 X | 結束訪客身分，登入 X。X 沒有啟用角色時 `character` 為 `null` | 登入 X |

Discord 與快速登入帳號共用時，先用註冊帳號與 PIN 登入，再走 §4.5 的綁定流程。不得依玩家代碼自動綁定或登入（已確認 Q8，C32）。

**訪客原地升級（C179）**

1. callback 先辨認 Discord。僅原訪客登入尚未綁定的 Discord 時，回 202 與 `{account, character, guest_ended: null, upgrade_id, upgrade_expires_at}`。帳號仍為訪客，角色保留原暱稱、等級及職業。不發送身分變更標頭。
2. 授權有效 5 分鐘。後端提供專用的 `oneshort_discord_upgrade` cookie（`HttpOnly`、`Secure`、`SameSite=Lax`，限 `/api/v3/auth/discord/upgrade`）。同一 session 新取得的授權取代舊授權。玩家代碼不得進入 URL、OAuth state、cookie 或送給 Discord。
3. 確認後以 `POST /auth/discord/upgrade` 傳入 `{upgrade_id, name, job_class_id, level, player_code}`。同時驗證原訪客 session、授權 cookie、回應的授權編號及期限，重查 Discord 歸屬與封禁。回 200 時依 §5.2 完成升級、清除授權 cookie 並換發會員 session。
4. 取消或一般玩家代碼撞碼保留訪客身分和隊伍資格。取消時停止送出確認，授權到期即失效。格式錯誤或撞碼可在原期限內修改重送，不消耗授權。授權缺漏、過期、被取代或與分頁不符回 400 `IDENTITY_OAUTH_STATE_INVALID`，應重新授權。若已綁至其他帳號或同時被其他帳號搶先綁定，消耗本次授權並回 409 `IDENTITY_DISCORD_TAKEN`。即使該 Discord 同時遭封禁，仍保留原訪客身分及隊伍資格。對方解除綁定後也須重新授權。
5. Discord 仍未綁定且遭封禁時，確認請求依 §4.4 拒絕升級，優先於玩家代碼撞碼。

### 4.4 封禁檢查的範圍

平台會員帳號與 Discord 身分可分別封禁。登入及身分異動都檢查對應帳號與已綁定身分，任一有效即拒絕。

| 入口 | 檢查對象 |
|---|---|
| 快速登入、Discord 登入 | 要登入的帳號 |
| 原地升級（訪客 → 會員） | 升級後要綁上的登入方式 |
| 從訪客登入原會員（§5.3） | 目標帳號 |
| 綁定 Discord（§4.5） | 提出綁定的帳號，與要綁定的 Discord 身分 |
| 解除綁定 Discord | 提出解綁的帳號與已綁定的身分 |

登入、綁定、解除綁定或升級命中有效封禁時，撤銷該帳號的所有 session。封禁由獨立後台寫入，須另外刪除 session 才會立即登出（[附錄 §6](#6-封禁)）。已綁定會員的封禁保留原有隊伍、公會與申請。訪客嘗試登入已遭封禁的其他會員時，保留原訪客身分。

Discord 回呼及確認升級時都要檢查封禁。若訪客使用仍未綁定且遭封禁的 Discord，回 403 `IDENTITY_ACCOUNT_BANNED`，在同一交易使授權失效並依 §5.4 結束訪客、釋放隊伍資格，提交後撤銷其 session。這也適用於回呼後才遭封禁的情形。只有交易確實結束原訪客時，403 回應才清除 session 與升級授權 cookie，並帶 `X-Oneshort-Session: changed` 讓其他分頁同步。

Discord 登入與綁定在帳號鎖之前取該 Discord ID 的共享鎖，獨立後台新增 Discord 封禁時須取獨占鎖。取得鎖後，進行中的綁定不是已完成就是會看到封禁，所以獨立後台提交封禁後再查詢綁定的帳號，就不會漏掉。若封禁先完成，後續交易重驗帳號狀態與封禁後拒絕。解綁在帳號鎖內進行，若它先完成，預先封禁只針對已解除綁定的 Discord ID，不撤銷原帳號的登入。見 [ADR-DRAFT-29](../adr/ADR-DRAFT-29-discord-ban-lock.md)。

### 4.5 綁定與解除綁定 Discord（會員）

一個 Discord 同時只能綁在一個帳號上，不提供帳號合併（[C173](08-confirmed-decisions.md#1-已確認決策)）。

- `POST /me/identities/discord`（帶 Discord 回傳的 `code` 與 `state`，state 必須是 `intent=link`）：綁定。已綁在同一帳號上直接成功（200 `{login_methods}`）；目前帳號已綁其他 Discord 回 409 `IDENTITY_DISCORD_ALREADY_LINKED`；該 Discord 已綁在另一個帳號回 409 `IDENTITY_DISCORD_TAKEN`，要先到原帳號解除綁定。這個 Discord 身分有有效封禁時先判斷封禁，回 403 `IDENTITY_ACCOUNT_BANNED` 並撤銷提出綁定的帳號所有 session；綁定衝突不撤銷任何帳號的 session。同時綁定同一個 Discord 的並發請求，由 Discord 身分鎖與唯一約束保證只有一個成功，其餘回 `IDENTITY_DISCORD_TAKEN`。
- `DELETE /me/identities/discord`：解除綁定（已無綁定時具冪等性，回 204）；不能移除最後一個可用登入方式。帳號沒有 PIN 時回 409 `IDENTITY_LAST_LOGIN_METHOD`，有 PIN 就一定有註冊帳號，與角色無關。解除後，其他帳號可以綁定同一個 Discord。

## 5. 訪客生命週期

### 5.1 權限（由各模組 Policy 檢查 `Principal.Kind`）

| 允許 | 不允許 |
|---|---|
| 建立／加入／申請公開即時隊伍（一般、快速） | 預約隊伍、公會隊伍 |
| 在自己參與的隊伍聊天、大廳聊天、與其他帳號私訊 | 公會的任何功能 |
| 編輯自己的訪客角色（暱稱、職業、等級、頭像） | 新增第二個角色、設定 PIN |
| 讀寫隊伍攻略狀態（自己參與的隊伍） | — |
| 讀自己的通知與參與歷史 | 綁定 Discord（改走 Discord 登入，依 §4.3 區分註冊和登入） |

`allow_unlinked=false` 的隊伍：訪客與「只有快速登入、沒綁 Discord」的會員都不能加入。

### 5.2 原地升級（訪客 → 會員）

同一交易：
1. `accounts.kind = MEMBER`、`upgraded_at = now()`；快速登入時寫入 `account_name` 與 `pin_hash`，Discord 時新增 `auth_identities`。
2. 沿用訪客帳號、角色 ID 與頭像。快速登入與 Discord 都由本人確認或修改原暱稱、職業、等級，補上玩家代碼後成為主角色。以 Discord 升級的帳號沒有註冊帳號，之後可在首次設定 PIN 時設定。

同一訪客只能升級一次，由資料庫交易保證。提交後以一次 Redis 操作發新的會員 session（30 天滑動、90 天上限從此刻起算）並撤銷該帳號所有舊訪客 session，再廣播撤銷。若此時 Redis 中斷則回 503，帳號已升級，使用者重新登入即可。

隊伍成員資格、申請、隊長身分、聊天、通知全部原封不動。私訊沿用相同帳號，保留對話、未讀狀態與禁止再開聊的紀錄。

### 5.3 訪客登入既有帳號

快速登入與 Discord 登入依 [C84–C86](08-confirmed-decisions.md#1-已確認決策) 和 [ADR-DRAFT-23](../adr/ADR-DRAFT-23-guest-lifecycle.md) 結束一次性訪客身分。登入既有會員時，會員只使用自己的角色、席位、申請、看房資格、通知、私訊與組隊紀錄。即使會員沒有可用角色，也不接收訪客角色。

登入交易依 ID 升序對雙方帳號取得 `FOR NO KEY UPDATE`，檢查身分和封禁狀態。登入用的會員角色以 `FOR SHARE` 重讀，允許已鎖住隊伍的交易完成通知外鍵檢查。通過檢查後，依 §5.4 結束訪客。若寫入或提交失敗，整筆交易回滾，保留原訪客的 session、席位與申請。只有提交成功才換發會員 session、撤銷訪客 session 並廣播。

`POST /auth/quick-login`、`GET /auth/discord/callback` 與 `POST /auth/discord/upgrade` 回 200 時都包含 `{account, character, guest_ended}`，Discord 額外的授權欄位見 §4.3，帳號沒有啟用角色時 `character` 為 `null`。從訪客登入既有會員時，前端只在這次顯示提示，不新增會員通知。其他登入、註冊及原地升級回傳 `guest_ended: null`。舊欄位 `guest_merge` 已移除。

| `guest_ended` 欄位 | 用途 |
|---|---|
| `left_party` | 此次登入是否讓訪客離隊。交接隊長或無人接手而關團都算離隊，只有看房時為 `false` |
| `cancelled_applications` | 這次因訪客身分結束取消的待審申請數，排除其他申請人和已結案的申請 |

例如，會員在等甲隊審核，登出後用訪客加入乙隊。登入原會員時，訪客離開乙隊，會員的甲隊申請仍有效，回傳 `{"left_party":true,"cancelled_applications":0}`。如果訪客只申請乙隊且仍在等審核，登入時會取消訪客的乙隊申請，回傳 `{"left_party":false,"cancelled_applications":1}`。若隊長已先處理申請，則依鎖定隊伍後的實際狀態計算。

### 5.4 過期與自動移出

訪客登出、成功登入既有會員、在回呼或確認升級時因未綁定的 Discord 遭封禁而被拒絕及開發用身分切換會立即執行。排程 `identity.guest-expiry` 每 5 分鐘從資料庫列出建立滿 30 分鐘的訪客，再分批查 Redis 找出沒有有效 session 的帳號，每個帳號使用獨立交易。全部查完才開始處理，途中 Redis 連不上就跳過整輪，不結束也不清除任何訪客。已標記過期卻仍有未釋放資格的舊帳號也會被選入，保留原本的過期時間。訪客離線滿 30 分鐘後，最晚約 35 分鐘釋放席位。單筆交易逾時只影響該帳號，排程本身未取消時繼續下一筆。

1. 排程用 `FOR NO KEY UPDATE SKIP LOCKED` 鎖帳號，其他入口用 `FOR NO KEY UPDATE`。訪客失去全部 session 後不會再取得新的，所以查詢 Redis 後不必在交易內重查。
2. 首次過期時寫入 `guest_expired_at`。登出與登入入口在交易成功後才撤銷訪客所有 session 並廣播，回滾時 session 保持有效。組裝根透過 `identity.Wire(guild, party, messaging, moderation)` 註冊處理方法，啟動前以 `Validate` 檢查。party 的 `OnGuestExpired` 沿用原交易，透過 `party.guest_activity_v(account_id, party_id)` 找出受影響隊伍，去重後按 ID 升序鎖定，再查目前資格。
3. 取消訪客所有待審申請，原因為 `GUEST_EXPIRED`。清除本人的看房紀錄和密碼檢視授權，撤銷失去資格的訂閱。其他帳號的看房資格不受影響。
4. 隊員以 `GUEST_EXPIRED` 離隊，通知仍在隊的原隊長（C160）。訪客隊長離開時，由席位最前的其他玩家接任，跳過手動佔位，不另發接任通知。無人可接才以 `LEADER_EXPIRED` 關團。關團沿用 [隊伍規則](03-party.md#32-離隊與關閉原因對照事件與收件者)，包含取消其他待審申請和清除全房看房資格。
5. 在同一交易呼叫 messaging 的 `LeaveDirectRooms`，讓訪客離開所有私訊聊天室。對方只能看保存期內的歷史訊息及離開，雙方永久停止收送。一般會員登出不會退出私訊。

### 5.5 清除

`identity.guest-expiry` 每一輪處理完 §5.4 後，接著分批清除過期訪客。前一步有失敗也會執行清除，任一步有成功處理的帳號時回報部分失敗。掃描時和鎖住帳號後都確認 `party.guest_activity_v` 已沒有殘留資格，並透過 `party.character_participation_v` 確認曾參與的隊伍都已關閉**超過** 72 小時。先前離隊也要等，單純看房或申請不算參與。

刪除前在同一交易呼叫 messaging 的 `OnGuestPurging`。若仍有未滿 24 小時的大廳或隊伍訊息，或訪客參與的私訊聊天室中任一方仍有發送未滿 7 天的訊息，這次先保留帳號，讓其他玩家仍能看到原訪客名稱。關團仍會立即清除該隊訊息。符合清除條件時才刪除帳號，角色、申請、參與紀錄、通知和訊息隨外鍵一併清除。空的私訊聊天室不延後清除，對方仍可離開，清單中的 `peer` 為 `null`，`peer_left` 為 `true`。

## 6. 對其他模組的公開介面（`internal/identity` 主套件）

`identity.API` 指 `*identity.Module` 的匯出方法（[ADR-DRAFT-14](../adr/ADR-DRAFT-14-flat-go-modules.md)），消費端可直接呼叫或定義只含所需方法的小介面。

| 介面 | 方法（摘要） | 誰用 |
|---|---|---|
| `identity` 公開方法（消費端可定義小介面） | `GetCharacterForAction(ctx, q, accountID, characterID)`：驗證角色屬於帳號、未刪除（不上鎖）；`LockCharacterForAction(ctx, tx, accountID, characterID)`：同上並 `FOR SHARE`；`GetAccountKind(ctx, q, accountID)`；`CountMembers(ctx, q)` 統計正式會員（排除歷史上已合併的空殼帳號），含無角色與已封禁的會員（C140） | party、guild、stats |
| `ListOnlineCharacters(ctx, q, sessionIDs, filter OnlineCharacterFilter)` | 先查 Redis 取得有效 session 的目前角色，再由資料庫讀取公開資料，不可在交易內呼叫。Redis 連不上時回錯誤。依角色 ID 去重並升序分頁。`OnlineCharacterFilter` 可指定名稱、職業、等級上下限、上一頁最後角色 ID 和筆數。`OnlineCharacter` 僅含角色 ID、玩家代碼、名稱、職業與等級 | stats（線上名單） |
| `FindDirectPeer(ctx, q, characterID)` | 依啟用角色查詢可私訊的帳號，回傳帳號 ID 與是否找到。排除歷史上已合併、過期或封禁的帳號，會員可離線。訪客離線後要等 `identity.guest-expiry` 標記過期才排除，最多延遲約 5 分鐘 | messaging（開聊、判斷聊天 tag 對象能否收到通知） |
| `MaxCharacterNameLen` | 角色名稱的長度上限，供 stats 的契約測試核對請求欄位宣告的數字 | stats（測試） |
| `identity.direct_peers_v(id)` | 排除已結束的訪客與歷史上已合併的帳號。目前沒有查詢使用；個別角色收送資格由身分方法重驗 | messaging |
| `HasDirectCharacter(ctx, q, accountID)` | 依相同帳號條件確認仍有任一啟用角色，允許初次開聊的角色已停用 | messaging（私訊發言） |
| `LockCurrentCharacter(ctx, tx, principal, related...)` | 發言交易以 `FOR NO KEY UPDATE` 鎖帳號，有 tag 對象時依 ID 升序一起鎖定對方帳號，取得鎖後重驗帳號存續狀態與目前啟用角色。此鎖允許入隊交易檢查通知收件帳號的外鍵 | messaging（大廳、隊伍與公會聊天的發言及重送） |
| `GetCurrentPrincipal(ctx, q, principal)` | 在呼叫端的讀取快照重新核對帳號存續、身分種類與目前角色歸屬，不重查 session。允許沒有目前角色，帳號已結束或種類不符回 401 | messaging（私訊清單、歷史與訂閱）、moderation（已登入回報者的重放授權） |
| `LockSession(ctx, tx, principal)` | 在呼叫端交易以 `FOR NO KEY UPDATE` 鎖定帳號，讓取得隊伍鎖的交易仍可完成通知收件帳號的外鍵檢查。取得鎖後重驗帳號存續狀態與身分種類，回傳最新 Principal。允許沒有目前角色 | messaging（通知異動、私訊已讀與離開）、guild（公會、成員、公告、配對設定與建立草案）、party（隊伍操作）、moderation（已登入者提交回報）、identity（`LockOwnedCharacter`、`LockOwnedCharacters`） |
| `LockSessionWithAccounts(ctx, tx, principal, related)` | 單一語句依 ID 升序用 `FOR NO KEY UPDATE` 鎖住操作者和相關帳號，再驗證操作者的帳號，等候期間結束就回 401 `ACCESS_SESSION_REQUIRED`。成功時回傳最新 Principal。呼叫端重讀其他帳號的角色歸屬。見 [ADR-DRAFT-21](../adr/ADR-DRAFT-21-session-lock-and-party-notifications.md) | messaging（私訊開聊與發言）、party（審核申請、預約改即時）、guild（確認配對草案，含幹部換人） |
| `LockCharacters(ctx, tx, ids)` | 在帳號鎖之後、公會與隊伍鎖之前，以單一語句依 ID 升序 `FOR SHARE` 鎖定並回傳角色，含已停用角色，找不到的不回傳 | party（審核申請、離隊、預約改即時、整組取代席位）、guild（配對偏好、確認草案） |
| `LockOwnedCharacter(ctx, tx, principal, characterID)` | 鎖帳號並重驗其狀態，鎖定名下指定角色，回傳角色與最新 Principal | party（申請等單一角色操作） |
| `LockOwnedCharacters(ctx, tx, principal, ids)` | 鎖帳號並重驗其狀態，再以單一查詢依 ID 升序鎖定本人角色，確認全數存在且可用，回傳最新 Principal | party（帶同行角色建隊，含單人） |
| `LockCharacterShared(ctx, tx, characterID)` | 以共享鎖鎖定任一帳號名下的角色（含已停用），避免申請人取消時角色被同時修改或刪除，找不到時回 `IDENTITY_CHARACTER_NOT_FOUND`。呼叫端先取得帳號鎖 | party（自行取消申請、隊聊發言） |
| `ListDiscordAccountIDs(ctx, q, ids)` | 批次回傳已綁定 Discord 的帳號 ID | party（修改加入資格）、guild（公會要求綁定時，供試算、建立及確認草案檢查） |
| `HasDiscordIdentity(ctx, q, accountID)` | 帳號是否綁定 Discord | party（`allow_unlinked` 檢查） |
| `Wire(parties PartyLifecycle, messaging MessagingLifecycle)` | 註冊訪客離隊、私訊離開與清除前的訊息期限檢查 | 組裝根 |
| `Validate()` | 檢查完整服務必要依賴及 `Wire` 是否已明確設定；失敗時不開始服務 | 組裝根 |
| `DefaultDemoAccounts()` | 回傳三種示範身分的帳號與角色定義，供建立資料及核對固定身分 | CLI 組裝根、guild（示範公會）、party（示範隊伍） |
| `NewSeeder(SeederDeps)`／`Seeder.SeedDemo(ctx, accounts)` | 輕量寫入器，回傳 `SeedCounts` 中的 `Accounts`、`Characters`、`Guilds`、`Parties`。僅寫入身分時可省略 `SeederDeps.Guild` 和 `SeederDeps.Parties` | CLI 組裝根 |
| `DemoGuildSeeder` | `SeedDemoGuild(ctx, tx, owners)` 接收已鎖定且啟用的示範角色 ID 與帳號 ID 對照，在建隊前沿用同一交易建立示範公會與初始成員，回傳新增公會數 | guild 實作，identity 呼叫 |
| `DemoPartySeeder` | `SeedDemoParties(ctx, tx, owners)` 接收已鎖定且啟用的示範角色 ID 與帳號 ID 對照，沿用交易回傳新增隊數 | party 實作，identity 呼叫 |
| `principal.Resolver`（介面定義在 `platform/principal`，identity 實作） | `Resolve(ctx, cookieToken) (Principal, error)`（無效 token 回匿名，Redis 連不上回 `ErrSessionVerifying`）、`Touch(ctx, sessionID) (principal.Extension, error)`（有延展時回傳 cookie 應保留的時間）；供 httpx 中介層與 WebSocket gateway 使用 | 組裝根注入 platform |
| `identity.PartyLifecycle` | 包含 `GuestLifecycleHook`，訪客結束時退出隊伍 | party 實作，identity 呼叫 |
| `identity.MessagingLifecycle` | 包含 `GuestPurgeHook` 與 `LeaveDirectRooms(ctx, tx, accountID) error`。訪客結束或最後一個角色停用時，沿用已鎖定帳號的交易退出私訊 | messaging 實作，identity 呼叫 |
| `identity.GuestLifecycleHook` | `OnGuestExpired(ctx, tx, accountID) (leftParty bool, cancelledApplications int, err error)` | party 實作，identity 呼叫 |
| `identity.GuestPurgeHook` | `OnGuestPurging(ctx, tx, accountID) (canPurge bool, err error)` | messaging 實作，identity 呼叫 |

## 7. 角色

- 規則（職業白名單、等級 1–200、主角色、軟刪除、玩家代碼唯一）沿用[附錄](#附錄遊戲角色業務規則)。
- **建立與修改代碼規則**（2026-12-06 Tian 確認）：`POST /me/characters` 建立會員角色時玩家代碼必填。帳號已有啟用角色時新角色 `is_primary=false`，不改目前角色；帳號沒有任何啟用角色時（例如剛註冊、或全部角色都已停用），新角色自動成為主角色，也成為目前 session 的目前角色；`PATCH /me/characters/{characterId}` 只允許修改為合法的玩家代碼，不允許傳 `null` 清空。重新啟用已停用角色（`is_active=true`）會清除 `deleted_at` 並維持 `is_primary=false`。
- **玩家代碼的占用與補填（C178）**　切換角色或 `PATCH is_active=false` 保留占用。本人可改成未使用的玩家代碼，成功提交時立即釋放舊碼，送相同代碼不衝突。不得傳入空字串或 `null` 清除。只有 `DELETE` 會在不可逆軟刪除時釋放目前的玩家代碼，先停用再刪除也一樣。
- **停用與刪除的區分（C185）**　`PATCH is_active=false` 為可逆停用，角色仍出現在 `GET /me/characters`（`is_active=false`）、保留 `player_code` 與圖示資料（停用期間公開讀圖回 404，重新啟用後恢復），可再編輯／補碼重新啟用，`PATCH /me/session` 回 409 `IDENTITY_CHARACTER_UNAVAILABLE`。`DELETE /me/characters/{characterId}` 為不可逆軟刪除：寫入 `removed_at`、確保 `deleted_at` 有值（已停用角色保留原停用時間）、清空 `player_code`、設 `is_primary=false` 並同步刪除 `identity.character_icons` 資料列；資料庫仍保留角色列供歷史隊伍／聊天／通知透過 `character_profiles_v` 顯示。已刪除角色不會出現在 `GET /me/characters`，重複 `DELETE` 冪等回 204（不寫資料庫、不重發事件）；對已刪除角色呼叫 `PATCH /me/characters/{characterId}` 或 `PATCH /me/session` 一律回 404 `IDENTITY_CHARACTER_NOT_FOUND`。既有未標記 `removed_at` 的舊資料維持視為已停用。
- **無碼會員角色**　登入、查看及單純停用均不強迫補填。切換至該角色前先以 `PATCH /me/characters/{characterId}` 補填，再送 `PATCH /me/session`。編輯（含上傳或清除圖示）或重新啟用無碼角色須在同一次 PATCH 補填。格式不合或需要補碼時回 400 `IDENTITY_PLAYER_CODE_INVALID`，建角或 Discord 升級請求缺少必填欄位則回 400 `REQUEST_VALIDATION_FAILED`。
- **訪客限制**：訪客只能呼叫 `GET /me/characters`、`PATCH /me/characters/{characterId}`（僅能修改 `name`、`job_class_id`、`level`、`icon_base64`，傳 `player_code` 或 `is_active` 回 403 `ACCESS_MEMBER_REQUIRED`）與 `PATCH /me/session`。
- **停用目前角色與主要角色保護**：欲停用目前主要角色且帳號仍有其他啟用角色時回 409 `IDENTITY_PRIMARY_CHARACTER_PROTECTED`；沒有其他啟用角色時允許停用，提交後清空該帳號所有 session 的目前角色。即使清空失敗，讀取時也會排除已停用的角色。
- **私訊身分**　同帳號的角色與裝置共用對話和未讀狀態。只要還有啟用角色就保留私訊，雙方看到的角色固定為初次開聊時選定的角色，切角或停用其中一個角色都不會揭露其他角色。停用最後一個角色時，在同一交易離開所有私訊聊天室。重新啟用或新增角色也不能與原對象重開私訊。
- **停用或軟刪除的角色與隊伍**：已在隊伍中的成員資格保留；但不能再用它建立隊伍、申請、直接加入，申請在審核通過時也會重驗並拒絕（`identity.LockCharacterForAction` 對已停用或已刪除角色回 `IDENTITY_CHARACTER_UNAVAILABLE`）。
- 角色更新**不再發布投影事件**：其他模組的顯示一律 JOIN `character_profiles_v`，自動拿到最新值。
- 角色更新（`PATCH /me/characters/{characterId}` 有實際異動時）與軟刪除（`DELETE /me/characters/{characterId}` 尚未標記 `removed_at` 時，包含刪除已停用角色）會在同一個交易內透過 outbox 發送 `character.updated` 即時事件到 `account:{id}`，payload 帶完整顯示欄位 `{character_id, player_code, name, job_class_id, level, is_active}`（訪客 `player_code` 為 `null`），不含註冊帳號（2026-12-07 Tian 確認，2026-12-25 補充 C185）。
- 切換目前角色：`PATCH /me/session { current_character_id }`，同時設為主角色，提交後更新 Redis 中這個 session 的目前角色（不換發 session cookie）。並行切換時以資料庫提交的先後為準，較舊的結果不會蓋掉較新的。
- **角色 ICON（C175）**　建立或編輯時可用 `icon_base64` 上傳本機圖檔，省略保留原值，`null` 清除。`GET /me` 的目前角色與 `GET /me/characters` 回傳 `icon_version`。值為 `null` 時前端直接顯示內建圖示，有值才請求公開的 `GET /characters/{characterId}/avatar?v=<icon_version>`，404 則退回內建圖示。預覽在本機完成。檔案限制與儲存詳見 [ADR-DRAFT-41](../adr/ADR-DRAFT-41-uploaded-icons.md)。

### 設定／更新 PIN

- `PUT /me/pin`（僅限會員）：請求 `{ pin, current_pin, account_name }`。帳號已有 PIN 時 `current_pin` 必填，缺少或格式不對回 400 `IDENTITY_PIN_INVALID`（`errors[].field` 為 `current_pin`），比對錯誤回 401 `IDENTITY_INVALID_CREDENTIALS`；比對前套用與快速登入相同的 PIN 錯誤節流（§4.2，以來源 IP 與帳號為 key，計數共用），觸發時回 429 `IDENTITY_TOO_MANY_ATTEMPTS`。帳號第一次設定 PIN 時不需要 `current_pin`，但必須提供 `account_name`，缺少或不合法回 400 `IDENTITY_ACCOUNT_NAME_INVALID`，已被使用回 409 `IDENTITY_ACCOUNT_NAME_TAKEN`，兩種情況都不寫入 PIN。帳號已有 PIN 時再傳 `account_name` 回 400，註冊帳號不能變更。
- 成功回 204。第一次設定同時寫入 `account_name` 與 `pin_hash`，保留所有 session 與 cookie。變更既有 PIN 時先撤銷該帳號所有 session（包含目前這個）並廣播，再更新 `pin_hash`，避免 PIN 已變更而舊裝置仍有效。提交後再撤銷一次，涵蓋這段期間用舊 PIN 登入的裝置。Redis 一開始就連不上時回 503，PIN 不變。提交後才連不上也回 503，此時新 PIN 已生效，用新 PIN 登入並再變更一次即可確保其他裝置登出。成功的回應清除 session cookie 並加上 `X-Oneshort-Session: changed`，必須重新登入。舊 PIN 比對錯誤時 session 與 cookie 都不變。

## 8. 開發用端點與示範資料

- **`POST /api/v3/dev/sessions`（僅 `APP_ENV=local` 掛載）**：`public` 存取等級（預設 `write` 限流），請求 `{ account_name, name?, job_class_id?, level? }`；`identity.Module` 內另有 `AllowDevSessions` 旗標防護，非 `local` 環境一律回 404。
  - 註冊帳號已存在：免 PIN 登入該帳號並選用主角色（沒有啟用角色時 `character` 為 `null`）；仍會檢查有效封禁（撤銷該帳號所有 session 並回 `IDENTITY_ACCOUNT_BANNED`）。
  - 註冊帳號不存在：自動建立會員帳號（PIN 為 `1234`）與主角色（未指定欄位預設 `name=account_name`、`job_class_id=0` 初心者、`level=100`），玩家代碼使用新角色 UUID 的末四個位元組轉成大寫十六進位。
  - 若呼叫端原本帶有有效 session，訪客依 §5.4 結束身分，會員於 commit 後撤銷舊 session 並廣播，設定新會員 session cookie 與 `X-Oneshort-Session: changed`。
- **`oneshort seed` 僅允許 `APP_ENV=local` 與 `demo`，一律拒絕 `production`。** 以輕量設定 `config.LoadSeed()`（`APP_ENV`、`DB_URL`、`PIN_PEPPER`）啟動，在同一交易冪等寫入兩個一般會員（註冊帳號 `ADMIN01`，以及有兩個角色的 `DEMO01`）與訪客。會員帳號公開 PIN 為 `1234`，`seed` 不連 Redis，也不建立 session，示範訪客沒有登入狀態，建立滿 30 分鐘後會由排程結束身分。外鍵缺少職業時提示先執行 `oneshort seed-catalog`。
- 新建示範會員的玩家代碼分別使用 `DEMO0001`、`DEMO0002`、`DEMO0003`，不覆寫既有角色。首次建立示範會員時，註冊帳號或任一玩家代碼已被使用或同時被其他人註冊，就略過該帳號與所有角色，既有帳號不受影響。同一交易中，只有兩個示範會員身分都符合時才建立示範公會。即使略過建會，仍依各自的角色資格補建隊伍。重跑規則見 [framework/10 §2.3](../framework/10-deployment-environments.md#23-示範資料)。

---

## 附錄：帳號與登入業務規則

> 本附錄定義帳號、登入方式、Discord 綁定、登出及封禁的業務規則。本附錄內的「§N」指本附錄的第 N 節。

### 1. 帳號與角色

- 帳號（actor）可以有多個遊戲角色（見 [遊戲角色業務規則](#附錄遊戲角色業務規則)），其中一個是目前使用的角色。
- 帳號的登入方式：快速登入（註冊帳號＋PIN）、Discord。帳號可同時擁有兩種。
- 「目前使用的登入方式」只供顯示與稽核，**不能**作為權限依據。
- 帳號只分會員與訪客，本服務沒有管理員身分（C182）。帳號可能被封禁（§6）。

### 2. 快速登入

- 先以註冊帳號查詢狀態：`AVAILABLE`（未被使用，可註冊）、`REQUIRES_PIN`（需輸入 PIN）。
- 註冊帳號為 4～16 個半形英數字，不分大小寫（一律轉大寫），全站唯一，設定後不能變更，只有本人看得到。
- 註冊明示 `intent=register`。未登入者只填註冊帳號與 PIN，建立沒有角色的會員。訪客另須確認顯示名稱、職業、等級與玩家代碼，依 §5.2 原地升級。被占用時保留訪客並提示更換帳號。
- 登入明示 `intent=login`。僅驗證已有 PIN 的既有帳號，無法藉此註冊。
- PIN 為 4～6 位數字，只保存雜湊。
- 防爆破：依來源 IP 與全站失敗次數節流，不鎖本人（C48，規則見本文 §4.2）。
- 登入成功回傳帳號與目前角色，目前角色為主角色。登入看帳號不看角色：沒有啟用角色時照樣登入，只是沒有目前角色，登入後可新增或重新啟用角色。

### 3. Discord 登入

- 標準 OAuth 流程（含 state 與 PKCE 防護）。
- Discord 帳號已綁定 → 直接登入該帳號。
- 未綁定時，訪客須再確認角色與玩家代碼才會升級。其餘情況建立新帳號。
- 以 Discord 登入**不需要**已有遊戲角色；沒有角色時「目前角色」為空，仍視為已登入。
- 不得以玩家代碼自動綁定 Discord（已確認 Q8，C32）。要共用帳號，先用 PIN 登入再綁定。

### 4. 綁定與解除綁定

#### 4.1 綁定 Discord

- 已登入的帳號（目標帳號）可綁定 Discord。
- 該 Discord 未綁定，或已綁在自己身上 → 直接成功。
- 該 Discord 已綁在別的帳號 → 拒絕（`IDENTITY_DISCORD_TAKEN`），要先到原帳號解除綁定；不合併帳號、不搬移任何資料。
- 該 Discord 身分有有效封禁 → 先於「已綁在別的帳號」判斷，回封禁錯誤。
- 目前帳號已綁另一個 Discord → 拒絕（`IDENTITY_DISCORD_ALREADY_LINKED`）。

#### 4.2 解除 Discord

- 如果帳號沒有快速登入 PIN（Discord 是唯一登入方式），不能解除。
- 只用 Discord 的會員須先設定註冊帳號與 PIN 才能解除。帳號有沒有角色不影響解除。
- 解除後，該 Discord 可由其他帳號綁定。

### 5. 目前角色與登出

- 可切換目前使用的角色；帳號沒有啟用角色時不能切換。
- 登出：撤銷目前裝置的登入並清除登入狀態；登入已過期時也會清除 cookie。不影響其他裝置。
- 身分切換（登入、登出）後，即時連線必須重新建立。切換目前角色不換發 cookie，也不需要重新連線（C167）。
- 已登入使用者與未登入訪客是兩種不同身分；訪客規則見 [隊伍業務規則](03-party.md#附錄隊伍業務規則) §11。

### 6. 封禁

- 封禁有到期時間：未設定為永久；到期後立即失效，不需要等清理。
- 被封禁的帳號不能登入、綁定、解除綁定或升級。既有 session 撤銷前仍可使用並延續，見下方說明。Discord 與快速登入共用同一個封禁結果。
- 封禁由獨立後台建立與解除（C182），本服務只讀取 `identity.bans` 並執行封禁結果。對象可為既有會員帳號，或完整的 Discord ID（含尚未綁定者），兩種封禁各自獨立，任一有效就擋下登入（C128、C176）。
- 登入、綁定、解除綁定或升級命中有效封禁時，在交易結束後撤銷該帳號所有 session，先關閉對應的本機連線，再逐一廣播撤銷。若漏收通知，下一次 WebSocket 操作、定期驗證或重新訂閱時會以 4401 關閉。解禁或到期後須重新登入，原有公會、隊伍與申請保留。
- 獨立後台提交封禁後，刪除 Redis 的 `identity:account-sessions:<帳號ID>`，再發布 `account.sessions_revoked`，所有裝置立刻登出並斷線（C183）。封禁當下正在處理的請求可能完成，之後的全部回 401。封禁 Discord ID 時對目前綁定的帳號照做，未綁定則只阻擋登入。步驟見 [ADR-DRAFT-48](../adr/ADR-DRAFT-48-redis-sessions.md#獨立後台讓帳號立刻登出)。
- 只寫入封禁紀錄而未刪除 session 時，要到下一次登入、綁定、解除綁定或升級才會撤銷。
- 封禁紀錄在解除或到期後仍永久保留，不影響之後登入（C174）。

### 7. 開發用登入

- 開發／測試環境提供免 PIN 的示範帳號登入；Demo、正式環境或無法判斷的環境一律不可用。公開展示站使用一般快速登入。

### 8. 錯誤情境

| 情境 |
|---|
| 未登入、登入已失效或被撤銷 |
| 帳號已被封禁 |
| 嘗試次數過多 |
| 註冊帳號、玩家代碼或 Discord 綁定衝突 |
| 沒有啟用角色時切換目前角色，或沒有設定 PIN 時解除 Discord |
| Discord 服務呼叫失敗 |

## 附錄：遊戲角色業務規則

> 本附錄定義遊戲角色與職業的業務規則。本附錄內的「§N」指本附錄的第 N 節。

### 1. 角色

| 欄位 | 說明 |
|---|---|
| 遊戲名稱 | 遊戲內顯示名稱 |
| 玩家代碼 | 會員建角必填，6–8 個半形英數字，去除頭尾空白後不分大小寫、全域唯一，公開顯示，僅本人可修改，不能用來登入 |
| 職業 | 職業 ID（數字），必須是已知職業 |
| 等級 | 1～200（見 [跨模組欄位範圍](01-system-architecture.md#附錄跨模組欄位範圍)） |
| 啟用／刪除 | 停用保留玩家代碼與圖示，可重新啟用；刪除為不可逆軟刪除，標記 `removed_at`、同時停用、釋放玩家代碼並刪除圖示，仍保留角色列供歷史顯示 |
| 主要角色 | 目前登入使用的角色 |

### 2. 操作

- **新增**：會員須填玩家代碼，屬於目前帳號；帳號已有啟用角色時，新角色不會自動成為主要角色；帳號沒有任何啟用角色時，新角色自動成為主要角色與目前使用的角色。
- **列表**：列出目前帳號未刪除的角色（依建立先後），**包含已停用的角色**，**不包含已刪除的角色**（C185），由前端依狀態決定如何顯示。剛新增或登入後立刻查詢也要看得到。
- **修改**　會員可改名稱、玩家代碼、職業、等級與啟用狀態。玩家代碼不可清空，舊角色補填時機見 §7。對已刪除角色修改回 404「找不到角色」。
- **刪除**　不可逆軟刪除：標記刪除時間、保留既有停用時間（若原為啟用則一併停用）、釋放玩家代碼並刪除圖示，保留角色資料列供歷史顯示；重複刪除具冪等性（C185）。
- **主要角色保護**：要停用或刪除目前的主要角色，而帳號還有其他啟用角色時，拒絕並要求先切換主要角色；沒有其他啟用角色時允許。同時對同一帳號的多個角色操作，也不能繞過這個限制。
- 只能操作自己的角色。角色編輯與切換（`PATCH /me/characters/{characterId}`、`PATCH /me/session`）操作「不存在」、「不屬於自己」與「已刪除」的角色回**相同**的 404「找不到角色」，避免探測他人角色；跨模組使用本人已停用或已刪除角色則依 §7 回 409 `IDENTITY_CHARACTER_UNAVAILABLE`（他人或不存在的角色仍回 404）。

### 3. 角色資料變更後的顯示

- 角色名稱、職業、等級、玩家代碼修改後，重新讀取隊伍詳情、申請、聊天歷史與通知時顯示最新資料。已送達的事件不會改寫。
- 大廳與隊伍聊天的訪客訊息與其他聊天相同，顯示角色最新資料（C49）。聊天與通知在讀取時查詢最新角色資料（[ADR-07](../adr/ADR-DRAFT-07-read-time-join-and-raw-text.md)），改名後立即生效。

### 4. 職業

- 職業清單公開，不需登入；依 ID 由小到大排列。
- 職業以數字 ID 表示（例如 100＝劍士、113＝黑騎士、202＝祭司），0 是「初心者」，是合法職業。

### 5. 截圖辨識（OCR）

- 預計讓使用者上傳遊戲截圖，辨識成員名稱、職業、等級、Boss 與頻道，協助填表。
- 此版本不提供角色辨識服務，相關請求回「服務無法使用」。
