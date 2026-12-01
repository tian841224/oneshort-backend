# 06 — 其他模組：catalog、guide、moderation、stats、ocr

## 1. catalog（參照資料）

- 表（schema `catalog`）：`maps`、`raid_targets`（`kind` = BOSS／GROUP，取代舊 `raid_boss_options`）、`job_classes`。
- `maps` 的主鍵 `id` 是目錄自己指派的穩定 ID（= 舊資料的 `sort_order`），**不是**遊戲內的地圖 ID。遊戲地圖 ID 另存在 `game_map_id`，不唯一（舊資料有 7 組重複）。其他模組一律存 `maps.id`。`code`（5 碼數字）唯一。
- 唯讀，不提供寫入 API。**migration 只建表；資料**來自 repo 內的 `db/catalog/*.json`，由冪等的 `oneshort seed-catalog`（upsert）寫入，部署流程每次執行。
- 公開 view：`maps_v`、`raid_targets_v`、`job_classes_v`。
- API：`GET /catalog/maps`、`GET /catalog/raid-targets`、`GET /catalog/job-classes`（公開，`Cache-Control: public, max-age=300`）。
- 職業 ID 與「職業 OR 條件」的比對邏輯放在 `internal/kernel/jobclass`，供 party 與 guild 共用。

catalog 對其他模組的公開介面（`internal/catalog` 根套件）：

| 方法 | 呼叫者 | 說明 |
|---|---|---|
| `FindRaidTarget(ctx, q, id)`、`FindRaidTargetByName(ctx, q, name)` | party、guild | 解析 BOSS／GROUP 目標（名稱回查規則同舊規格）；回傳 `(值, found, err)`，查不到時由呼叫方回自己的錯誤碼 |
| `FindMap(ctx, q, id)`、`FindMapByName(ctx, q, name)` | party、guide | 解析地圖；名稱重複時取 `sort_order` 最小的一筆 |
| `HasJobClass(ctx, q, id)` | identity、party、guild | 驗證職業 ID |

實作見 `internal/catalog/api.go`（這也是所有模組公開介面的參照範本）。

## 2. guide（攻略）

業務規則基準：`legacy-specs/data_flow.md` 第 6 節、`legacy-specs/features.md` 第 9 節。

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

- **封禁**：資料在 identity（`identity.bans`），moderation 透過 `identity.Bans` 介面操作；封禁生效時撤銷該帳號所有 session。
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

- `POST /api/v3/webhooks/telegram`：驗 `X-Telegram-Bot-Api-Secret-Token`（常數時間比較）→ 檢查允許的 chat ID → `telegram_updates` 去重 → 解析指令 → 以設定的系統管理員帳號呼叫 moderation 的用例 → 立即回 200，回覆訊息由背景 goroutine 送出（有逾時）。
- 指令表沿用舊 `admin.md`。Bot token 未設定時用 noop sender。
- 外部 HTTP 呼叫封裝在 `internal/moderation/telegram`（adapter），測試用 fake。

## 4. stats（統計）

- 在線人數：stats 實作 platform 定義的 `realtime.PresenceTracker`；gateway 在連線建立與每次 pong 時呼叫它，在 Redis ZSET 登記或續租租約（score = 到期時間）；在線數 = 未過期租約數（是連線數，不是不重複使用者數，沿用舊定義）。
- 請求計數與峰值：Redis 計數器（可遺失）。
- 每日快照：`stats.daily-snapshot` 工作在 `GAME_TIMEZONE` 的 00:00:30 寫入 `stats.daily_stats`（舊系統用程序本地時區，與預熱工作的時區不一致，這裡統一修正）。
- `stats.online-broadcast` 每 10 秒把在線數 PUBLISH 到 `broadcast`（不經 outbox）。
- API：`GET /stats/online`、`GET /stats/summary`。

## 5. ocr

- 介面 `Scanner`；目前只有 `UnavailableScanner`，所有解析請求回 503 `OCR_UNAVAILABLE`（沿用舊行為，不回假結果）。
- 上傳：PNG／JPEG／WEBP、5MB、magic bytes 驗證。
- 預簽上傳 URL：`platform/objectstore`（S3 相容，R2）；未設定儲存時回 503。
- API：`POST /ocr/screenshot-parses`、`POST /ocr/upload-urls`。
