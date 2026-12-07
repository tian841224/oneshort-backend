# 06 — 其他模組：catalog、guide、moderation、stats

## 1. catalog（參照資料）

- 表（schema `catalog`）：`maps`、`raid_targets`（`kind` = BOSS／GROUP，取代舊 `raid_boss_options`）、`job_classes`。
- `maps` 的主鍵 `id` 是目錄自己指派的穩定 ID（地區代碼 × 1000 + 地區內流水號，規則見 [catalog/README §2](../catalog/README.md#2-地圖-id-規則)），**不是**遊戲內的地圖 ID。遊戲地圖 ID 另存在 `game_map_id`，可為空、不唯一。其他模組一律存 `maps.id`。`code`（`id` 補零成 5 碼）唯一。
- `job_classes.id` 用遊戲職業代碼，`raid_targets.id` 是寫定在清單裡的 UUIDv7（不沿用舊系統的 UUID），規則見 [catalog/README §3、§4](../catalog/README.md#3-職業-id-規則)。
- 資料清單、來源（楓情報 kafuffu20.com）與維護流程見 [docs/catalog/](../catalog/README.md)。
- 唯讀，不提供寫入 API。**migration 只建表；資料**來自 repo 內的 `db/catalog/*.json`（依 [docs/catalog/](../catalog/README.md) 的清單產生），由冪等的 `oneshort seed-catalog`（upsert）寫入，部署流程每次執行。
- 公開 view：`maps_v`、`raid_targets_v`、`job_classes_v`。
- API：`GET /catalog/maps`、`GET /catalog/raid-targets`、`GET /catalog/job-classes`（公開，`Cache-Control: public, max-age=300`，一次回傳全部、`next_cursor` 永遠是 null）。
  - `maps`：回傳全部地圖，欄位 `id, code, region, name`，依 `sort_order` 排序。「隱藏地圖」只是入口隱藏的一般地圖，由 `region` 標示，不做特別處理。
  - `raid-targets`：只回傳 `is_enabled` 的目標，可用 `?kind=BOSS|GROUP` 篩選（其他值回 400 `CATALOG_RAID_TARGET_KIND_INVALID`），欄位 `id, kind, name, sort_order`，依種類、`sort_order` 排序。
  - `job-classes`：欄位 `id, name`，依 `id` 排序。
- 職業 ID 與「職業 OR 條件」的比對邏輯放在 `internal/kernel/jobclass`，供 party 與 guild 共用。

catalog 對其他模組的公開介面（`internal/catalog` 主套件的 `*catalog.Module` 匯出方法；回傳 `catalog.RaidTarget`、`catalog.Map`）：

| 方法 | 呼叫者 | 說明 |
|---|---|---|
| `FindRaidTarget(ctx, q, id)`、`FindRaidTargetByName(ctx, q, name)` | party、guild | 解析 BOSS／GROUP 目標（名稱回查規則同舊系統）；回傳 `(值, found, err)`，查不到時由呼叫方回自己的錯誤碼 |
| `FindMap(ctx, q, id)`、`FindMapByName(ctx, q, name)` | party、guide | 解析地圖；名稱重複時取 `sort_order` 最小的一筆 |
| `HasJobClass(ctx, q, id)` | party、guild | 驗證職業 ID（identity 的角色以外鍵 `characters_job_class_id_fk` 驗證，不呼叫） |

實作位置：`internal/catalog/catalog.go`（扁平模組結構的參照範本，[ADR-DRAFT-14](../adr/ADR-DRAFT-14-flat-go-modules.md)）。消費端可以直接呼叫，或在自己的套件定義只含所需方法的小介面，由組裝根注入（[framework/03 §2.1](../framework/03-module-anatomy.md#21-對外契約與跨模組溝通)）。

## 2. guide（攻略）

業務規則基準：本文[附錄](#附錄攻略業務規則)。

| 表（schema `guide`） | 說明 |
|---|---|
| `guide_templates` | `id`, `raid_target_id` 或 `map_id`（恰好一個）, `content jsonb`, `version`, `published`, `updated_by`, `updated_at`；每個目標最多一份（`ON CONFLICT` 防並行首次建立） |
| `guide_widget_states` | `party_id`, `widget_id`, `state jsonb`, `revision`；`PRIMARY KEY(party_id, widget_id)` |

- 模板驗證（版本、區塊數、章節深度、20 種 widget 與設定、widget ID 唯一、HTML 白名單）沿用舊 `validator.go` 規則，移到 `internal/guide/domain/template.go`。
- 保留 ID：`party_member_colors`、`widget_sessions` 不能出現在模板中；修改或清空模板時只刪真正失效的 widget 狀態，這兩個保留。
- 狀態寫入：`PUT /parties/{id}/guide/states/{widgetId}`，帶 `base_revision`。`0` 只允許新增；非 0 只允許更新相同 revision；衝突回 409 並附最新狀態（不存在時為 `null`）。
- **所有隊伍一律存 PostgreSQL**（舊系統依隊伍存在 Redis 或 SQL 分兩套）。
- 權限：讀寫隊伍攻略需 `party.GetMemberCapabilities().IsMember`；模板管理需管理員。
- **端點擁有權**：`/parties/{partyId}/guide*`、`/catalog/*/{id}/guide`、`/admin/guides*` 雖然路徑在其他資源下，都由 guide 模組實作（OpenAPI tag `guide`）。
- guide 沒有對其他模組的公開介面；它呼叫 catalog（目標存在）與 party（成員資格）。

## 3. moderation（管理後台）

| 功能 | 表（schema `moderation`） | 規則來源 |
|---|---|---|
| 系統公告 | `announcements(id, content, priority, active, created_by, created_at)` | 舊 `admin.md`：多則有效、`priority DESC, created_at DESC`、Markdown ≤ 4000 字、最新一則給彈窗、「主要公告」= 最新一則 |
| 跑馬燈 | `notices(id, content, active, created_by, created_at)` | ≤ 240 字；更新 = 停用舊的 + 新增一筆 |
| 問題回報 | `bug_reports(id, title, description, contact, status, developer_reply, reporter_account_id, created_at, updated_at)` | 公開提交（不需登入、限流）；公開列表最新 50 筆並遮蔽 reporter 與 contact；管理員更新狀態與回覆 |
| Telegram 去重 | `telegram_updates(update_id, received_at)` | 取代 Redis 去重；保留 7 天 |

- **封禁**：資料在 identity（`identity.bans`），moderation 透過 `identity.Bans` 介面操作；封禁生效時撤銷該帳號所有 session。解除封禁不刪資料，記錄解除時間與解除者（`lifted_at`、`lifted_by`）。
- **強制關團／解散公會**：呼叫 `party.ForceClose`、`guild.ForceDisband`（傳入管理員帳號 ID），不自己寫別人的表。
- **管理員判斷**：`Principal.IsAdmin` 來自 session 快取的帳號資料（每 30 秒內反映 DB 變更，權限變更時主動失效），不再相信 token 內容。
- **管理儀表板統計**：`total_users` = `identity.CountMembers`（不含訪客）；`active_parties` = `party.CountActiveParties`（RECRUITING＋ACTIVE）。
- **端點擁有權**：`/admin/stats`、`/admin/bans`、`/admin/parties`、`/admin/guilds`、`/admin/announcements*`、`/admin/notice`、`/admin/bug-reports/*` 由 moderation 實作（tag `moderation`），內部呼叫 identity／party／guild 的公開介面。`/admin/guides*` 屬於 guide。
- **帳號合併與清除**：
  - `bug_reports.reporter_account_id` → `identity.accounts(id)` `ON DELETE SET NULL`：訪客帳號被清除時保留回報內容，只移除回報者。
  - moderation 實作 `identity.MergeParticipant`（`MergeAccounts`、`MergeGuest`）：把來源帳號的回報改到目標帳號（沿用舊系統合併時搬移 bug_reports 的行為）；沒有 blocker。
- moderation 沒有給其他模組呼叫的公開介面（只實作 identity 定義的鉤子介面）。
- **公告與跑馬燈變更**：enqueue 事件到 `broadcast`。

### 3.1 Telegram 機器人

- `POST /api/v3/webhooks/telegram`：驗 `X-Telegram-Bot-Api-Secret-Token`（常數時間比較）→ 檢查允許的 chat ID → `telegram_updates` 去重 → 解析指令 → 以系統管理員帳號（migration 建立的固定 UUID 帳號，UUID 是程式常數）呼叫 moderation 的用例 → 立即回 200，回覆訊息由背景 goroutine 送出（有逾時）。
- 指令表沿用舊 `admin.md`。`TELEGRAM_BOT_TOKEN` 未設定時視為停用，用 noop sender，webhook 回 404。
- 外部 HTTP 呼叫封裝在 `internal/moderation/telegram`（adapter），測試用 fake。

## 4. stats（統計）

- 在線人數：stats 實作 platform 定義的 `realtime.PresenceTracker`；gateway 在連線建立與每次 30 秒心跳 pong 時呼叫它，在 Redis ZSET（`stats:presence:conns`）登記或續租 2 分鐘租約（score = 到期毫秒時間戳；ZSET key TTL 設為 2 分 30 秒，Redis 重啟後由存活連線的心跳自動補回）；在線數 = 未過期租約數（是連線數，不是不重複使用者數，沿用舊定義）。
- 請求計數與峰值：Redis 計數器（可遺失）。
- 每日快照：`stats.daily-snapshot` 工作在遊戲時區的 00:00:30 寫入 `stats.daily_stats`（舊系統用程序本地時區，與預熱工作的時區不一致，這裡統一修正）。
- `stats.online-broadcast` 每 10 秒清理已到期租約並取得最新在線數，直接 PUBLISH `system.online_count`（`{"online_count": <int>}`）到 `broadcast`（不經 outbox），**數字和上次送出的一樣就不送**（已確認 Q20，刻意變更 C42）；Redis 失敗時回傳錯誤並保留上次基準、不發布。連線增減時不立即廣播。
- API：`GET /stats/online`（`public`，唯讀查詢未過期租約數回傳 `{"online_count": <int>}`；Redis 暫時不可用時記錄 warn log 並降級回傳 `200 {"online_count": 0}`）、`GET /stats/summary`。

## 5. OCR（已移除）

舊系統的截圖辨識（一律回 503）與上傳預簽 URL **不實作**（已確認 Q20，刻意變更 C43）。因此新系統沒有 `ocr` 模組、`platform/objectstore`、物件儲存設定與 S3 依賴。之後要做截圖辨識時，以新模組重新設計並寫 ADR。

---

## 附錄：攻略業務規則

> 舊系統 BOSS／地圖攻略與隊伍攻略小工具的業務規則。只描述使用者看得到的規則與權限；舊系統的資料表、Redis 結構、交易與重試方式不在此列，新系統不必沿用。
> 標記「⚠ 待確認」的條目，是難以判斷屬於業務規則還是舊實作副作用的內容。
> 來源：舊後端 `oneshort-backend-old` commit `e474c97` 的規格，只保留業務邏輯。本附錄內的「§N」指本附錄的第 N 節。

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

> 舊系統的管理員功能、系統公告、跑馬燈、問題回報與 Telegram 管理指令。只描述業務規則；舊系統的中介層、快取與 Telegram 訊息組裝實作不在此列，新系統不必沿用。
> 標記「⚠ 待確認」的條目，是難以判斷屬於業務規則還是舊實作副作用的內容。
> 來源：舊後端 `oneshort-backend-old` commit `e474c97` 的規格，只保留業務邏輯。本附錄內的「§N」指本附錄的第 N 節。

### 1. 管理員

- 帳號標記為管理員才能使用所有管理功能；非管理員一律拒絕。
- 管理功能：
  - 封禁清單（§2）
  - 列出所有隊伍（不分狀態，含隱藏）、強制關閉問題隊伍
  - 列出所有公會與成員數、強制解散公會（停用公會、移除成員、關閉該公會隊伍；公會不存在或已停用時視為成功、不做任何事）
  - 儀表板統計：總帳號數、進行中隊伍數（只算 `RECRUITING`／`ACTIVE`）
  - 系統公告、跑馬燈（§3）
  - 問題回報（§4）

### 2. 封禁

- 以 Discord 帳號為對象，可設定到期時間；未設定為永久。
- 到期即失效（登入與合併時即時判斷）。
- 對已到期的封禁可以再次封禁（視為新的一輪：新的時間、理由、管理員）；仍有效或永久的封禁不能被覆寫，回「衝突」。
- 解除舊一輪封禁不會影響新一輪封禁。
- 封禁時若該 Discord 帳號剛好正在合併，要以合併後的帳號為準，不能封到已被合併清空的舊帳號。

### 3. 系統公告與跑馬燈

#### 3.1 系統公告

- 可同時有多則有效公告；管理列表依優先度高到低、再依建立時間新到舊排序。
- 公開端點只回傳**最新的一則**有效公告，供前端公告視窗使用。
- 內容支援 Markdown，最多 4000 字；只用去除前後空白判斷是否為空，儲存時保留原始空白與縮排。

#### 3.2 跑馬燈（NoticeBar）

- 與系統公告是**不同**的資料，跑馬燈不能拿公告內容替代。
- 單則最多 240 字；判斷空白與保存規則同公告。
- 同時只有一則有效；設定新內容會取代舊的；可清除。
- 跑馬燈變更會即時推送給所有連線。

### 4. 問題回報

- 任何人（不需登入）都可以送出：標題（必填，最多 128 字）、描述（必填，最多 2000 字）、聯絡方式（選填，最多 128 字）。內容清理後標題或描述為空時拒絕。
- 狀態：`open`、`in_progress`、`completed`。
- 管理員可查詢、更新狀態、寫開發者回覆（最多 2000 字，可多行）。

### 5. Telegram 管理指令

- 只接受設定好的群組；其他來源的訊息一律靜默忽略。
- 白名單群組中，不在指令表內的 `/` 指令回覆「未知指令，請用 /help」；不是指令的一般訊息忽略。
- 同一則 Telegram 訊息重送時只執行一次。
- 透過 Telegram 建立的公告與跑馬燈，以「系統管理員」帳號為作者。
- 回覆中的公告與問題回報 ID 顯示完整 UUID，避免前綴重複無法定位。

| 指令 | 說明 |
|---|---|
| `/announce <內容>` | 新增公告，回覆完整公告 ID |
| `/clear` | 清除所有公告 |
| `/delete <公告 ID>` | 刪除指定公告 |
| `/notice <內容>` | 更新跑馬燈（最多 240 字） |
| `/notice-clear` | 清除跑馬燈 |
| `/bugs` | 最新 10 筆未完成（open＋in_progress）的回報 |
| `/bugs all` | 最新 10 筆所有狀態的回報 |
| `/bugs done` | 最新 10 筆已完成的回報 |
| `/bug <ID 或前綴>` | 回報詳情；前綴至少 4 碼且必須唯一 |
| `/bug-status <ID> <open\|in_progress\|completed>` | 更新狀態 |
| `/bug-reply <ID> <內容>` | 寫入開發者回覆，可多行 |
| `/help` | 指令說明 |

- 舊系統 Telegram 回覆中的聯絡方式會被部分遮蔽。新系統改為**完整顯示**：白名單群組只有管理員，需要聯絡方式回覆玩家（已確認 Q26，刻意變更 C47）。公開列表仍遮蔽聯絡方式。

### 6. 錯誤情境

| 情境 |
|---|
| 請求格式錯誤 |
| 非管理員 |
| 目標資料不存在 |
| 重複封禁（仍有效的封禁） |

## 附錄：在線人數與每日統計業務規則

> 舊系統的在線人數與每日流量統計規則。只描述統計的定義與對外行為；舊系統的 Redis 金鑰、計數腳本、排程實作不在此列，新系統不必沿用。
> 標記「⚠ 待確認」的條目，是難以判斷屬於業務規則還是舊實作副作用的內容。
> 來源：舊後端 `oneshort-backend-old` commit `e474c97` 的規格，只保留業務邏輯。本附錄內的「§N」指本附錄的第 N 節。

### 1. 統計定義

| 項目 | 定義 |
|---|---|
| 在線人數 | 目前即時連線的**連線數**，含匿名與登入；同一人開多個分頁各算一次，不是去重後的玩家數 |
| 每日請求數 | 當日業務 API 請求總數；不含健康檢查、監控、即時連線本身與 CORS 預檢 |
| 每日峰值 | 當日最高同時在線人數，以及發生的時間 |
| 總使用者數 | 帳號總數 |

- 斷線未正常結束的連線，約 2 分鐘沒有心跳後不再計入。

### 2. 對外行為

- 公開查詢目前在線人數（頁面初始化用）。
- 公開查詢總使用者數（約 1 分鐘更新一次）。
- 在線人數有變動時推送給所有連線（新系統見 design/08）。

### 3. 每日彙整

- 每天午夜後把前一天的請求數與峰值存成每日紀錄。
- 舊系統以程式所在主機的時區分日（新系統見 design/08 C16）。
- 錯過或失敗時沒有補跑（新系統見 design/08 C23）。
- 舊系統前一天的計數約保留 48 小時，是實作上的保險時間，不是業務承諾。新系統的補跑規則以 design/08 C23 為準（當日內可補跑）。

### 4. 刻意不做

- 統計後台頁、每日統計查詢 API、不重複訪客數（UV）、圖表、報表、排行。
