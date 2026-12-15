---
description: 公會、成員職務、入會申請、公告、配對偏好與配對規則
covers:
  - internal/guild/
  - db/queries/guild/
  - db/migrations/20261214041112_guild_core.sql
  - db/migrations/guild_integration_test.go
  - db/migrations/20261214061821_guild_membership.sql
  - db/migrations/guild_membership_integration_test.go
  - db/migrations/20261214115144_guild_announcements.sql
  - db/migrations/20261214153000_guild_matching_setup.sql
  - db/migrations/guild_matching_setup_integration_test.go
  - internal/app/guild_announcement_integration_test.go
  - internal/app/guild_matching_setup_integration_test.go
  - internal/app/guild_membership_integration_test.go
  - internal/app/guild_membership_review_integration_test.go
  - internal/app/guild_membership_roles_integration_test.go
  - internal/app/guild_password_integration_test.go
  - internal/app/party_guild_lifecycle_integration_test.go
---

# 04 — 公會與配對（guild 模組）

業務規則基準：本文[附錄](#附錄公會業務規則)（只含業務邏輯）。本文定義新架構與刻意變更。

## 1. 模組結構與子領域

公會模組採 `internal/guild` 扁平主套件＋單一 `internal/guild/domain` 子套件（對齊 [framework/03](../framework/03-module-anatomy.md) 與 [ADR-DRAFT-14](../adr/ADR-DRAFT-14-flat-go-modules.md)）。三個子領域依職責對應到主套件與 `domain/` 內的檔案：

| 子領域 | 範圍 | 領域檔（`internal/guild/domain/`） | 用例／查詢／HTTP（`internal/guild/`） |
|---|---|---|---|
| membership | 公會、成員、職務（LEADER／OFFICER／MEMBER）、入會申請、轉讓會長、解散 | `guild.go`、`membership.go`、`policy.go`、`errors.go` | `create.go`、`update.go`、`disband.go`、`query.go`、`access.go`、`events.go`、`http.go`、`application.go`、`errors.go`、`membership.go`、`store.go`、`query_membership.go`、`http_membership.go` |
| content | 公告（公會聊天由 messaging 處理） | `announcement.go`、`policy.go`、`errors.go` | `announcement.go`、`http_announcement.go`、`events.go` |
| matching | 角色偏好、每週人工確認、BOSS 設定、配對演算法、配對紀錄（草案／生成） | `matching_setup.go`（5.4）、`planner.go`（5.5） | `matching_setup.go`、`http_matching_setup.go`（5.4）、配對與排程檔案（5.6） |

聚合與職務授權錯誤宣告在 `internal/guild/domain/errors.go`。用例協調錯誤（例如取得鎖後發現入會設定改變）宣告在 `internal/guild/errors.go`，同模組不重複宣告錯誤碼。

## 2. 資料表（schema `guild`）

> 公會、成員、入會申請和公告各有獨立資料表。`party.parties.guild_id` 外鍵使用 `ON DELETE RESTRICT`。配對資料表隨對應功能加入。

| 表 | 主要欄位 | 說明 |
|---|---|---|
| `guilds` | `id`, `name`, `description_html`, `icon_url`, `join_mode`（OPEN／PASSWORD／APPROVAL）, `password_hash`, `capacity`, `min_level`, `is_active`, `created_by`, `created_at`, `updated_at` | `name` 1–64 字元（trim 後不可空）；`description_html` 經 `platform/sanitize` 清洗（可見文字 ≤ 2000 字元、HTML ≤ 4000 字元，無可見文字正規化為 NULL）；`icon_url` 限 `https://` 開頭且 ≤ 512 字元（空白正規化為 NULL）；`capacity` NULL（無上限）或 1–500；`min_level` 0–200（只儲存顯示，不強制）；`created_by` → `identity.accounts(id)` `ON DELETE SET NULL`；已移除未使用的 `slug` 欄位 |
| `guild_members` | `guild_id`, `account_id`, `role`, `joined_at` | `PRIMARY KEY(guild_id, account_id)`；`UNIQUE(guild_id) WHERE role='LEADER'` 保證最多一位會長；「至少一位」由改變職務或移除成員的用例在 commit 前查詢確認（不用 trigger）；一個帳號可加入多個公會。成員以 `(guild_id, joined_at DESC, account_id DESC)` 分頁，個人公會以 `(account_id, joined_at DESC, guild_id DESC)` 分頁 |
| `guild_join_requests` | `id`, `guild_id`, `account_id`, `status`, `reason`, `created_at`, `decided_by`, `decided_at` | `PENDING`、`ACCEPTED`、`REJECTED`、`CANCELLED`。待審時 `(guild_id, account_id)` 唯一，列表索引為 `(guild_id, created_at DESC, id DESC)`。只有拒絕可附最多 500 字的理由。非待審必填結束時間，不得早於送出時間。審核帳號刪除後 `decided_by` 設為 NULL |
| `guild_announcements` | `id`, `guild_id`, `title`, `body_html`, `pinned`, `author_account_id`, `created_at`, `updated_at` | 依 `(guild_id, created_at DESC, id DESC)` 取最新 50 則後排序。保留舊公告，作者帳號刪除時 `author_account_id` 設為 NULL，`updated_at` 不得早於 `created_at` |
| `guild_member_preferences` | `guild_id`, `character_id`, `boss_ids uuid[]`（依偏好順序）, `time_slots bit(336)`, `auto_schedule`, `updated_at` | 每角色一筆；`boss_ids` 至少 1 個、`time_slots` 至少 1 個時段 |
| `guild_weekly_participations` | `guild_id`, `character_id`, `cycle_start`, `confirmed_at` | 每角色每週期的人工確認；`cycle_start` 限台灣時間週一 00:00:00 |
| `guild_boss_configs` | `guild_id`, `raid_target_id`, `max_members`, `min_level`, `job_slots jsonb`, `enabled`, `updated_at` | `max_members` 1–6、`min_level` 1–200、`job_slots` 為 JSON 陣列；`raid_target_id` → `catalog.raid_targets(id)` `ON DELETE RESTRICT` |
| `guild_match_runs` | `id`, `guild_id`, `cycle_start`, `mode`（MANUAL／SCHEDULED）, `status`（DRAFT／GENERATED／CANCELLED）, `plan jsonb`, `revision int`, `created_by`, `created_at`, `generated_at` | 同一公會同週期最多一個 DRAFT；草案版本使用整數 `revision` |
| `guild_match_run_parties` | `run_id`, `party_id` | 生成的隊伍 |

外鍵：`guild_members.account_id` → `identity.accounts`；偏好與確認的 `character_id` → `identity.characters`。偏好在離會後保留，但不在會員時不參與配對；確認隨會員資格刪除。

`guild.active_members_v` 提供 `guild_id, account_id, role`，只含有效公會且存在於 `identity.member_accounts_v` 的正式會員。入會申請的公會、申請帳號外鍵使用 `ON DELETE CASCADE`。公會解散時停用公會並結束待審申請，保留已處理紀錄。

## 3. 授權與鎖

- 公會寫入先在交易內重驗帳號及 session，再鎖公會列 `FOR UPDATE`。只讀職務時用 `FOR SHARE`，改職務或移除成員時對相關會員依帳號 ID 升序取 `FOR UPDATE`，由 domain policy 以最新職務授權。審核時以公會與申請 ID 同時限定待審列。
- 入會前預讀加入方式與密碼雜湊，在交易外預留限流額度並比對密碼。鎖定後重新確認申請人資格，加入方式或密碼雜湊已變更時回 `409 GUILD_JOIN_SETTINGS_CHANGED`，不加入也不送審。人數上限以鎖定後的設定為準。
- 日期與週期計算一律使用 `kernel/gamecalendar` 的 `Asia/Taipei` 遊戲時區。
- 公會列鎖序列化所有會員異動，與 [01 §6 鎖順序](01-system-architecture.md#6-全域鎖順序防死鎖的唯一規則) 一致：guilds → guild_members → parties。
- 會長離開時由最早加入的幹部接任，否則由最早加入的成員接任。交接、轉讓、職務調整和會長檢查都以 `identity.member_accounts_v` 的正式會員為準。最後一位正式會員離開時公會停用。
- 容量檢查、各列表與公會詳情的人數、成員和幹部名單只計正式會員。成員與待審名單在同一唯讀快照確認職務與讀取分頁。成員及我的公會依加入時間、待審依送出時間，皆由新到舊，同時以 ID 降序決定順序。

## 4. 與隊伍的互動（只透過 party 公開 API）

| 公會事件 | 呼叫 | 同一交易內 |
|---|---|---|
| 成員離開／被踢 | `party.EvictFromGuildParties(ctx, tx, guildID, accountID)`：從所有未關閉的公會隊伍移出（已確認 Q15，規則見 [03 §5](03-party.md#5-對其他模組的公開介面internalparty-根套件)） | 是 |
| 降職、轉讓或管理者離會 | `party.RevokeGuildManagement(ctx, tx, guildID, accountID)` 收回僅憑職務取得的隊伍狀態訂閱 | 是 |
| 公會解散或最後一人離會 | 先呼叫 `party.CloseGuildParties(ctx, tx, guildID)`，再停用公會與移除成員 | 是 |
| 配對草案確認、排程直接生成 | `party.CreateGuildParties(ctx, tx, guildID, plans)` | 是 |
| 配對時排除已指派的角色 | `party.ListGuildBossAssignments(ctx, q, guildID, cycle)` | 讀取 |
| 公會行事曆 | `party.ListAccountGuildSchedule(ctx, q, accountID, guildID, from, to)` | 讀取 |
| 公會隊伍列表 | 不在 guild：前端呼叫 `GET /api/v3/parties?guild_id=` | — |
| 隊伍寫入與隊聊發言 | `guild.LockMemberRole(ctx, tx, guildID, accountIDs...)` 取得最新公會職務 | 是 |

guild **不得**直接寫 `party` schema。

## 5. 配對

### 5.1 遊戲週期

- 由 `internal/kernel/gamecalendar`（遊戲時區 `Asia/Taipei`）統一計算：目標週期 = 下一個週一 00:00 起的一週（半開區間 `[Start, End)`，即使當天已為週一仍取下週一）；336 個半小時格，格 0 = 週一 00:00。
- `Cycle.DisplayEnd()` 回傳週日 23:59:59（UTC）；`EncodeBitString`／`DecodeBitString` 負責 336 時段與 `bit(336)` 字串的雙向轉換。
- 生成隊伍的 `scheduled_at = cycle_start + slot × 30 分鐘`，以 UTC 儲存。

### 5.2 演算法（`internal/guild/domain/planner.go`，純函式）

`BuildMatchPlan(MatchInput) (Plan, error)` 每次處理一個公會的一個目標週期。呼叫端提供現任會員名下的啟用角色、帳號、職業、等級、Discord 綁定狀態、已合併的角色偏好及目標週期確認，另傳入公會共用的 `RequireDiscord` 與同公會同週期已佔席的角色 ID。每個角色和 BOSS 各一筆。

- **本次設定**　`MatchBoss` 使用驗證並套用本次覆寫後的 BOSS 設定，`MinMembers` 為零代表未指定，預設等於人數上限。`MatchInput.BossIDs` 為空時納入所有啟用的 BOSS，有值時只做篩選，保留角色的原始志願順位。配對不修改傳入的設定或偏好。
- **組隊順序**　依時段由早到晚。每次分配前先檢查該時段各 BOSS 的可用候選，記錄哪些角色曾經人數足夠卻缺必要職業。能成團的 BOSS 依可用候選的最前志願順位、BOSS ID 升序處理。每組成一隊就移除本日已入選的帳號，再判斷下一隊。同一 BOSS 在同一時段可以組成多隊。
- **席位分配**　依各必要席位的合格帳號總數由少到多嘗試，同數時沿用職業範本順序。遇到職業重疊時回溯比較整隊排名。必要席位都有合格人選後，其餘帳號可補自由席，因此能成團的最大人數就是可用帳號數與人數上限的較小值，且不得低於最低成團人數。
- **輸出**　`Plan.Parties` 依成團順序列出 BOSS、時段、最低人數、最低等級、隊長與所有席位，空席以空 UUID 表示。`Skipped` 和 `Unmatched` 各按角色 ID 升序附上原因。每個角色只出現一次，分類及隊長規則見附錄 §6.1–6.3 及 [已確認決策 C103–C108](08-confirmed-decisions.md#1-已確認決策)。

5.5 用 `internal/guild/domain/testdata/matching/*.json` 驗證固定輸出。公會綁定要求的儲存、讀取、配對紀錄及建隊留在 5.6。

### 5.3 用例

| 用例 | 說明 |
|---|---|
| `RunMatch(guild, cycle, mode, params)` | 手動與排程共用。`dry_run` 只回傳試算；手動非試算 → 取代目前 DRAFT（舊草案 CANCELLED）；排程（`mode=SCHEDULED`）→ 直接呼叫生成，不經草案 |
| `GenerateRun(runID, revision, overrides)` | 無鎖讀草案，收集所有角色 ID → `identity.LockCharacters`（依 id 升序 `FOR SHARE`）→ 鎖公會 → 驗 `revision` → 重新驗證會員、角色、席位條件與已指派排除 → `party.CreateGuildParties` → run 改 GENERATED |
| `ListMatchCandidates(boss_id)` | 幹部查看成員角色設定；`boss_id` 選填，排除已離會或停用角色 |
| 偏好、確認、BOSS 設定的讀寫 | 規則同附錄與 C99–C102（偏好每角色一筆、`boss_ids` 與 `time_slots` 皆不可空、`auto_schedule` 與 `confirmed_this_week` 省略維持／新角預設 `auto_schedule=true`，明確 `null` 拒絕；`PUT /boss-configs` 整份取代，`GET /boss-configs` 開放成員讀取） |

人工覆寫規則（可改成員與隊長、不可改隊伍數量／順序／BOSS／時段／容量／最低人數／職業格形狀）沿用附錄。

### 5.4 每週排程（`guild.weekly-match`）

- cron：每週四 08:00（遊戲時區）。
- 用 `platform.job_runs` 的 `(job, scheduled_for)` 唯一鍵確保同一週期不會同時跑兩次。
- **補跑**：worker 啟動時若發現本週期尚未執行，且目前時間仍在目標週期開始之前，立即補跑。
- 已有該週期非試算的 DRAFT／GENERATED 時跳過；單一公會失敗記錄後繼續處理其他公會，整次記為 `PARTIAL`。
- **失敗重試**：`PARTIAL`／`FAILED` 依 [framework/06 §4.2](../framework/06-events-and-jobs.md#42-工作定義) 在週期開始前重試；因為已成功的公會會被「已有 GENERATED」跳過，重試只處理失敗的公會。週期開始後仍失敗的公會不再自動處理，由告警通知人工處理（幹部可手動配對）。

## 6. 行事曆與配對歷史

- `GET /guilds/{id}/me/calendar`：查詢範圍與內容同附錄；資料來源是 `party` 的公開方法（由消費端定義小介面，提供依帳號、公會、時間範圍的指派查詢）。
- `GET /guilds/{id}/match-runs?status=GENERATED` 回傳該公會已產生的配對紀錄。

## 7. 內容過濾

公會描述、公告本文與公會聊天（由 messaging 儲存於 `chat_messages.body_html`）是**富文字**：寫入時以同一份公會 HTML 白名單（bluemonday）清洗，清洗後沒有有效文字視為空值（規則同附錄）。標題、理由等純文字欄位原樣儲存（見 [ADR-07](../adr/ADR-DRAFT-07-read-time-join-and-raw-text.md)）。

公告列表與建立、編輯、刪除的路徑見 [API 全覽](07-api-surface.md)。公告回應包含 `id`、`guild_id`、`title`、`body_html`、`pinned`、`author_account_id`、`created_at`、`updated_at`。列表採 `{items, next_cursor: null}`。編輯時省略的欄位保持原值，拒絕空物件及明確的 null。編輯與刪除都用公會 ID 及公告 ID 鎖定目標，確認操作者的現任職務及作者身分。

## 8. 即時房間

- `guild:{id}`：有效會員；`guild:{id}:officers`：會長與幹部。
- 公告新增、修改（含置頂）和刪除分別透過 outbox 將 `guild.announcement.created`、`guild.announcement.updated`、`guild.announcement.deleted` 送至 `guild:{id}`。只帶 `guild_id`、`announcement_id` 供前端重讀列表，無個人通知。公會聊天只在同一房間發布 `chat.message_created`，見 [即時推播與聊天](05-realtime-notification-chat.md#4-聊天)。
- 離會、被踢、降職、轉讓或解散時，將 `subscription.revoked` 寫入 outbox 並於提交後直接發布。只撤銷失去資格的房間。仍在隊的卸任幹部保留隊伍狀態與隊聊訂閱，僅離隊但仍是幹部時保留隊伍狀態訂閱。

## 9. 對其他模組的公開介面（`internal/guild` 根套件）

`Rooms`、`Wire`、`GetMemberRole`、`LockMemberRole` 已提供。下表標記其他階段的方法隨各自的呼叫端建立。

| 方法 | 呼叫者 | 說明 |
|---|---|---|
| `Rooms()` | app、realtime | `guild:{id}` 與 `guild:{id}:officers` 的訂閱授權 |
| `Wire(parties, notifier)` | app | 接上隊伍的離會、撤銷及關團操作與 messaging 通知 |
| `GetMemberRole(ctx, q, guildID, accountID)` | messaging | 讀取歷史時查詢有效公會的現任職務，不上鎖。非成員、公會不存在或已停用時一律回 `GUILD_NOT_FOUND` |
| `LockMemberRole(ctx, tx, guildID, accountIDs...)` | party、messaging | 先對有效公會取 `FOR SHARE`，再依帳號 ID 升序共用鎖定成員，回傳帳號 ID 到職務字串的對照。未加入、訪客與停用公會不列入 |
| `ForceDisband(ctx, tx, guildID, adminAccountID)` | moderation（6.3） | 管理員強制解散：在 guild 內部完成停用、移除成員、`party.CloseGuildParties`、事件 |
| `ListForAdmin(ctx, q, filter)` | moderation（6.3） | 管理後台公會列表（含成員數） |

會員帳號合併時，identity 呼叫 guild 的合併檢查與搬移方法。阻擋條件沿用附錄。**會員資格搬到目標帳號**，兩邊在同一公會時保留較高的職務（會長 > 幹部 > 成員），來源若是會長而目標也在同公會，目標成為會長，會長唯一的約束不會被破壞；每週確認隨來源會員資格刪除（已確認 Q17，刻意變更 C39）。guild 另實作 `realtime.RoomAuthorizer`（`guild:` 前綴）。

---

## 附錄：公會業務規則

> 本附錄定義公會、成員與職務、加入方式、公告、聊天、Boss／時段偏好、自動配對與行事曆的業務規則；已確認的補充決策見 [design/08](08-confirmed-decisions.md)。

### 1. 公會與成員

- 會員資格屬於**帳號**，不是角色；帳號的啟用角色提供顯示名稱與配對候選。
- 一個帳號可以同時加入多個公會；同一公會不能重複加入。
- 公會名稱可以重複。
- 成員及申請人顯示名稱由啟用角色依主要角色優先、等級降序、建立時間升序、角色 ID 升序決定。沒有啟用角色時回傳 `null`。

#### 1.1 公會資料

名稱、描述（允許有限 HTML，見 §8）、圖示網址、加入方式、人數上限、等級門檻、建立者、是否仍存在、目前人數，以及幹部名單（會長＋幹部）。查詢者是成員時另附自己的職務。

修改公會資料時：

- 沒給的欄位維持原值；明確清空與沒給不同。
- 描述給 `null`、空字串、或清洗後沒有文字 → 清空。圖示給 `null` 或空白 → 清空。
- 人數上限給 `null` 或 `0` → 無上限；負數不合法；不能低於目前人數。
- 等級門檻給 `null` → 重設為 0（無門檻）。
- 離開「密碼」加入方式時清除密碼；改成「密碼」方式需提供非空密碼，已是密碼方式時不給密碼則沿用原密碼。
- 公會等級門檻只是顯示資訊，**加入時不檢查**角色等級；配對用的 Boss 等級門檻才是硬限制。

### 2. 職務與權限

| 職務 | 權限 |
|---|---|
| `LEADER` 會長 | 每個公會恰好一位。編輯公會、解散、轉讓會長、變更他人職務（幹部⇄成員，不能直接指定會長）、審核加入申請、管理公告與 Boss 設定、執行配對 |
| `OFFICER` 幹部 | 審核加入申請、發公告、編輯或刪除自己的公告、置頂或取消置頂任何公告、管理 Boss 設定、執行配對、查看成員的 Boss／時段設定；不能踢其他幹部或會長、不能變更職務、不能解散或編輯公會 |
| `MEMBER` 成員 | 查看成員列表、公告、聊天、自己的偏好與行事曆、公會隊伍列表 |

| 操作 | 需要 |
|---|---|
| 搜尋公會、查看公開資料與幹部名單 | 不需登入 |
| 建立公會、查看自己的公會、申請加入 | 登入 |
| 成員列表、公告、聊天、自己的偏好與行事曆、公會隊伍列表、配對紀錄、公會 BOSS 設定 | 目前成員 |
| 審核加入、發公告、置頂、更新 BOSS 設定、成員設定總覽、配對試算／草案／確認 | 會長或幹部 |
| 編輯公告標題或內文、刪除公告 | 發文的現任幹部本人，或會長。幹部修改他人公告時只能單獨更新 `pinned`，混送標題或內文會整筆拒絕 |
| 編輯公會、轉讓會長、變更職務、解散 | 會長 |
| 踢人 | 會長可踢幹部與成員；幹部只能踢成員；誰都不能踢會長或自己 |
| 離開 | 本人 |

- 權限一律以**當下**最新的職務判斷；例如被降職的會長不能再解散，正在被轉讓的目標不能被幹部踢。
- 用 A 公會的身分操作 B 公會的資源（公告、申請、配對等），一律當作找不到。非幹部操作不存在的公告時回「權限不足」，不能藉此探測公告是否存在。
- 降職或轉讓後立刻失去幹部訂閱及僅依職務取得的隊伍管理權。離會、被踢或解散後，同時失去該公會及其隊伍的檢視與訂閱資格。

### 3. 建立、加入、離開、解散

1. 建立公會時建立者成為會長。
2. 加入方式：
   - `OPEN`：直接加入。
   - `PASSWORD` 密碼正確且尚有名額才加入。公會密碼只計錯誤，額度獨立於隊伍，詳見 [限流類別](../framework/07-security.md) 的 `guild_password` 和 `guild_password_ip`。
   - `APPROVAL` 送出待審申請，重送沿用同一筆，不重複通知。會長或幹部可核准或拒絕，拒絕可附原文理由（最多 500 字）。改成公開或密碼加入後，既有待審申請仍可審核。本人直接加入成功或公會解散時才自動取消待審，不另寄審核通知。
3. 直接加入與審核通過時在公會列鎖內檢查人數上限。滿員回 `409 GUILD_FULL`，申請維持待審。已是成員回 `409 GUILD_ALREADY_MEMBER`。審核結果送申請人，個人通知遵循 `application_status` 偏好。
4. 離開或被踢：移除會員資格，並從公會隊伍移出（規則見 [隊伍業務規則](03-party.md#附錄隊伍業務規則) §9）。
5. 會長自行離開時依幹部優先、加入時間較早、帳號 ID 較小的順序選出接任者。最後一位成員離開則解散公會。
6. 會長可主動轉讓給另一位現任成員。原會長改為 `MEMBER`，再將目標升為 `LEADER`。轉讓時重新確認操作者仍是會長，同一位會長同時發起的轉讓只能成功一次。
7. 解散時先用 `GUILD_DISBANDED` 關閉所有未關閉隊伍，取消待審、停用公會並移除成員，在同一交易內登記受影響帳號的通知與撤銷事件。
8. 「我的公會」列出所有加入的公會。

- 離開後偏好設定可保留作為下次的預設值，但非現任成員不會被配對。
- 每週參與確認在離開時刪除，重新加入不會恢復。

### 4. 公會隊伍

- 公會隊伍的建立、申請、席位、權限規則見 [隊伍業務規則](03-party.md#附錄隊伍業務規則) §9。
- `GET /parties?guild_id=…` 限現任成員，不能併用 `mine=true`。預設列出 `RECRUITING` 與 `ACTIVE`，指定 `status=CLOSED` 才列歷史。卡片附席位條件、佔用狀態、備註、目標名稱與可用的隊長資料，不含完整名單。隱藏隊伍不列出，隊長、會長與幹部仍可依 ID 編輯。
- 關團後一律唯讀。詳情限關團時在隊的現任公會成員於 72 小時內查看。離會、被踢或解散後，個人的隊伍、詳情、申請與參與歷史都不再顯示該公會的紀錄。

### 5. Boss／時段偏好

- 以**角色**為單位設定（`PUT /guilds/{id}/me/preferences` 請求每筆對應一個角色）：角色（必須是自己的啟用中角色）、Boss 偏好順位（第一個是第一順位，只能選公會已啟用且目錄啟用的 Boss）、可參加時段、是否自動參加（`auto_schedule`）、本週期是否確認參加（`confirmed_this_week`）。
- 時段：以台灣時間週一 00:00 起算，每 30 分鐘一格，共 336 格（編號 0～335）；超出範圍不合法。
- 每個角色項目的 `boss_ids` 與 `time_slots` 皆至少需填 1 筆，不允許儲存缺 Boss 或缺時段的不完整設定（C99）。
- 同一角色重複出現時合併：Boss 順位保留第一次出現的順序去重，時段升序去重，最後一個明確給的 `auto_schedule` 與 `confirmed_this_week` 為準。
- `auto_schedule` 省略時，既有角色維持原值、新角色預設 `true`；`confirmed_this_week` 省略維持現狀；兩者明確傳 `null` 一律回 400（C100）。
- 儲存是「整份取代」：沒列在本次設定中的啟用角色，連同其本週期確認一起移除；送 `{"items": []}` 會清空本帳號在該公會所有啟用角色的偏好與本週期確認。
- 角色停用（軟刪除）後，`GET /me/preferences` 與幹部「成員設定總覽」皆隱藏該角色，編輯其他角色時仍保留停用角色的偏好資料列；重新啟用後恢復顯示（C99）。

#### 5.1 配對週期與每週確認

- 週期：台灣時間「下一個」週一 00:00 開始（今天就是週一也指下週一），到該週日 23:59:59 結束（內部以 `[cycle_start, cycle_start + 7d)` 半開區間計算，API 回傳 `cycle_start` 與對應週日 23:59:59 的 `cycle_end` UTC 時間，見 C102）。
- 欄位名稱雖然叫 `confirmed_this_week`，實際指的是**下一個配對週期**，不是瀏覽器所在的這一週；畫面應使用伺服器回傳的週期起訖時間。
- 確認值：`true` 確認、`false` 取消、不給則維持原狀。
- 換到新週期後，先前的確認自然失效（讀到 `false`）。
- 角色須有有效的 Boss 與時段設定，且開啟自動參加（未設定時預設開啟）或已確認本週期參加。關閉自動參加本身不代表確認。其他資格見附錄 §6.2。

### 6. Boss 配對

#### 6.1 Boss 設定（公會層級）

- `GET /guilds/{id}/boss-configs` 開放現任公會成員讀取（回傳公會已儲存的設定，供偏好頁顯示已啟用 Boss）；`PUT /guilds/{id}/boss-configs` 限會長與幹部，採整份取代（C101）。
- 每個 Boss（限目錄 `kind=BOSS` 且 `is_enabled=true`）：是否啟用、人數上限（1～6）、最低等級（1～200）、職業需求範本。
- 職業需求（`job_slots`）：一格可列 1～64 個存在且不重複的允許職業（符合其一即可）；`count` 為最少人數（≥ 1），`max_count` 為上限（介於 `count` 與人數上限之間，未給或 `null` 時等於 `count`）。各格 `count` 總和不可超過人數上限，允許各格 `max_count` 總和超過人數上限。不限職業的名額補滿剩餘人數。
- `max_count` 只限制該組指定職業席位，符合該職業的角色也可以補自由席。例如四人隊指定祭司最少一席、最多一席，其餘三席不限職業，兩名祭司與兩名其他職業仍可成團（C105）。
- 各組最低需求人數總和超過上限、目標重複或欄位超出範圍時整筆拒絕。

#### 6.2 候選資格

- 只考慮公會現任成員名下仍啟用的角色，參加意願依附錄 §5.1 判斷。
- 全公會的配對共用一個「必須綁定 Discord」設定，預設不要求。只有開啟時才排除未綁定帳號的角色。幹部的成員設定總覽仍顯示這些角色（C103）。
- 同公會、同週期「招募中或已滿員」的預約 Boss 隊伍只排除已佔席的角色。該帳號的其他角色仍可參加當天的配對。已關閉的隊伍不排除任何角色（C104）。

#### 6.3 自動配對規則

- **同帳號每天最多一隊，僅計本次配對**（C104）。同一角色每週期最多一隊。以台灣時間計算，同帳號同一天最多分到一隊，同隊最多一個角色，不同天可用不同角色。例如角色 A 已在週一的既有隊伍，另一次配對仍能將同帳號的角色 B 排在週一，但該次不能再把角色 C 也排在週一。
- **優先滿團**（C106）。依時段由早到晚嘗試，確保每隊滿足所有指定職業的最低需求。例如 Boss 甲上限四人、最低三人，已有三人把甲列為第一志願且符合職業需求。若第四人把甲列為第二志願且符合條件，就直接補滿第四席，即使尚未嘗試他的第一志願。無法滿團時才逐步減少人數，不能少於最低成團人數。
- **入選與隊長採相同排序**（C107）。在符合席位條件的前提下，優先選擇把該 Boss 排在較前面志願的角色。同順位先選等級較高者，等級相同再選角色 ID 較小者。入選成員中排名第一的角色擔任隊長。

**每個角色只列一次**（C108）。即使選了多個 Boss 或時段，配對結束後也只回報一個結果。

| 結果 | 判定方式 |
|---|---|
| 已配對（`Parties`） | 列入成功組成的隊伍。 |
| 跳過（`Skipped`） | 不符合參與資格，例如已佔席、未符合公會要求的 Discord 綁定條件、關閉自動參加且未確認本週期，或篩選及等級檢查後沒有可參加的 Boss。列出跳過原因。 |
| 未配對（`Unmatched`） | 符合參與資格但未成團。只要有一個可參加的 Boss 與時段湊足最低成團人數所需的不同帳號，卻無法滿足必要職業，就列「職業需求無法滿足」。其餘列「候選不足」。 |

#### 6.4 幹部手動配對

- 可選擇本次要納入的 Boss（只是篩選，不改變玩家的偏好順位），可在本次覆寫最低成團人數（未給時等於人數上限）、最低等級、職業範本；覆寫不改動已儲存的 Boss 設定。
- **試算**：只回傳結果，不產生任何資料。
- **產生草案**：有隊伍時取代目前草案（舊草案取消）；結果是空的就取消目前草案。
- **確認草案**：必須帶上草案版本，草案已被別人改過就拒絕。可以修改每隊的成員與隊長，但不能改隊伍數量與順序、Boss、時段、開始時間、人數上限、最低人數、職業需求形狀，也不能降低最低人數。
  - 成員資料一律以目前名冊重新查詢，不採用前端送來的名稱、職業、等級。
  - 隊長必須是該隊成員；等級與席位條件必須符合；同一隊不能重複同一角色。
  - 刻意允許（與自動配對不同）：同帳號多角色同隊、同帳號同日多隊、同角色在送出的計畫中出現在不同隊。
  - 確認時再次排除已在其他有效公會 Boss 隊伍的角色；排除後人數或職業不足的隊伍移除；全部移除則草案取消，否則完成。
- 同一週期可以為還沒被分配的角色再產生新草案；已有產生過的隊伍不代表整個週期鎖住。
- 偏好修改不會自動重算草案，也不會撤銷已產生的隊伍。

#### 6.5 每週自動執行

- 每週四 08:00（台灣時間）自動執行，沒有幹部確認步驟，直接產生隊伍。
- 該公會該週期已有草案或已產生的配對時跳過（重複執行不會重複產生）。
- 單一公會失敗不影響其他公會。
- 錯過排程時的補跑依 C15，補跑與失敗重試的期限及條件見本文 §5.4。

#### 6.6 產生的隊伍

- `BOSS` 類型、公會限定、標記為配對產生；依一般規則設定初始狀態，滿員即 `ACTIVE`（C41）。
- 開始時間 = 週期開始 + 時段 × 30 分鐘；有效期限 = 開始時間 + 2 小時。
- 已分配的成員佔席，其餘為空席。不設密碼、免審核。配對建隊沿用公會共用的 Discord 要求，預設允許未綁定者參加（`allow_unlinked=true`），只有公會要求綁定時才設為 `false`（C103）。
- 通知公會（新隊伍）與每位被分配的成員。

#### 6.7 配對紀錄

- 公會成員可以查看配對紀錄；雖然舊路徑帶 `/me/`，回傳的是**整個公會**已產生的配對，不是只有自己的。

### 7. 公會行事曆

- 列出目前帳號所有啟用角色，在「招募中或已滿員」的預約 Boss 公會隊伍中已分配的場次：開始時間、目標名稱、角色名稱、角色代碼、隊伍。
- 範圍：從今天台灣時間 00:00 起至少 7 天；若下一個配對週期尚未結束則延伸到週期結束。

### 8. 公告與聊天

- 公告標題為非空白純文字，原樣儲存，最多 128 字。內文須有可見文字，清洗後的可見文字最多 10000 字、HTML 全長最多 20000 字。
- 先依建立時間由新到舊取 50 則，同時間以 ID 降冪決定先後。只在這 50 則中將置頂公告排在前面，各組沿用原本順序。置頂數量不限，編輯和置頂不會改變建立順序。新增時保留舊公告，手動刪除後下一則會遞補。
- 公會描述、公告內文、聊天內容都經 HTML 清洗。清洗後沒有文字時，描述清空，公告與聊天拒絕寫入。
- 新增或修改公告以及公會聊天發言時，JSON 解碼後的 `body_html` 原文含零字元（U+0000）就拒絕整筆請求，不寫入也不推播。公告回 HTTP 400 `GUILD_INVALID`，聊天回 `REQUEST_VALIDATION_FAILED`。公會描述仍由清洗器移除零字元。
- 公會聊天限現任成員讀取，發言須有目前角色。可讀取加入前的訊息，限最近 30 天內的最新 100 則，預設每頁 20 則。游標往前翻，每頁由舊到新。
- 聊天長度以清洗後**看得到的文字**計 10000 字，另限清洗後 HTML 全長 20000 字（已確認 Q19，C33）。

### 9. 錯誤情境

| 情境 |
|---|
| 公會、目標成員、加入申請、公告不存在；目前週期沒有配對草案 |
| 已是該公會成員 |
| 公會人數已滿 |
| 該週期已有配對紀錄 |
| 草案已被其他操作變更（需重新讀取） |
| 密碼方式加入或設定未給密碼；加入密碼錯誤 |
| 權限不足（職務不夠、對自己踢人／轉讓／改職務等） |
| 時段超出範圍；偏好填入非本人角色 |
| 職業範本不合法；手動草案未通過驗證 |
| 公告標題或內文為空；聊天內容為空或過長 |
| 人數上限為負數或低於目前人數 |

> HTTP 狀態碼與錯誤代碼屬於 API 契約，依 design/08 C2 定義，不列於此。
