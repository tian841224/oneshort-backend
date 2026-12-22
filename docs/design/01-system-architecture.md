# 01 — 系統架構：拓樸、模組、資料所有權

## 1. 執行拓樸

單一 binary `oneshort`，以子指令決定角色。程式碼相同，只差啟動哪些元件。

| 子指令 | 啟動內容 | 數量 |
|---|---|---|
| `oneshort api` | HTTP API、WebSocket gateway | 1～N（無狀態，可水平擴充） |
| `oneshort worker` | outbox 派送、排程工作 | 1～2（PostgreSQL advisory lock 選主，其餘熱備） |
| `oneshort all` | api + worker 同一程序 | 本機開發、單機小規模部署 |
| `oneshort migrate up\|down\|status` | 套用 schema migration | 部署前執行一次 |
| 其他工具指令 | `seed`、`seed-catalog` | 完整清單見 [framework/02 §2](../framework/02-project-layout.md#2-子指令) |

```text
          瀏覽器（Next.js 前端）
             │ HTTPS / WSS（cookie: oneshort_session）
             ▼
   ┌──────────────────────┐   ┌──────────────────────┐
   │ oneshort api  (×N)    │   │ oneshort worker (×1)  │
   │  HTTP handlers        │   │  outbox 派送者         │
   │  WebSocket gateway ◄──┼─┐ │  排程工作（leader）    │
   └─────────┬────────────┘ │ └─────────┬────────────┘
             │ SQL          │ Pub/Sub   │ SQL / Publish
             ▼              │           ▼
   ┌──────────────────┐   ┌─┴────────────────┐
   │ PostgreSQL        │   │ Redis（可清空）   │
   │ 唯一業務資料來源  │   │ pub/sub、限流、   │
   │                  │   │ 在線狀態          │
   └──────────────────┘   └──────────────────┘
```

**部署規模建議**

- 現階段（單機）：`oneshort all` ×1 + PostgreSQL + Redis。
- 需要擴充時：`api` ×N 放在負載平衡後面 + `worker` ×2（一主一備）。程式碼不變。
- 只有一份正式部署描述（`deploy/compose.yaml`），CI 部署的就是它。正式環境要換平台需寫 ADR 並取代 compose，不並存。Demo 環境的 Render 設定只描述 Demo，不算正式部署描述（ADR-DRAFT-08 第 4 點）。
- 環境規劃：Demo 用 Vercel + Render 免費方案（後端、Redis）+ Supabase 免費專案（PostgreSQL），正式用 Vercel（前端）+ AWS EC2（後端、Redis）+ Supabase（PostgreSQL）。見 [framework/10](../framework/10-deployment-environments.md) 與 [ADR-DRAFT-08](../adr/ADR-DRAFT-08-deployment-environments.md)。

## 2. 儲存角色

| 儲存 | 存什麼 | 遺失的影響 |
|---|---|---|
| PostgreSQL | 全部業務資料：帳號、角色、session、隊伍、申請、公會、通知、聊天、攻略、outbox、排程紀錄、冪等紀錄 | 致命，需備份 |
| Redis | Pub/Sub 頻道、限流計數、PIN 錯誤節流計數、WebSocket 在線租約、尚未彙整的每日活動記號及在線峰值 | 推播暫停（客戶端重連後 REST 重抓）、限流與 PIN 節流退回單機記憶體、PIN 失敗計數重置、在線數暫時歸零。未彙整的峰值可能偏低或缺日，已存入 PostgreSQL 的快照不受影響 |
| 程序記憶體 | session 快取（30 秒）、WebSocket 房間訂閱、Redis 不可用時的限流與 PIN 節流計數 | 程序重啟即重建 |

Redis 設定：`maxmemory-policy allkeys-lru`，不需要 AOF。

## 3. 模組地圖

| 模組 | 職責 | PostgreSQL schema |
|---|---|---|
| `identity` | 帳號（會員／訪客）、登入方式、角色、session、封禁 | `identity` |
| `catalog` | 地圖、BOSS／任務目標、職業參照資料（唯讀） | `catalog` |
| `party` | 隊伍、席位、成員、申請、快速隊伍訪客、生命週期、參與歷史 | `party` |
| `guild` | 公會、成員職務、入會申請、公告、配對偏好、每週確認、配對 | `guild` |
| `guide` | 攻略模板、隊伍攻略 widget 狀態 | `guide` |
| `messaging` | 聊天（隊伍／大廳／公會／私訊）、站內通知 | `messaging` |
| `moderation` | 系統公告、跑馬燈、問題回報、管理後台查詢、Telegram 指令 | `moderation` |
| `stats` | 在線人數、線上角色名單、每日統計 | `stats` |
| `platform`（非業務） | 資料庫、交易、outbox、即時 gateway、排程、HTTP 中介層、限流、設定、日誌、指標 | `platform` |
| `kernel`（非業務） | 跨模組共用的穩定值型別：職業 ID、等級範圍、遊戲週期計算 | — |

## 4. 模組相依規則

下表列出業務能力的呼叫方向。Go 套件的 import 方向另依 [模組結構 §2.1](../framework/03-module-anatomy.md) 判斷。

| 呼叫方 | 可以呼叫 | 用途 |
|---|---|---|
| `party` | identity、catalog、guild、messaging | 角色資格、示範帳號、目標解析、唯讀會員資格與寫入時的職務鎖、通知、隊聊起點與關團清除、已關閉隊伍刪除前移除配對對照 |
| `guild` | identity、catalog、party、messaging | 帳號與角色資格、Discord 綁定、BOSS 參照、撤銷隊伍管理權、離會移出與解散關團、入會審核通知、配對佔席查詢與建隊、個人公會行事曆。示範公會讀取 `identity.DefaultDemoAccounts()` 核對角色與帳號歸屬 |
| `guide` | catalog、party | 攻略目標、隊伍成員資格 |
| `moderation` | identity、party、guild | 重驗管理員資格、封禁、強制關團、強制解散公會。公告及跑馬燈直接使用 platform 的 outbox |
| `messaging` | identity、party、guild | 通知異動的 session 與帳號身分重驗、聊天權限判斷（目前角色、隊伍成員、公會成員、私訊雙方資格） |
| `stats` | identity | 會員總數、工作階段與線上角色的批次比對 |
| `identity` | 透過 `PartyLifecycle`、`MessagingLifecycle` 呼叫 party、messaging，示範資料透過 `DemoGuildSeeder`、`DemoPartySeeder`、`DemoAnnouncementSeeder` 回呼 guild、party、moderation。角色職業以外鍵指向 `catalog.job_classes` | 結束訪客身分、清除前確認訊息期限、建立示範公會、隊伍與公告 |
| 所有模組 | `platform/*`、`kernel` | 技術元件與共用值型別 |
| `platform` | **不得 import 任何業務模組** | 需要業務能力時（解析 session、在線租約、房間授權），由 platform 定義介面、模組實作、組裝根注入，例如 `principal.Resolver`（identity 實作）、`realtime.PresenceTracker`（stats 實作）、`realtime.RoomAuthorizer`（各模組實作）、`realtime.ClientOpHandler`（messaging 實作 `chat.send`） |

優先維持單向呼叫。遇到雙向需求，先檢查能否由既有用例負責協調。確實需要雙向呼叫時，分別檢查型別相依與執行時呼叫路徑。

- **只能依賴對方的公開方法或消費端小介面**：單向依賴可直接呼叫對方模組（`internal/<module>`）的匯出方法，雙向依賴由消費端各自定義小介面並由組裝根注入。嚴禁跨模組 import 對方的 `sqlcgen/` 或其他內部子套件（[ADR-DRAFT-14](../adr/ADR-DRAFT-14-flat-go-modules.md)）。
- **禁止循環**：`New → Wire` 只處理物件建立順序。逐一核對方法參數與回傳型別，必要時由組裝根轉換。另須確認雙方不會互相遞迴或重開交易。
- **資料表所有權**：只有擁有者模組能寫自己的 schema。跨模組讀取只能 JOIN 對方公開的 `*_v` view（見 §5）。
- **跨模組外鍵**　只指向對方主鍵。唯有[配對來源及隊伍對照的兩個外鍵](../adr/ADR-DRAFT-25-match-run-foreign-keys.md)可在完整主鍵之外一併核對公會或批次 ID。`ON DELETE` 行為由引用方決定並寫在該模組的設計文件。
- **操作者欄位**（記錄「誰做的」，例如 `guild_join_requests.decided_by`、`guild_announcements.author_account_id`、`guild_match_runs.created_by`、`guilds.created_by`、`identity.bans.banned_by`、`moderation.*.created_by`、`guide_templates.updated_by`）一律可為 NULL，外鍵 → `identity.accounts(id)` `ON DELETE SET NULL`。訪客也能當隊長審核申請，訪客清除時這些紀錄保留、只移除操作者，清除不會因外鍵失敗。新增這類欄位時照此規則。隊伍申請的審核者 `party_applications.decided_by` 記錄角色，外鍵 → `identity.characters(id)` `ON DELETE SET NULL`。
- 訪客登出、過期或登入既有會員時，`identity` 在原交易呼叫 `party.OnGuestExpired`，取得是否離隊與取消的申請數。僅在登入回應以 `guest_ended` 提示一次。訪客註冊新會員時原地升級，保留原有資料。
- 結束訪客或停用最後一個角色時，`identity` 呼叫 `messaging.LeaveDirectRooms`。
- 清除過期訪客時，`identity` 在刪除帳號前呼叫 `messaging.OnGuestPurging`。若訊息仍在保留期限內，留待下次清除。
- 公會配對由 `guild` 協調，透過 `identity` 驗證名冊。`party.ListGuildBossAssignments` 提供同週期已佔席的角色，`party.CreateGuildParties` 只在公會交易內依核定名單建隊，沿用已取得的公會與會員鎖。`guild` 依回傳順序保存批次與隊伍的對應，將配對事件寫入同一交易的 outbox。個人行事曆則在確認現任會員資格的同一份快照中呼叫 `party.ListAccountGuildSchedule`。
- 示範資料由 `identity.Seeder` 在同一交易內依序處理帳號、角色、公會、會員、隊伍與公告。組裝根注入 `guild.PrepareDemoGuild` 回傳的 `*guild.DemoGuild`。`Seeder` 透過 `identity.DemoGuildSeeder` 介面呼叫 `SeedDemoGuild(ctx, tx, owners)`，依已鎖定的角色歸屬建立示範公會。`ADMIN01` 所屬帳號任會長，`DEMO01` 所屬帳號為會員。重跑時依固定 ID 辨識公會，保留更名、離會與解散結果（C115）。最後透過 `DemoAnnouncementSeeder` 以 `ADMIN01` 發布歡迎公告，保留編輯、停用與刪除結果（C121）。

## 5. 公開的唯讀 view（跨模組讀取契約）

| View | 擁有者 | 欄位 | 使用者 |
|---|---|---|---|
| `identity.character_profiles_v` | identity | `id, account_id, account_kind, name, player_code, job_class_id, level, is_primary, deleted_at, created_at` | party、guild、messaging、moderation 的顯示用 JOIN |
| `identity.direct_peers_v` | identity | `id`，排除已結束的訪客及歷史上已合併的帳號 | 目前沒有查詢使用 |
| `identity.member_accounts_v` | identity | `id` | guild 核對正式會員，無須有角色 |
| `guild.active_members_v` | guild | `guild_id, account_id, role` | party 與 guild 查詢有效公會的現任正式會員及職務 |
| `catalog.maps_v` | catalog | `id, game_map_id, code, region, name, sort_order` | party、guide |
| `catalog.raid_targets_v` | catalog | `id, kind(BOSS/GROUP), name, is_enabled, sort_order` | party、guild、guide |
| `catalog.job_classes_v` | catalog | `id, name` | 全部 |
| `party.guest_activity_v` | party | `account_id, party_id` | identity（補處理仍有在隊席位、待審申請、看房紀錄或密碼檢視授權的過期訪客，清除前重驗） |
| `party.character_participation_v` | party | `character_id, closed_at` | identity（清除訪客前確認所有參與過的隊伍已關閉超過 72 小時） |
| `messaging.party_chat_activity_v` | messaging | `party_id, created_at, message_id` | party（閒置掃描、入隊時的訊息起點） |

新增 view 必須在擁有者模組的設計文件列出欄位，並視為對外契約（改欄位 = 破壞性變更）。

## 6. 全域鎖順序（防死鎖的唯一規則）

一個交易內若要鎖多種資料列，**必須**依下列順序取得；同一張表多列時依主鍵升序、一個語句鎖定。

涉及 Discord 首次指派或移轉的操作在帳號鎖**之前**，依 Discord ID 取得共享交易鎖。新增封禁對同一身分取得獨占交易鎖，再依下列順序鎖定帳號。解除綁定只會移除關聯，封禁在帳號鎖後重讀它。鎖鍵與交錯情境見 [ADR-DRAFT-29](../adr/ADR-DRAFT-29-discord-ban-lock.md)。

1. `identity.accounts`
2. `identity.characters`
3. `guild.guilds`
4. `guild.guild_members`
5. `party.parties`
6. `party.party_slots`、`party.party_members`、`party.party_applications`、`party.party_visitors`、`party.party_password_grants`
7. `messaging.direct_rooms`（私訊房間依 ID 升序鎖定）
8. 其他葉節點表（攻略狀態、通知、聊天、outbox…，一般不需明確上鎖）

**例外（C174）**：每日清理關團滿 7 天的隊伍時，先鎖 `party.parties`，再刪除 `guild.guild_match_run_parties` 的對照（RESTRICT 外鍵要求先刪對照），然後整隊刪除並由 CASCADE 連動刪除子表。已關閉隊伍的子表另有 `identity.guest-purge` 透過帳號 CASCADE 刪除，不鎖隊伍，兩邊可能死鎖，PostgreSQL 中止其中一方後由排程器重試。見 [ADR-DRAFT-39](../adr/ADR-DRAFT-39-history-retention-lock-order.md)。

系統公告與跑馬燈位於葉節點。修改時先依上述順序鎖定相關資料，再取得對應的交易層級 advisory lock，最後讀寫該集合。兩者各有獨立鎖，空集合也適用，見 [ADR-DRAFT-26](../adr/ADR-DRAFT-26-moderation-content.md)。

申領玩家代碼時，先鎖定呼叫者帳號與需要修改的既有角色，在寫入代碼前取得交易層級的玩家代碼鎖。示範資料在鎖定相關帳號後一次鎖齊代碼，再建立缺少的角色。見 [ADR-DRAFT-45](../adr/ADR-DRAFT-45-player-code-lock.md)。申領註冊帳號的交易鎖排在帳號之後、角色與玩家代碼鎖之前，見 [ADR-DRAFT-46](../adr/ADR-DRAFT-46-account-name-login.md)。

**標準手法**：先無鎖讀取找出要鎖的鍵 → 依順序上鎖 → 重新讀取並驗證前提沒變 → 執行。
接受申請前先無鎖查出申請人與受影響的隊伍。若本隊是即時隊伍，集合包含該帳號所有角色有待審申請的其他即時隊伍。審核人和申請人的帳號依 id 升序一起鎖定，再鎖申請角色（`FOR SHARE`）。公會隊伍先對所屬公會及審核人、申請人的會員列取 `FOR SHARE`，最後鎖整個隊伍集合（`FOR UPDATE`）。重讀時必須仍是同一個申請人、角色和待審申請。集合變大回 409，客戶端稍後重試。詳見 [ADR-DRAFT-19](../adr/ADR-DRAFT-19-account-party-exclusivity.md)。

公會配對建隊前，`guild` 先無鎖預讀角色與所屬帳號，手動確認時一併納入幹部替換的人選。依序取得下列鎖。

1. 帳號以 `FOR NO KEY UPDATE` 一次鎖定。幹部確認草案用 `identity.LockSessionWithAccounts(ctx, tx, p, ids)` 一併鎖定操作者並重驗 session。每週排程沒有操作者，使用 `identity.LockAccounts(ctx, tx, ids)`。
2. `identity.LockCharacters` 以 `FOR SHARE` 鎖定角色，再鎖公會（`FOR UPDATE`）及會員（`FOR SHARE`）。排程對公會用 `SKIP LOCKED`，仍有效但未取得鎖的公會留待重試。
3. 核對角色歸屬、啟用狀態與會員職務。公會要求綁定 Discord 時，以 `identity.ListDiscordAccountIDs(ctx, tx, ids)` 批次核對。幹部確認時另驗管理權並鎖定該公會的草案，核對狀態與版本。
4. 建隊前一次讀取同公會、同週期的既有佔席，再建立整批隊伍與子表資料。如此同一批次內較早建立的隊伍不會排除幹部明確跨隊指派的角色。

**修改子表前一定先鎖它的聚合根**，即使只是改另一個隊伍的申請狀態也一樣。

帳號生命週期鉤子的呼叫順序也遵守此表：identity → guild → party → guide → messaging → moderation。

## 7. 請求生命週期

```text
HTTP request
 → platform/httpx 全域中介層：request ID（記錄路由樣板）、log、recover、安全標頭（framework/07 §5.1）、body 上限、CORS + Origin 檢查
 → Gin 路由比對（沒有路由 404、方法不符 405，都是 problem+json，不解析 session）
 → httpx.Mount 依 httpx.Route.Access、VerifyWebhook 和 RateLimit 選擇順序
   • 僅 Telegram 公開 POST 可省略 Origin。驗證 webhook 密鑰後依 IP 限流，忽略 cookie 和 Idempotency-Key，以 update_id 去重
   • 一般公開且依 IP 限流的路由先依 IP 限流，再解析 session、檢查存取等級
   • 其餘路由先解析 session、檢查存取等級，再限流（有身分用帳號，匿名用 IP）
 → 有 session 的寫入若帶 Idempotency-Key，先處理冪等鍵。公開且依 IP 限流的路由須明確啟用 IdempotentWithSession 才處理
 → 重放已完成的請求前，先執行路由宣告的重放授權
 → HTTP handler（`http.go`）：綁定並驗證傳輸格式（binding tag），不含業務邏輯
 → 寫入用例：tx.Run { 鎖 → 讀 → 授權（policy）→ 領域運算 → 存 → 通知 → outbox }（唯讀查詢直接查 sqlcgen 轉回應，不繞聚合）
 → 回應（成功 DTO 或 problem+json）
commit 後：worker 派送 outbox → Redis Pub/Sub → 各 api 的 gateway → 已授權的 WebSocket 連線
```

請求透過 `principal.From(ctx)` 取得身分。缺少 session cookie 或其值為空時，中介層直接放行，context 未設定身分時讀取結果為匿名。提供 token 時由 session 解析器搭配 identity 實作的 `principal.Resolver` 驗證。

限流使用 Redis GCRA，失敗時退回單機記憶體。回報的五條路由中，只有 `POST /bug-reports` 固定依 IP 限流，登入者可防重送。公開列表及管理查詢沿用 `query`，管理更新沿用 `write`（[ADR-DRAFT-28](../adr/ADR-DRAFT-28-public-session-idempotency.md)）。

## 8. 一致性保證（對前端的承諾）

- 寫入成功回應之後，任何後續讀取（任一 api 實例）都能讀到這筆寫入（單一主庫，沒有副本延遲）。
- WebSocket 是「有變動」的提示，不是資料來源。收到事件或重連後，以 REST 重新讀取為準。
- 事件依 outbox id 順序發布。outbox id 在寫入時配發、commit 順序可能不同，所以只保證**同一聚合**（例如同一隊伍，因為寫入時都鎖同一列）的事件依序；跨聚合的事件（例如送到同一個 `account:` 房間的不同隊伍事件）可能亂序，客戶端以事件內的 `revision` 判斷新舊。連線緩衝滿時伺服器主動斷線，客戶端重連即重新同步。
- gateway 與 Redis 的連線恢復後，先收回本機所有私密房間訂閱，再對本機所有連線送 `system.resync`，客戶端收到後重新訂閱並重抓；派送者跳過過期積壓事件時也會廣播 `system.resync`（見 [05 §1、§2.2](05-realtime-notification-chat.md#1-事件管線)）。

---

## 附錄：跨模組欄位範圍

> 跨 user／party／guild 共用的欄位範圍規則。單一模組的規則寫在各自的檔案。只描述使用者可見的範圍；純文字原樣儲存，見 design/08 C10。

### 1. 等級：1～200

遊戲角色等級上限為 200。`null` 表示不限。

| 欄位 | 範圍 |
|---|---|
| 角色等級 | 1～200 |
| 隊伍最低等級 | 1～200，或不限 |
| 席位等級區間（最低／最高） | 1～200，或不限 |
| 公會 Boss 設定最低等級 | 1～200 |
| 公會等級門檻 | **0**～200（0 代表無門檻；只是顯示資訊，加入公會時不檢查） |

- 除了公會等級門檻，其他欄位的下限都是 1，不能用 0 表示不限。
- 前端輸入框、篩選器的範圍要與此表一致；後端仍須自行驗證。

### 2. 文字長度

上限一律以**使用者輸入的原文字元數**計（不是位元組數）。超過上限回驗證錯誤。

| 欄位 | 上限（字元） |
|---|---|
| 隊伍標題 | 64 |
| 自訂目標名稱 | 64 |
| 隊伍備註 | 500 |
| 席位備註 | 500 |
| 遊戲角色名稱、訪客暱稱 | 20 |
| 快速隊伍標題／備註 | 64／500 |
| 問題回報標題／聯絡方式 | 128／128 |
| 問題回報描述 | 2000 |
| 問題回報開發者回覆 | 2000 |
| 公會加入申請拒絕理由 | 500 |
| Discord 封禁理由 | 500（省略、`null` 或全空白都視為未填） |

- 遊戲頻道只能是數字，最多 4 位。
- 聊天、公告的長度見 [通知、聊天與即時更新業務規則](05-realtime-notification-chat.md#附錄通知聊天與即時更新業務規則)、[公會業務規則](04-guild.md#附錄公會業務規則)、[管理業務規則](06-supporting-modules.md#附錄管理業務規則)。
