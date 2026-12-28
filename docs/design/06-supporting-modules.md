---
description: 參照資料、攻略、公開內容、問題回報與統計的資料表、公開介面及業務規則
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
  - db/migrations/20261215103517_moderation_bug_reports.sql
  - db/migrations/bug_reports_integration_test.go
  - internal/app/bug_reports_integration_test.go
  - internal/app/bug_report_pages_integration_test.go
  - internal/app/bug_reports_security_integration_test.go
  - db/migrations/20261215133656_admin_lists_and_ban_reason.sql
  - db/migrations/admin_lists_integration_test.go
  - db/migrations/20261215165123_moderation_telegram_updates.sql
  - db/migrations/telegram_updates_integration_test.go
  - db/migrations/20261222151221_remove_admin.sql
  - db/migrations/remove_admin_integration_test.go
  - internal/app/admin_removed_test.go
  - internal/app/admin_removed_integration_test.go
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
- 權限：讀寫隊伍攻略需 `party.GetMemberCapabilities().IsMember`。模板管理由獨立後台負責（C182），介面待攻略排入開發時確認。
- **端點擁有權**：`/parties/{partyId}/guide*`、`/catalog/*/{id}/guide` 雖然路徑在其他資源下，都由 guide 模組實作（OpenAPI tag `guide`）。
- guide 沒有對其他模組的公開介面；它呼叫 catalog（目標存在）與 party（成員資格）。

## 3. moderation（公開內容與問題回報）

本模組只提供玩家看得到的公告、跑馬燈與問題回報。發布公告、處理回報、封禁、強制關隊與強制解散公會由獨立後台負責，本服務沒有管理員身分與管理路由（C182，[ADR-DRAFT-47](../adr/ADR-DRAFT-47-remove-admin.md)）。

| 功能 | 表（schema `moderation`） | 規則來源 |
|---|---|---|
| 系統公告 | `announcements(id, content, pinned, active, created_by, created_at)` | Markdown 最多 4000 字。列表先取最新三則有效置頂，其餘依建立時間排序。彈窗取最新建立的有效公告（C116、C117） |
| 跑馬燈 | `notices(id, content, active, created_by, created_at)` | 純文字最多 240 字。部分唯一索引 `notices_active_uq` 限制最多一則有效 |
| 問題回報 | `bug_reports(id, title, description, contact, status, developer_reply, visibility, hidden_by, hidden_at, hidden_reason, reporter_account_id, created_at, updated_at)` | 公開提交與最新 50 筆可見回報分頁（C122、C123、C126） |
| 回報公開範圍歷史 | `bug_report_visibility_log(id, report_id, actor_id, visibility, reason, changed_at)` | 外鍵指向回報與操作者帳號，本服務目前不讀寫 |

- **操作者欄位**　`created_by`、`hidden_by`、`actor_id` 與 `identity.bans` 的建立、解除者仍以外鍵指向 `identity.accounts`。獨立後台如何記錄操作者尚未決定，先維持原欄位。
- **端點擁有權**：`/announcements*`、`/notice`、`/bug-reports` 由 moderation 實作（tag `moderation`）。
- **帳號清除**：
  - `bug_reports.reporter_account_id` → `identity.accounts(id)` `ON DELETE SET NULL`：訪客帳號被清除時保留回報內容，只移除回報者。
  - 訪客登入既有會員時，回報仍屬於原訪客。
- **公告與跑馬燈**　兩表的 `created_by` 皆以外鍵參照 `identity.accounts(id)`，刪除帳號時設為 NULL。長度和非空白限制由資料庫檢查。公告依 `(created_at DESC, id DESC)` 分別為全部、有效及有效置頂建立索引。

moderation 對其他模組的公開介面如下。

| 方法 | 呼叫者 | 說明 |
|---|---|---|
| `Routes()` | 組裝根 | 公告與跑馬燈的三條公開路由 |
| `BugReportRoutes()` | 組裝根的整合測試 | 回報的兩條公開路由。前端接入時才加入 `APIRoutes()`（C127） |

## 4. stats（統計）

- 在線人數：stats 實作 platform 定義的 `realtime.PresenceTracker`；gateway 在連線建立與每次 30 秒心跳 pong 時呼叫它，在 Redis ZSET（`stats:presence:conns`）登記或續租 2 分鐘租約（score = 到期毫秒時間戳；ZSET key TTL 設為 2 分 30 秒，Redis 重啟後由存活連線的心跳自動補回）；在線數計算未過期租約數，代表連線數而非不重複使用者數。
- **線上角色**　匿名租約以連線 ID 為成員，登入租約以 `連線 ID:工作階段 ID` 為成員。每條連線只有一筆租約，切角不變更租約。讀取時沿用最後觀測時間下限，列出未過期租約的不重複工作階段 ID，再由 `identity.ListOnlineCharacters` 查 Redis 取得仍有效的工作階段所選角色。角色須啟用且仍屬於登入者。角色名稱、職業及等級只從 PostgreSQL 讀取。在線租約不保存角色檔案或登入憑證。
- **峰值**　同一段 Redis Lua 在登記、續租、移除和定時清理時統計未過期租約並更新台北日期對應的峰值。觀測時間採各實例注入的時鐘，以 Redis 最近一次已處理的時間為下限。午夜前持續更新預計跨日的連線數，期間離線會扣除。午夜仍有效的租約自零時起算，剛好到期者不算。峰值相同保留最早的毫秒時間。公開查詢依相同的時間下限計數，不更動租約、觀測時間或峰值。
- **活動記號**　組裝根在已掛載的業務 API 完成後呼叫 `ObserveActivity(ctx)`，僅標示當日有活動。以已匹配的路由樣板判斷，含錯誤回應及重送。排除預檢、未匹配路由、健康檢查、監控、WebSocket 與開發端點。每個程序按分鐘節流，失敗後下一秒可重試。跨日請求即使反向完成也分別標記。
- **暫存與快照**　Redis 的 `stats:presence:conns:daily:YYYY-MM-DD` 可保存 `activity=1`、`peak`、`peak_at_ms`，有效期 72 小時。這些暫存值可能因 Redis 重啟而遺失。`stats.daily-snapshot` 於台北時間 00:00:30 讀取前一天的值，再以單一交易寫入 PostgreSQL。詳見 [ADR-DRAFT-31](../adr/ADR-DRAFT-31-daily-online-peak.md)。
- **資料表**　`stats.daily_stats` 的 `day date` 為台北日期主鍵。`peak_online integer` 須為非負值，零值的 `peak_at timestamptz` 必須為 `NULL`。正值須有落在該日的時間。每個日期只保存第一次成功寫入的結果。
- `stats.online-broadcast` 每 10 秒清理已到期租約並取得最新在線數，直接 PUBLISH `system.online_count`（`{"online_count": <int>}`）到 `broadcast`（不經 outbox），**數字和上次送出的一樣就不送**（已確認 Q20，刻意變更 C42）；Redis 失敗時回傳錯誤並保留上次基準、不發布。連線增減時不立即廣播。
- 同一排程另以角色 ID 排序取得全體線上角色，對公開欄位計算 SHA-256。首次取得或摘要不同時，直接發布 `system.online_characters_changed` 至 `broadcast`，內容為 `{}`。只在程序保留前一次成功讀取的摘要供去重。名單取得失敗時不更新摘要，也不影響連線數廣播。
- **查詢**　`GET /stats/online` 公開回傳 `online_count`，Redis 暫時無法使用時記錄警告並回 200 與零值。`GET /stats/summary` 只回 `total_users`，每個 API 程序最多快取一筆，存活一分鐘。同一時間只讓一個請求重新計算，只有成功查詢才更新快取。其他請求在等待期間可因取消或逾時提前結束，不影響進行中的查詢。
- **角色查詢**　`GET /stats/online-characters` 允許匿名查詢，所有環境都掛載（C187）。回傳 `{items: [{id, player_code, name, job_class_id, level}], next_cursor}`。先合併篩選 `q`（最多 20 字元。角色名稱包含 `q`，或玩家代碼包含去掉開頭 `#` 後的 `q` 即符合，英文不分大小寫、按字面比對、沒有萬用字元，沒有代碼的角色只比對名稱，C189）、`job_class_id`（含 0）、`min_level` 和 `max_level`（含兩端，1～200），再按角色 ID 升序分頁。`limit` 預設 20、最多 100，`cursor` 依角色 ID 接續。沒有符合條件的角色時回空陣列。資料來源暫時無法讀取時回 503 `STATS_PRESENCE_UNAVAILABLE`。

### 對其他模組的公開介面

| 介面 | 使用者 | 行為 |
|---|---|---|
| `Routes()` | 組裝根 | 掛載 `/stats/online` |
| `OnlineCharacterRoutes()` | 組裝根 | 提供線上角色名單，由 `APIRoutes()` 掛載（C187） |
| `SummaryRoutes()` | 組裝根 | 提供公開摘要，前端接入前僅由整合測試的 `HTTPHandlerWithTestRoutes` 掛載 |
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
- 模板的建立、覆寫與刪除由獨立後台負責（C182）。
- 玩家只能讀**已發布**的模板。
- 讀取 BOSS、地圖攻略需要登入。
- 模板儲存前要驗證：版本、區塊數上限、章節深度上限、小工具種類與設定、小工具 ID 在同一模板內唯一、內文 HTML 只允許白名單標籤。
- 同時第一次建立同一目標的攻略時，只有一方成功，另一方版本衝突。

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

## 附錄：公開內容與問題回報業務規則

> 本附錄定義系統公告、跑馬燈與問題回報在本服務的業務規則。內容的建立、編輯與處理由獨立後台負責（C182）。封禁的檢查規則見 [身分與登入附錄 §6](02-identity-and-session.md#6-封禁)。

### 1. 系統公告

- 內容支援 Markdown，原文最多 4000 字，不得全空白。
- 公開列表只列有效公告，先取**最新三則有效且置頂的公告**，其餘全部合併排序。兩段各依 `created_at DESC, id DESC` 排列。置頂名額按整份列表計算，跨頁不重算名額。
- 例如甲、乙、丙、丁依序建立且都置頂，之後發布一般公告戊。列表依序為丁、丙、乙、戊、甲。甲保留 `pinned=true`。丁停用後，列表為丙、乙、甲、戊。
- 彈窗 `/announcements/latest` 取最新建立的有效公告，與是否置頂無關，上例為戊。
- 回傳 `id`、`content`、`pinned`、`created_at`，不含作者與啟用狀態。單筆查無回 404，列表為空回 `items: []` 與 `next_cursor: null`。

### 2. 跑馬燈（NoticeBar）

- 與系統公告是**不同**的資料，跑馬燈不能拿公告內容替代。
- 單則最多 240 字，同一時間最多一則有效。
- 回傳 `id`、`content`、`created_at`，不含作者與啟用狀態。查無有效資料回 404。

### 3. 問題回報

- 開放前只在整合測試掛載，前端接入並提供個資提醒時開放（C127）。
- 任何人都能送出回報。標題最多 128 字、描述最多 2000 字，皆必填且不可全空白。聯絡方式最多 128 字，省略、`null` 或全空白視為未填。所有文字均以原文字數計算，保留前後空白與換行，拒絕 U+0000，顯示時一律視為純文字。
- 每個 IP 每分鐘 3 次，重送也計入額度。匿名不記帳號且忽略 `Idempotency-Key`。訪客及會員可使用冪等鍵，帳號由有效 session 取得。送出時登入已失效視同匿名，通過 session 檢查後帳號才結束則回 401（[ADR-DRAFT-28](../adr/ADR-DRAFT-28-public-session-idempotency.md)）。
- 公開列表只開放最新 50 筆，涵蓋所有狀態。先排除 `HIDDEN`，再依 `created_at DESC, id DESC` 取 50 筆，再套用游標。標題、描述、狀態、開發者回覆、回報 ID 及建立與更新時間公開。前端送出前須提醒使用者勿在標題或描述填寫個資，聯絡方式請填寫在專用欄位。
- 聯絡方式、回報帳號與隱藏資訊不出現在任何回應。
- 初始狀態為 `OPEN`，另有 `IN_PROGRESS`、`COMPLETED`。公開範圍預設為 `PUBLIC`。建立時 `updated_at` 等於 `created_at`。資料庫約束檢查文字、狀態、公開範圍和更新時間不得早於建立時間。

### 4. 錯誤情境

| 情境 |
|---|
| 請求格式錯誤 |
| 沒有有效的公告或跑馬燈 |
| 回報次數過多 |

## 附錄：在線人數與每日統計業務規則

> 本附錄定義在線連線、註冊會員與每日峰值的統計方式。

### 1. 統計定義

| 項目 | 定義 |
|---|---|
| 在線人數 | 目前即時連線的**連線數**，含匿名與登入；同一人開多個分頁各算一次，不是去重後的玩家數 |
| 線上角色 | 有效會員或訪客工作階段選用的啟用角色。同一角色開多頁或多部裝置只列一次。同帳號同時在不同裝置選用不同角色，分開列出 |
| 活動日期 | 當天有業務 API 請求或有效的在線租約。不計算每日流量（C142） |
| 每日峰值 | 最高同時在線連線數，以及首次達到的時間。兩次推播之間自 20 增至 35 再回到 20，仍記 35（C143） |
| 總使用者數 | 已註冊的正式會員（排除歷史上已合併的帳號）。含無角色與封禁中的會員。排除訪客（C140） |

- 斷線未正常結束的連線，約 2 分鐘沒有心跳後不再計入。

### 2. 對外行為

- 公開查詢目前在線人數（頁面初始化用）。
- 匿名瀏覽者也能查詢、搜尋線上角色。名單可用角色 ID 指定私訊對象，附玩家代碼，不提供帳號或工作階段 ID。私訊資格另由訊息模組核對。
- 最後一條連線正常關閉即移出名單，異常中斷時最遲於最後續租兩分鐘後到期。工作階段已撤銷、逾期或訪客身分結束時，不等租約到期就從下一次查詢排除。切角或角色資料變更依查詢當下的資料顯示。
- 首次載入、收到 `system.online_characters_changed`、重連或重新同步時，從第一頁重新取得名單。查詢失敗時顯示暫時無法取得，不以大廳發言紀錄代替。
- 公開摘要約每分鐘更新註冊會員總數。摘要路由在前端接入前只在整合測試掛載。線上角色名單已開放（C187）。
- 在線人數每 10 秒推送一次，數字沒變時不送（design/08）。

### 3. 每日彙整

- 每天 00:00:30 將前一天的峰值和時間存成一筆紀錄。沒有在線連線但有業務請求時記 0，時間留空。兩者皆無時保留缺日（C144）。
- 日期區間依遊戲時區 `Asia/Taipei` 計算（C16）。
- 當日可補跑。Redis 讀取失敗、資料不完整或資料庫寫入失敗時，交由排程器依一般規則重試。缺日屬成功略過，已保存的快照不覆寫。
- 若 Redis 在彙整前遺失暫存值，當日峰值可能較低或缺漏，系統不推估遺失的數字。

### 4. 刻意不做

- 統計後台頁、每日統計查詢 API、不重複訪客數（UV）、圖表、報表、排行。
