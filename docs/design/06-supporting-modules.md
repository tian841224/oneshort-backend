---
description: 參照資料、攻略、管理後台與統計的資料表、公開介面及業務規則
covers:
  - internal/catalog/
  - internal/moderation/
  - internal/stats/
  - db/queries/stats/
  - db/migrations/20261215181413_stats_daily_stats.sql
  - db/migrations/daily_stats_integration_test.go
  - internal/app/stats_summary_integration_test.go
  - internal/app/stats_activity_integration_test.go
  - internal/app/stats_presence_integration_test.go
  - db/queries/moderation/
  - db/migrations/20261215090812_moderation_announcements.sql
  - db/migrations/moderation_announcements_integration_test.go
  - internal/app/moderation_content_integration_test.go
  - internal/app/moderation_security_integration_test.go
  - db/migrations/20261215103517_moderation_bug_reports.sql
  - db/migrations/bug_reports_integration_test.go
  - internal/app/bug_reports_integration_test.go
  - internal/app/bug_report_pages_integration_test.go
  - internal/app/bug_reports_security_integration_test.go
  - db/migrations/20261215133656_admin_lists_and_ban_reason.sql
  - db/migrations/admin_lists_integration_test.go
  - internal/app/admin_access_integration_test.go
  - internal/app/admin_bans_integration_test.go
  - internal/app/admin_session_integration_test.go
  - internal/app/admin_parties_integration_test.go
  - internal/app/admin_guilds_integration_test.go
  - db/migrations/20261215165123_moderation_telegram_updates.sql
  - db/migrations/telegram_updates_integration_test.go
  - internal/app/telegram_integration_test.go
  - internal/app/telegram_commands_integration_test.go
  - internal/app/telegram_delivery_integration_test.go
  - internal/app/telegram_retention_integration_test.go
---

# 06 — 其他模組：catalog、guide、moderation、stats

## 1. catalog（參照資料）

- 表（schema `catalog`）：`maps`、`raid_targets`（`kind` = BOSS／GROUP）、`job_classes`。
- `maps` 的主鍵 `id` 是目錄自己指派的穩定 ID（地區代碼 × 1000 + 地區內流水號，規則見 [catalog/README §2](../catalog/README.md#2-地圖-id-規則)），**不是**遊戲內的地圖 ID。遊戲地圖 ID 另存在 `game_map_id`，可為空、不唯一。其他模組一律存 `maps.id`。`code`（`id` 補零成 5 碼）唯一。
- `job_classes.id` 用遊戲職業代碼，`raid_targets.id` 是寫定在清單裡的 UUIDv7，規則見 [catalog/README §3、§4](../catalog/README.md#3-職業-id-規則)。
- 資料清單、來源（楓情報 kafuffu20.com）與維護流程見 [docs/catalog/](../catalog/README.md)。
- 唯讀，不提供寫入 API。**migration 只建表；資料**來自 repo 內的 `db/catalog/*.json`（依 [docs/catalog/](../catalog/README.md) 的清單產生），由冪等的 `oneshort seed-catalog`（upsert）寫入，部署流程每次執行。
- 公開 view：`maps_v`、`raid_targets_v`、`job_classes_v`。
- API：`GET /catalog/maps`、`GET /catalog/raid-targets`、`GET /catalog/job-classes`（公開，`Cache-Control: public, max-age=300`，一次回傳全部、`next_cursor` 永遠是 null）。
  - `maps`：回傳全部地圖，欄位 `id, code, region, name`，依 `sort_order` 排序。「隱藏地圖」只是入口隱藏的一般地圖，由 `region` 標示，不做特別處理。
  - `raid-targets`：只回傳 `is_enabled` 的目標，可用 `?kind=BOSS|GROUP` 篩選（其他值回 400 `CATALOG_RAID_TARGET_KIND_INVALID`），欄位 `id, kind, name, sort_order`，依種類、`sort_order` 排序。
  - `job-classes`：欄位 `id, name`，依 `id` 排序。
- 職業 ID 與「職業 OR 條件」的比對邏輯放在 `internal/kernel/jobclass`，供 party 與 guild 共用。

catalog 對其他模組的公開介面由 `internal/catalog` 的 `*catalog.Module` 提供。呼叫端傳入的 `q` 是 `db.Querier`，可用連線池或目前的交易。

| 方法 | 呼叫者 | 說明 |
|---|---|---|
| `FindRaidTarget(ctx, q, id)`、`FindRaidTargetByName(ctx, q, name)` | party、guild | 解析 BOSS／GROUP 目標；回傳 `(值, found, err)`，查不到時由呼叫方回自己的錯誤碼 |
| `FindMap(ctx, q, id)`、`FindMapByName(ctx, q, name)` | party、guide | 解析地圖；名稱重複時取 `sort_order` 最小的一筆 |
| `ListJobClasses(ctx, q)` | party | 依職業代碼順序回傳 `[]catalog.JobClass`。建立隊伍或整隊編輯時，在交易外一次讀取職業清單供多格驗證 |
| `HasJobClass(ctx, q, id)` | party、guild | 驗證職業 ID（identity 的角色以外鍵 `characters_job_class_id_fk` 驗證，不呼叫） |

實作位置：`internal/catalog/catalog.go`（扁平模組結構的參照範本，[ADR-DRAFT-14](../adr/ADR-DRAFT-14-flat-go-modules.md)）。消費端可以直接呼叫，或在自己的套件定義只含所需方法的小介面，由組裝根注入（[framework/03 §2.1](../framework/03-module-anatomy.md#21-對外契約與跨模組溝通)）。

## 2. guide（攻略）

> 狀態：後續規劃（2026-12-14 移出目前開發計畫，不列入目前上線範圍，詳見 [roadmap](../roadmap.md#後續規劃不在目前開發計畫內)）。待排入時再補齊模板 JSON 結構、widget 清單與相關規格。

業務規則基準：本文[附錄](#附錄攻略業務規則)。

| 表（schema `guide`） | 說明 |
|---|---|
| `guide_templates` | `id`, `raid_target_id` 或 `map_id`（恰好一個）, `content jsonb`, `version`, `published`, `updated_by`, `updated_at`；每個目標最多一份（`ON CONFLICT` 防並行首次建立） |
| `guide_widget_states` | `party_id`, `widget_id`, `state jsonb`, `revision`；`PRIMARY KEY(party_id, widget_id)` |

- 模板驗證（版本、區塊數、章節深度、20 種 widget 與設定、widget ID 唯一、HTML 白名單）由 `internal/guide/domain/template.go` 負責。
- 保留 ID：`party_member_colors`、`widget_sessions` 不能出現在模板中；修改或清空模板時只刪真正失效的 widget 狀態，這兩個保留。
- 狀態寫入：`PUT /parties/{id}/guide/states/{widgetId}`，帶 `base_revision`。`0` 只允許新增；非 0 只允許更新相同 revision；衝突回 409 並附最新狀態（不存在時為 `null`）。
- **所有隊伍一律存 PostgreSQL**。
- 權限：讀寫隊伍攻略需 `party.GetMemberCapabilities().IsMember`；模板管理需管理員。
- **端點擁有權**：`/parties/{partyId}/guide*`、`/catalog/*/{id}/guide`、`/admin/guides*` 雖然路徑在其他資源下，都由 guide 模組實作（OpenAPI tag `guide`）。
- guide 沒有對其他模組的公開介面；它呼叫 catalog（目標存在）與 party（成員資格）。

## 3. moderation（管理後台）

| 功能 | 表（schema `moderation`） | 規則來源 |
|---|---|---|
| 系統公告 | `announcements(id, content, pinned, active, created_by, created_at)` | Markdown 最多 4000 字。列表先取最新三則有效置頂，其餘依建立時間排序。彈窗與主要公告取最新建立的有效公告（C116–C118） |
| 跑馬燈 | `notices(id, content, active, created_by, created_at)` | 純文字最多 240 字。部分唯一索引 `notices_active_uq` 限制最多一則有效 |
| 示範公告建立紀錄 | `demo_announcement_seed(singleton)` | 主鍵只能為 `true`。公告刪除後保留此紀錄，重跑不復原公告（C121） |
| 問題回報 | `bug_reports(id, title, description, contact, status, developer_reply, visibility, hidden_by, hidden_at, hidden_reason, reporter_account_id, created_at, updated_at)` | 公開提交與最新 50 筆可見回報分頁。管理員可查完整歷史與聯絡資料、更新處理進度、回覆與公開範圍（C122–C126） |
| 回報公開範圍歷史 | `bug_report_visibility_log(id, report_id, actor_id, visibility, reason, changed_at)` | 外鍵指向回報與管理員帳號。每次隱藏、更新原因或恢復皆在同一交易追加一筆，不向公開列表提供 |
| Telegram 去重 | `telegram_updates(update_id, received_at)` | 正數 `update_id` 為主鍵，與指令一同提交。依 `(received_at, update_id)` 索引清除超過七天的編號 |

- **封禁**　moderation 透過 `identity.Bans` 操作 `identity.bans`。`identity.Ban` 一次鎖定操作者和目標帳號，重驗 session、管理資格及目標身分。指定 Discord 時會先取得 Discord 身分鎖，再依當下綁定鎖定帳號並重查歸屬。見 [ADR-DRAFT-29](../adr/ADR-DRAFT-29-discord-ban-lock.md)。
- **全站隊伍與公會管理**　透過各模組的 `ListForAdmin` 取得清單。已重驗的管理員可在同一交易透過 `party.ForceClose`、`guild.ForceDisband` 直接執行操作，沿用原有關團或解散流程。
- **網站管理員判斷**　路由只做初步檢查。網站管理查詢在同一個唯讀快照內透過 `identity.GetCurrentPrincipal` 重驗 session、帳號及管理資格。除新增封禁外，管理寫入都在交易內先用 `identity.LockSession` 鎖帳號並重驗。公告與跑馬燈接著取得對應集合的交易鎖（[ADR-DRAFT-26](../adr/ADR-DRAFT-26-moderation-content.md)）。更新回報只用 `FOR UPDATE` 鎖住該筆回報，依最新資料保留未指定欄位。重放已完成的請求也須重查目前資格，拒絕時不回傳舊回應。
- **管理儀表板統計**　在同一唯讀交易重驗管理員、用 `identity.CountMembers` 查 `total_users`，再用 `party.CountActiveParties` 查 `active_parties`。兩者皆即時讀取。計入所有未關閉的公開與公會隊伍，含兩種隱藏狀態（C140、C141）。
- **端點擁有權**：`/webhooks/telegram`、`/admin/stats`、`/admin/bans`、`/admin/parties`、`/admin/guilds`、`/admin/announcements*`、`/admin/notice`、`/bug-reports`、`/admin/bug-reports`、`/admin/bug-reports/*` 由 moderation 實作（tag `moderation`），內部呼叫 identity／party／guild 的公開介面。`/admin/guides*` 屬於 guide。
- **帳號清除**：
  - `bug_reports.reporter_account_id` → `identity.accounts(id)` `ON DELETE SET NULL`：訪客帳號被清除時保留回報內容，只移除回報者。
  - 訪客登入既有會員時，回報仍屬於原訪客。
- **公告與跑馬燈**　兩表的 `created_by` 皆以外鍵參照 `identity.accounts(id)`，刪除帳號時設為 NULL。長度和非空白限制由用例與資料庫共同檢查。公告依 `(created_at DESC, id DESC)` 分別為全部、有效及有效置頂建立索引。只有公開資料改變時，才在同一交易寫入 [broadcast 事件](05-realtime-notification-chat.md#53-系統)。

moderation 對其他模組的公開介面如下。

| 方法 | 呼叫者 | 說明 |
|---|---|---|
| `PrepareDemoAnnouncement(clk)` | CLI 組裝根 | 建立 `*moderation.DemoAnnouncement` 並注入 `identity.Seeder` |
| `SeedDemoAnnouncement(ctx, tx, adminID)` | identity（`DemoAnnouncementSeeder`） | 使用呼叫端已核對的示範管理員，在同一交易首次建立歡迎公告、記錄完成並通知重讀，回傳本次新增筆數 |
| `BugReportRoutes()` | 組裝根的整合測試 | 回傳回報的兩條公開與三條管理路由。前端接入時才加入 `APIRoutes()`（C127） |
| `AdminRoutes()` | 組裝根的整合測試 | 回傳儀表板、封禁、隊伍及公會共八條管理路由。前端接入時才加入 `APIRoutes()`（C127、C141） |
| `Routes()` | 組裝根 | 公告、跑馬燈及 Telegram webhook。機器人依設定獨立啟用 |
| `TelegramSender.Send(ctx, chatID, threadID, text)` | moderation | 由組裝根注入 Telegram 傳送端，測試可改用 `telegram.Fake` |
| `Jobs()`、`Close()` | 組裝根 | 註冊更新編號清理工作。關閉服務時等待已開始的背景回覆 |

### 3.1 Telegram 機器人

- `POST /api/v3/webhooks/telegram` 依 [C134–C139](08-confirmed-decisions.md#1-已確認決策) 獨立啟用。未設定 `TELEGRAM_BOT_TOKEN` 時回 404。啟用時另須設定 `TELEGRAM_WEBHOOK_SECRET`、`TELEGRAM_BOT_USERNAME` 和 `TELEGRAM_ADMIN_USER_ID`。前端回報與管理路由仍依 C127 控制。
- 可以不帶 `Origin`。有帶時必須是白名單內的單一來源。忽略網站 cookie 及 `Idempotency-Key`。以常數時間比對 `X-Telegram-Bot-Api-Secret-Token` 的固定長度摘要，缺漏、重複或不符回 401。驗證成功後解析更新，不是管理員本人私訊的更新直接回 200 忽略、不計入限流；其餘套用一般寫入限流，每 IP 每分鐘 20 次。
- 只接收一份 JSON，允許新增未知欄位，拒絕重複鍵、無效字元及非正整數 `update_id`。格式錯誤回 400。其他來源、重送及指令使用錯誤都回空白 200。只有通過驗證的本人私訊可收到提示。
- 每筆指定給本機器人的指令都在單一交易內，先用 `identity.LockSystemAdmin` 鎖定並重驗固定作者，再登記更新編號，最後依指令執行查詢或寫入。已登記的編號不重做、不回覆。作者已撤權時只登記編號，避免恢復後誤執行。交易失敗回 500，資料與編號一併回滾，允許重送。交易最終失敗時只記錄固定訊息「Telegram 指令交易失敗」，不含指令內容、更新編號或底層錯誤。詳見 [ADR-DRAFT-30](../adr/ADR-DRAFT-30-telegram-webhook.md)。
- 提交後才由 `internal/moderation/telegram` 在背景回覆，HTTP 不等待傳送。每則回覆整體限時十秒，每個程序最多並行二十則。純文字過長時切成每段最多 4096 個字元，依序回到同一私訊及話題。任何一段失敗就停止，只記錄失敗，不記訊息、聯絡方式或底層錯誤，不補送。
- `moderation.telegram-update-retention` 每天台北時間 04:30 清除超過七天的編號，含停用機器人期間。每批最多五百筆，錯過可在 24 小時內補跑。

## 4. stats（統計）

- 在線人數：stats 實作 platform 定義的 `realtime.PresenceTracker`；gateway 在連線建立與每次 30 秒心跳 pong 時呼叫它，在 Redis ZSET（`stats:presence:conns`）登記或續租 2 分鐘租約（score = 到期毫秒時間戳；ZSET key TTL 設為 2 分 30 秒，Redis 重啟後由存活連線的心跳自動補回）；在線數計算未過期租約數，代表連線數而非不重複使用者數。
- **線上角色**　匿名租約以連線 ID 為成員，登入租約以 `連線 ID:工作階段 ID` 為成員。每條連線只有一筆租約，切角不變更租約。讀取時沿用最後觀測時間下限，列出未過期租約的不重複工作階段 ID，再由 `identity.ListOnlineCharacters` 一次查出仍有效的工作階段所選角色。角色須啟用且仍屬於登入者。角色名稱、職業及等級只從 PostgreSQL 讀取。Redis 不保存角色檔案或登入憑證。
- **峰值**　同一段 Redis Lua 在登記、續租、移除和定時清理時統計未過期租約並更新台北日期對應的峰值。觀測時間採各實例注入的時鐘，以 Redis 最近一次已處理的時間為下限。午夜前持續更新預計跨日的連線數，期間離線會扣除。午夜仍有效的租約自零時起算，剛好到期者不算。峰值相同保留最早的毫秒時間。公開查詢依相同的時間下限計數，不更動租約、觀測時間或峰值。
- **活動記號**　組裝根在已掛載的業務 API 完成後呼叫 `ObserveActivity(ctx)`，僅標示當日有活動。以已匹配的路由樣板判斷，含錯誤回應及重送。排除預檢、未匹配路由、健康檢查、監控、WebSocket、開發端點與 Telegram。每個程序按分鐘節流，失敗後下一秒可重試。跨日請求即使反向完成也分別標記。
- **暫存與快照**　Redis 的 `stats:presence:conns:daily:YYYY-MM-DD` 可保存 `activity=1`、`peak`、`peak_at_ms`，有效期 72 小時。這些暫存值可能因 Redis 重啟而遺失。`stats.daily-snapshot` 於台北時間 00:00:30 讀取前一天的值，再以單一交易寫入 PostgreSQL。詳見 [ADR-DRAFT-31](../adr/ADR-DRAFT-31-daily-online-peak.md)。
- **資料表**　`stats.daily_stats` 的 `day date` 為台北日期主鍵。`peak_online integer` 須為非負值，零值的 `peak_at timestamptz` 必須為 `NULL`。正值須有落在該日的時間。每個日期只保存第一次成功寫入的結果。
- `stats.online-broadcast` 每 10 秒清理已到期租約並取得最新在線數，直接 PUBLISH `system.online_count`（`{"online_count": <int>}`）到 `broadcast`（不經 outbox），**數字和上次送出的一樣就不送**（已確認 Q20，刻意變更 C42）；Redis 失敗時回傳錯誤並保留上次基準、不發布。連線增減時不立即廣播。
- 同一排程另以角色 ID 排序取得全體線上角色，對公開欄位計算 SHA-256。首次取得或摘要不同時，直接發布 `system.online_characters_changed` 至 `broadcast`，內容為 `{}`。只在程序保留前一次成功讀取的摘要供去重。名單取得失敗時不更新摘要，也不影響連線數廣播。
- **查詢**　`GET /stats/online` 公開回傳 `online_count`，Redis 暫時無法使用時記錄警告並回 200 與零值。`GET /stats/summary` 只回 `total_users`，每個 API 程序最多快取一筆，存活一分鐘。同一時間只讓一個請求重新計算，只有成功查詢才更新快取。其他請求在等待期間可因取消或逾時提前結束，不影響進行中的查詢。
- **角色查詢**　`GET /stats/online-characters` 允許匿名查詢，前端接入前只在整合測試掛載。回傳 `{items: [{id, player_code, name, job_class_id, level}], next_cursor}`。先合併篩選 `name`（最多 20 字元，不分英文字母大小寫的字面子字串）、`job_class_id`（含 0）、`min_level` 和 `max_level`（含兩端，1～200），再按角色 ID 升序分頁。`limit` 預設 20、最多 100，`cursor` 依角色 ID 接續。沒有符合條件的角色時回空陣列。資料來源暫時無法讀取時回 503 `STATS_PRESENCE_UNAVAILABLE`。

### 對其他模組的公開介面

| 介面 | 使用者 | 行為 |
|---|---|---|
| `Routes()` | 組裝根 | 掛載 `/stats/online` |
| `OnlineCharacterRoutes()`、`SummaryRoutes()` | 組裝根 | 分別提供線上角色名單和公開摘要，前端接入前僅由整合測試的 `HTTPHandlerWithTestRoutes` 掛載 |
| `ObserveActivity(ctx)` | 組裝根 | 業務請求完成時標記該日期有活動。無請求計數或內容 |
| `Register`、`Renew`、`Unregister` | realtime gateway | 以連線 ID 和工作階段 ID 維護在線租約與當日峰值，匿名的工作階段 ID 傳入零值 |
| `Jobs()` | worker | 註冊在線推播與每日快照 |

## 5. OCR（已移除）

此版本不提供截圖辨識或上傳預簽 URL（已確認 Q20，C43），因此沒有 `ocr` 模組、`platform/objectstore`、物件儲存設定與 S3 依賴。之後要做截圖辨識時，以新模組設計並寫 ADR。

---

## 附錄：攻略業務規則

> 本附錄定義 BOSS／地圖攻略與隊伍攻略工具的業務規則及權限。

### 1. 攻略模板

- 每個 BOSS 目標、每張地圖各最多一份攻略模板。
- 只有管理員能建立、覆寫、刪除模板，並查看攻略目標列表。
- 一般使用者只能讀**已發布**的模板；未發布的模板只有管理員看得到。
- 讀取 BOSS、地圖攻略需要登入。
- 模板儲存前要驗證：版本、區塊數上限、章節深度上限、小工具種類與設定、小工具 ID 在同一模板內唯一、內文 HTML 只允許白名單標籤。
- 兩位管理員同時第一次建立同一目標的攻略時，只有一方成功，另一方收到版本衝突。

### 2. 隊伍攻略與小工具狀態

- 隊伍攻略＝隊伍目標（BOSS 或地圖）的已發布模板，加上這支隊伍的小工具狀態（例如共用計數器）。
- 只有**目前的隊伍成員**能讀取隊伍攻略與更新小工具狀態。
- 更新狀態時帶上「基準版本」：
  - 基準版本 0 只能新增尚未存在的狀態。
  - 非 0 時，只有與目前版本相同才會寫入，寫入後版本加 1。
  - 不符時回衝突並附上最新狀態（不存在時為空），由前端合併後重送。
- 隊伍已不存在時回「找不到」。
- 狀態更新會即時通知隊伍房間內的成員（事件見 [通知、聊天與即時更新業務規則](05-realtime-notification-chat.md#附錄通知聊天與即時更新業務規則) §5）。

### 3. 保留的小工具 ID

- `party_member_colors`、`widget_sessions` 是系統保留的共享狀態，不能在模板中定義成一般小工具。
- 修改或清空模板時，只刪除模板裡已不存在的小工具狀態；這兩個保留狀態一律保留。
- `widget_sessions` 是前端協調用的資料，與登入工作階段無關。

## 附錄：管理業務規則

> 本附錄定義管理員功能、系統公告、跑馬燈、問題回報與 Telegram 管理指令的業務規則。

### 1. 管理員

- 帳號標記為管理員才能使用所有管理功能；非管理員一律拒絕。
- 管理功能：
  - 封禁清單（§2）
  - 隊伍清單顯示 ID、標題、種類、目標、範圍、公會 ID、狀態、建立與關閉時間及原因。包含隱藏、已關閉和公會隊，可依狀態及公會篩選。管理員可跨公會強制關團，原因為 `ADMIN`。每個在隊帳號都收到一則不署名通知。已關閉或查無回 404（C132、C133）。
  - 公會清單顯示 ID、名稱、啟用狀態、現有成員數、建立與解散時間。含已解散者，可依名稱片段及啟用狀態篩選（C132）。強制解散會停用公會、移除成員、取消待審入會申請、清除每週配對確認、關閉未結束的公會隊伍，通知並撤銷訂閱。公會不存在或已停用時回 204，不重複處理。
  - 已關閉隊伍滿 7 天後由每日清理刪除，清單沒有讀取期限，可能多留約一天（C174）。
  - 以上清單僅供管理員查閱，依建立時間及 ID 由大到小分頁。隊伍與公會摘要不含密碼、頻道或成員個資。
  - 儀表板統計只顯示正式會員總數與未關閉的隊伍數（C140、C141）。
  - 系統公告、跑馬燈（§3）
  - 問題回報（§4）

### 2. 封禁

- `POST /admin/bans` 必須擇一提供 `account_id` 或 `discord_id`。前者限現有且未合併的 OneShort 會員，即使只有快速登入也能封禁。後者使用完整 Discord ID，可預先封禁尚未綁定的身分。每輪回應只包含該輪指定的對象欄位（C128）。
- 封禁會員或已綁定的 Discord 時，撤銷該帳號的全部 session。提交後清快取並廣播撤銷以關閉連線，保留公會、隊伍與申請。禁止封禁本人或其他管理員，違反回 403（C129）。
- 理由選填，省略、`null` 或全空白都記為 `NULL`，其餘以純文字原樣儲存，最多 500 字。到期時間省略或 `null` 為永久，指定時以微秒精度比較，必須仍晚於建立時間（C130）。
- 到期即失效（登入時即時判斷）。
- 會員帳號與 Discord 身分可各自封禁。只要任一封禁有效，會員就無法重新登入。同一對象仍有有效封禁時重複新增回 409，解除或到期後可另開新的一輪。
- `GET /admin/bans` 可依 `account_id` 或 `discord_id` 擇一精確比對，也可不指定對象，並可搭配狀態篩選。保留每輪歷史，顯示建立與解除者的帳號 ID、理由及各時間。已解除優先歸為 `LIFTED`，其餘依期限分為 `ACTIVE` 或 `EXPIRED`。
- 只解除指定的有效紀錄並留下解除者與時間。查無回 404（結束超過 7 天而已被清理的輪次也回 404），已到期或已解除回 204 且不更動歷史。重新封禁不受舊紀錄的解除請求影響（C131）。解除或到期滿 7 天的輪次由 `identity.ban-retention` 刪除，永久封禁與仍有效者不刪。`GET /admin/bans` 不列出結束超過 7 天的輪次，永久封禁與仍有效者照常列出（C174）。

### 3. 系統公告與跑馬燈

#### 3.1 系統公告

- 內容必填，支援 Markdown，原文最多 4000 字，不接受全空白或 U+0000。儲存時保留前後空白與縮排。新增預設 `pinned=false`、`active=true`。編輯至少指定一項內容、置頂或啟用設定，不接受 `null`。停用後保留於管理列表，可再啟用。單筆刪除永久移除，清空包含已停用的公告。
- 公開列表只列有效公告，管理列表也列出停用的公告。兩者都先取**最新三則有效且置頂的公告**，其餘全部合併排序。兩段各依 `created_at DESC, id DESC` 排列。置頂名額按整份列表計算，跨頁不重算名額。編輯、切換置頂或啟用都保留原建立時間。
- 例如甲、乙、丙、丁依序建立且都置頂，之後發布一般公告戊。列表依序為丁、丙、乙、戊、甲。甲保留 `pinned=true`。丁停用後，公開列表為丙、乙、甲、戊，管理列表最後另列丁。
- 彈窗 `/announcements/latest` 與管理端主要公告都取最新建立的有效公告，與是否置頂無關，上例皆為戊。覆寫只改這一則的內容，保留 ID、作者、建立時間及置頂設定。沒有有效公告時建立一則有效的一般公告，其他資料維持原狀。
- 公開回傳 `id`、`content`、`pinned`、`created_at`。管理端另回 `active`、`created_by`（可為 `null`）。單筆查無回 404，列表為空回 `items: []` 與 `next_cursor: null`。清空時即使沒有公告也回 204。
- `oneshort seed` 首次以 `ADMIN01` 發布一則未置頂的有效歡迎公告，不建立跑馬燈。身分不符時略過，重跑保留後續編輯、停用或刪除結果。

#### 3.2 跑馬燈（NoticeBar）

- 與系統公告是**不同**的資料，跑馬燈不能拿公告內容替代。
- 單則最多 240 字；判斷空白與保存規則同公告。
- 設定時先停用原跑馬燈，再新增一則有效資料。清除時停用目前的跑馬燈。即使原本為空也回 204。
- 公開欄位為 `id`、`content`、`created_at`，管理端另回 `active`、`created_by`（可為 `null`）。查無有效資料回 404。
- 公告與跑馬燈各自通知所有連線重讀，事件不含內容或作者。只異動停用中的公告、重複清空、覆寫相同公告內容都不廣播。替換跑馬燈時會建立新 ID，即使原文相同也會廣播。

### 4. 問題回報

- 開放前只在整合測試掛載。前端接入並提供個資提醒時，一起開放公開回報及管理路由（C127）。
- 任何人都能送出回報。標題最多 128 字、描述最多 2000 字，皆必填且不可全空白。聯絡方式最多 128 字，省略、`null` 或全空白視為未填。所有文字均以原文字數計算，保留前後空白與換行，拒絕 U+0000，顯示時一律視為純文字。
- 每個 IP 每分鐘 3 次，重送也計入額度。匿名不記帳號且忽略 `Idempotency-Key`。訪客及會員可使用冪等鍵，帳號由有效 session 取得。已辨識的登入若在寫入或重放前失效，回 401（[ADR-DRAFT-28](../adr/ADR-DRAFT-28-public-session-idempotency.md)）。
- 公開列表只開放最新 50 筆，涵蓋所有狀態。先排除 `HIDDEN`，再依 `created_at DESC, id DESC` 取 50 筆，再套用游標。標題、描述、狀態、開發者回覆、回報 ID 及建立與更新時間公開。前端送出前須提醒使用者勿在標題或描述填寫個資，聯絡方式請填寫在專用欄位。
- 管理端依相同順序分頁查詢全部歷史，可依狀態篩選。列表與單筆詳情都包含完整聯絡方式、回報帳號 ID、`visibility`、`hidden_by`、`hidden_at`、`hidden_reason`。提交與更新成功只回傳公開欄位。公開清單使用 `PUBLIC` 的建立時間與 ID 部分索引，狀態篩選另有以 `status` 開頭的複合索引。帳號索引只涵蓋有回報者的資料列。
- 初始狀態為 `OPEN`。管理員可自由切換 `OPEN`、`IN_PROGRESS`、`COMPLETED`，包含直接完成或重新開啟。可只寫回覆，狀態不會自動改變。狀態、回覆與公開範圍至少傳一項，省略保留，回覆可傳 `null` 清除。回覆最多 2000 字，可多行，不接受全空白。
- 公開範圍預設為 `PUBLIC`。網站管理員可設 `HIDDEN` 並選填原因（`hidden_reason`，可為 `null` 或 1–500 字非全空白文字），記錄目前操作者與時間。只有明確送出 `visibility=HIDDEN` 才能提供原因。恢復 `PUBLIC` 時清空當前隱藏資訊，歷史仍保留。Telegram 只修改狀態及回覆。
- 建立時 `updated_at` 等於 `created_at`。狀態、回覆、公開範圍及原因都相同時不寫入，不刷新時間。異動時依注入時鐘更新，避免時鐘回撥令時間倒退。資料庫約束檢查文字、狀態和更新時間不得早於建立時間。

### 5. Telegram 管理指令

- 只處理 `message.chat.type=private`，且 `chat.id` 與 `from.id` 必須都等於設定的唯一管理員 ID、`from.is_bot=false`。忽略所有群組、頻道、其他人、編輯、轉傳、機器人及代發訊息。
- 指令可加上 `@機器人名稱`，名稱不分大小寫。指定其他機器人或一般文字時忽略。本人傳來未知的 `/` 指令回覆「未知指令，請用 /help」。保留 `/notice-clear`、`/bug-status`、`/bug-reply` 三個舊別名。
- 以 `update_id` 判斷重送，保留七天。使用錯誤只傳回用法，查無資料只傳回提示。傳送失敗不撤銷已完成的操作。
- 透過 Telegram 建立的公告與跑馬燈，以「系統管理員」帳號為作者。
- 回覆中的公告與問題回報 ID 顯示完整 UUID，避免前綴重複無法定位。

| 指令 | 說明 |
|---|---|
| `/announce <內容>` | 新增啟用的一般公告，內容原樣保留且最多 4000 字，回覆完整公告 ID |
| `/clear` | 直接清除所有公告，含停用項目 |
| `/delete <完整公告 UUID>` | 刪除指定公告 |
| `/notice <內容>` | 更新跑馬燈（最多 240 字） |
| `/notice_clear` | 清除跑馬燈 |
| `/bugs` | 最新 10 筆未完成（`OPEN` 或 `IN_PROGRESS`）的回報 |
| `/bugs all` | 最新 10 筆所有狀態的回報 |
| `/bugs done` | 最新 10 筆已完成的回報 |
| `/bug <ID 或前綴>` | 回報詳情；前綴至少 4 碼且必須唯一 |
| `/bug_status <完整 UUID> <open\|in_progress\|completed>` | 將小寫指令參數轉成對應的大寫回報狀態 |
| `/bug_reply <完整 UUID> <內容>` | 寫入開發者回覆，可多行，非空白且最多 2000 字，不改狀態。僅網站管理 API 能清除回覆 |
| `/help` | 指令說明 |

- `/bugs` 各種篩選都依建立時間、UUID 由新到舊回傳。每筆顯示完整 UUID、標題、狀態、建立時間和**完整聯絡方式**。`/bug` 增列完整描述、開發者回覆及更新時間。都不顯示回報者帳號。只在本人私訊查詢時回覆，新增回報不主動傳送。公開列表仍隱藏聯絡方式（Q26、C47、C134、C137）。

### 6. 錯誤情境

| 情境 |
|---|
| 請求格式錯誤 |
| 非管理員 |
| 目標資料不存在（強制解散公會例外，視為成功） |
| 封禁對象是自己或其他管理員 |
| Discord ID 格式錯誤、理由過長或期限已到 |
| 重複封禁（仍有效的封禁） |

## 附錄：在線人數與每日統計業務規則

> 本附錄定義在線連線、註冊會員與每日峰值的統計方式。

### 1. 統計定義

| 項目 | 定義 |
|---|---|
| 在線人數 | 目前即時連線的**連線數**，含匿名與登入；同一人開多個分頁各算一次，不是去重後的玩家數 |
| 線上角色 | 有效會員或訪客工作階段選用的啟用角色。同一角色開多頁或多部裝置只列一次。同帳號同時在不同裝置選用不同角色，分開列出 |
| 活動日期 | 當天有業務 API 請求或有效的在線租約。不計算每日流量（C142） |
| 每日峰值 | 最高同時在線連線數，以及首次達到的時間。兩次推播之間自 20 增至 35 再回到 20，仍記 35（C143） |
| 總使用者數 | 已註冊的正式會員（排除歷史上已合併的帳號）。含網站管理員、無角色與封禁中的會員。排除訪客及 Telegram 系統作者（C139、C140） |

- 斷線未正常結束的連線，約 2 分鐘沒有心跳後不再計入。

### 2. 對外行為

- 公開查詢目前在線人數（頁面初始化用）。
- 匿名瀏覽者也能查詢、搜尋線上角色。名單可用角色 ID 指定私訊對象，附玩家代碼，不提供帳號或工作階段 ID。私訊資格另由訊息模組核對。
- 最後一條連線正常關閉即移出名單，異常中斷時最遲於最後續租兩分鐘後到期。工作階段已撤銷、逾期或訪客身分結束時，不等租約到期就從下一次查詢排除。切角或角色資料變更依查詢當下的資料顯示。
- 首次載入、收到 `system.online_characters_changed`、重連或重新同步時，從第一頁重新取得名單。查詢失敗時顯示暫時無法取得，不以大廳發言紀錄代替。
- 公開摘要約每分鐘更新註冊會員總數。線上角色名單、摘要與管理儀表板路由在前端接入前只在整合測試掛載。
- 在線人數每 10 秒推送一次，數字沒變時不送（design/08）。

### 3. 每日彙整

- 每天 00:00:30 將前一天的峰值和時間存成一筆紀錄。沒有在線連線但有業務請求時記 0，時間留空。兩者皆無時保留缺日（C144）。
- 日期區間依遊戲時區 `Asia/Taipei` 計算（C16）。
- 當日可補跑。Redis 讀取失敗、資料不完整或資料庫寫入失敗時，交由排程器依一般規則重試。缺日屬成功略過，已保存的快照不覆寫。
- 若 Redis 在彙整前遺失暫存值，當日峰值可能較低或缺漏，系統不推估遺失的數字。

### 4. 刻意不做

- 統計後台頁、每日統計查詢 API、不重複訪客數（UV）、圖表、報表、排行。
