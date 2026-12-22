---
description: 公會、成員職務、入會申請、公告、配對偏好與配對規則
covers:
  - internal/guild/
  - db/queries/guild/
  - db/migrations/20261215133656_admin_lists_and_ban_reason.sql
  - internal/app/admin_guilds_integration_test.go
  - db/migrations/20261214041112_guild_core.sql
  - db/migrations/guild_integration_test.go
  - db/migrations/20261214061821_guild_membership.sql
  - db/migrations/guild_membership_integration_test.go
  - db/migrations/20261214115144_guild_announcements.sql
  - db/migrations/20261214153000_guild_matching_setup.sql
  - db/migrations/guild_matching_setup_integration_test.go
  - db/migrations/20261215072858_guild_match_runs.sql
  - db/migrations/20261220130000_history_retention_indexes.sql
  - db/migrations/guild_match_runs_integration_test.go
  - internal/app/guild_announcement_integration_test.go
  - internal/app/guild_matching_setup_integration_test.go
  - internal/app/guild_match_runs_integration_test.go
  - internal/app/guild_match_catalog_integration_test.go
  - internal/app/guild_match_replay_integration_test.go
  - internal/app/guild_matching_jobs_integration_test.go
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
| matching | 角色偏好、每週人工確認、BOSS 設定、配對、草案與生成 | `matching_setup.go`、`planner.go`、`match_options.go`、`confirm.go`、`match_run.go` | `matching_setup.go`、`matching.go`、`match_roster.go`、`match_generation.go`、`match_query.go`、`jobs.go`、`http_matching*.go` |

聚合與職務授權錯誤宣告在 `internal/guild/domain/errors.go`。用例協調錯誤（例如取得鎖後發現入會設定改變）宣告在 `internal/guild/errors.go`，同模組不重複宣告錯誤碼。

## 2. 資料表（schema `guild`）

> `party.parties.guild_id` 參照公會。配對隊伍的 `(guild_id, generated_by_match_run_id)` 參照同公會的 `guild_match_runs(guild_id, id)`，兩者皆使用 `ON DELETE RESTRICT`。

| 表 | 主要欄位 | 說明 |
|---|---|---|
| `guilds` | `id`, `name`, `description_html`, `icon_url`, `join_mode`（OPEN／PASSWORD／APPROVAL）, `password_hash`, `capacity`, `min_level`, `require_discord`, `is_active`, `created_by`, `created_at`, `updated_at` | `name` 1–64 字元（trim 後不可空）；`description_html` 經 `platform/sanitize` 清洗（可見文字 ≤ 2000 字元、HTML ≤ 4000 字元，無可見文字正規化為 NULL）；`icon_url` 僅保留舊資料供降版，部分查詢仍讀取舊欄位，新版不再寫入、回傳或以此讀取圖示；`capacity` NULL（無上限）或 1–500；`min_level` 0–200（只儲存顯示，不強制）；`require_discord` 是配對共用的綁定要求，預設 `false`。`created_by` → `identity.accounts(id)` `ON DELETE SET NULL` |
| `guild_icons` | `guild_id`, `content_type`, `data`, `version` | 每個公會至多一張，主鍵兼外鍵，刪除公會時一併刪除。圖檔限 PNG、JPEG、GIF、WebP，1–524,288 位元組，版本由資料庫依檔案內容產生 SHA-256 十六進位字串 |
| `guild_members` | `guild_id`, `account_id`, `role`, `joined_at` | `PRIMARY KEY(guild_id, account_id)`；`UNIQUE(guild_id) WHERE role='LEADER'` 保證最多一位會長；「至少一位」由改變職務或移除成員的用例在 commit 前查詢確認（不用 trigger）；一個帳號可加入多個公會。成員以 `(guild_id, joined_at DESC, account_id DESC)` 分頁，個人公會以 `(account_id, joined_at DESC, guild_id DESC)` 分頁 |
| `guild_join_requests` | `id`, `guild_id`, `account_id`, `status`, `reason`, `created_at`, `decided_by`, `decided_at` | `PENDING`、`ACCEPTED`、`REJECTED`、`CANCELLED`。待審時 `(guild_id, account_id)` 唯一，列表索引為 `(guild_id, created_at DESC, id DESC)`。只有拒絕可附最多 500 字的理由。非待審必填結束時間，不得早於送出時間。審核帳號刪除後 `decided_by` 設為 NULL |
| `guild_announcements` | `id`, `guild_id`, `title`, `body_html`, `pinned`, `author_account_id`, `created_at`, `updated_at` | 依 `(guild_id, created_at DESC, id DESC)` 取最新 50 則後排序。保留舊公告，作者帳號刪除時 `author_account_id` 設為 NULL，`updated_at` 不得早於 `created_at` |
| `guild_member_preferences` | `guild_id`, `character_id`, `boss_ids uuid[]`（依偏好順序）, `time_slots bit(336)`, `auto_schedule`, `updated_at` | 每角色一筆；`boss_ids` 至少 1 個、`time_slots` 至少 1 個時段 |
| `guild_weekly_participations` | `guild_id`, `character_id`, `cycle_start`, `confirmed_at` | 每角色每週期的人工確認；`cycle_start` 限台灣時間週一 00:00:00 |
| `guild_boss_configs` | `guild_id`, `raid_target_id`, `max_members`, `min_level`, `job_slots jsonb`, `enabled`, `updated_at` | `max_members` 1–6、`min_level` 1–200、`job_slots` 為 JSON 陣列；`raid_target_id` → `catalog.raid_targets(id)` `ON DELETE RESTRICT` |
| `guild_match_runs` | `id`, `guild_id`, `cycle_start`, `mode`（MANUAL／SCHEDULED）, `status`（DRAFT／GENERATED／CANCELLED）, `plan jsonb`, `revision int`, `created_by`, `created_at`, `generated_at` | 週期從台灣時間週一零時開始。兩個部分唯一索引分別限制同公會同週期最多一份草案、一次排程結果。版本從 1 起算，只有已生成紀錄有 `generated_at`。生成歷史依 `(guild_id, generated_at DESC, id DESC)` 分頁，已生成的批次在沒有任何隊伍指向時刪除（最後一支隊伍關團滿 7 天後）；草案與取消紀錄在所屬週期結束滿 7 天後刪除，依 `cycle_start` 的部分索引 `guild_match_runs_retention_idx`，由 `guild.match-run-retention` 每日清理（C174） |
| `guild_match_run_parties` | `run_id`, `party_index`, `party_id` | 主鍵 `(run_id, party_index)`，索引從 0 起，按最後生成順序對應隊伍。`run_id` 參照配對紀錄，`party_id` 唯一。`(party_id, run_id)` 參照 `party.parties(id, generated_by_match_run_id)`，禁止連到手動隊或其他批次，也禁止刪除被參照的隊伍（[ADR-DRAFT-25](../adr/ADR-DRAFT-25-match-run-foreign-keys.md)）。隊伍整隊刪除前，由 `RemoveMatchRunPartyLinks` 先刪對照（C174） |

配對計畫只存角色 ID、席位條件與場次資料，不複製角色檔案。`plan.parties` 是陣列，只有取消紀錄可為空陣列。手動草案另存試算的未入選原因，生成時只留下最終隊伍。`created_by` 參照操作者帳號，帳號刪除後設為 NULL。排程沒有操作者也不產生草案。

外鍵：`guild_members.account_id` → `identity.accounts`；偏好與確認的 `character_id` → `identity.characters`。偏好在離會後保留，但不在會員時不參與配對；確認隨會員資格刪除。

`guild.active_members_v` 提供 `guild_id, account_id, role`，只含有效公會且存在於 `identity.member_accounts_v` 的正式會員。入會申請的公會、申請帳號外鍵使用 `ON DELETE CASCADE`。公會解散時停用公會並結束待審申請，保留已處理紀錄。

## 3. 授權與鎖

- 公會寫入先在交易內重驗帳號及 session，再鎖公會列 `FOR UPDATE`。只讀職務時用 `FOR SHARE`，改職務或移除成員時對相關會員依帳號 ID 升序取 `FOR UPDATE`，由 domain policy 以最新職務授權。
- 審核先按公會與申請 ID 預讀待審申請人，連同操作者依 ID 鎖帳號。鎖住公會並確認幹部權限後再鎖待審申請。若已結案或申請人與預讀不一致，回 404 `GUILD_JOIN_REQUEST_NOT_FOUND`，重新取得申請後才能審核。
- 入會前預讀加入方式與密碼雜湊，在交易外預留限流額度並比對密碼。鎖定後重新確認申請人資格，加入方式或密碼雜湊已變更時回 `409 GUILD_JOIN_SETTINGS_CHANGED`，不加入也不送審。人數上限以鎖定後的設定為準。
- 日期與週期計算一律使用 `kernel/gamecalendar` 的 `Asia/Taipei` 遊戲時區。
- 公會列鎖序列化所有會員異動，與 [01 §6 鎖順序](01-system-architecture.md#6-全域鎖順序防死鎖的唯一規則) 一致：guilds → guild_members → parties。
- 確認草案和排程建隊須先預讀角色歸屬，依序鎖帳號、角色、公會、成員，手動確認再鎖定同一公會下的指定草案。帳號與角色各自依 ID 升序上鎖。預讀只用來找鎖定對象，授權、角色歸屬與資格都依交易內鎖定後的資料判斷。
- 會長離開時由最早加入的幹部接任，否則由最早加入的成員接任。交接、轉讓、職務調整和會長檢查都以 `identity.member_accounts_v` 的正式會員為準。最後一位正式會員離開時公會停用。
- 容量檢查、各列表與公會詳情的人數、成員和幹部名單只計正式會員。成員與待審名單在同一唯讀快照確認職務與讀取分頁。成員及我的公會依加入時間、待審依送出時間，皆由新到舊，同時以 ID 降序決定順序。

## 4. 與隊伍的互動（只透過 party 公開 API）

| 公會事件 | 呼叫 | 同一交易內 |
|---|---|---|
| 成員離開／被踢 | `party.EvictFromGuildParties(ctx, tx, guildID, accountID)`：從所有未關閉的公會隊伍移出（已確認 Q15，規則見 [03 §5](03-party.md#5-對其他模組的公開介面internalparty-根套件)） | 是 |
| 降職、轉讓或管理者離會 | `party.RevokeGuildManagement(ctx, tx, guildIDs, accountID)` 收回僅憑職務取得的隊伍狀態訂閱 | 是 |
| 公會解散或最後一人離會 | 先呼叫 `party.CloseGuildParties(ctx, tx, guildID)`，再停用公會與移除成員 | 是 |
| 配對草案確認、排程直接生成 | `party.CreateGuildParties(ctx, tx, guildID, generatedAt, plans)` 按計畫順序回傳隊伍 ID | 是 |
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
- 每週確認和排程固定以「下週」為目標。手動配對和讀取草案預設 `cycle=NEXT`，也可指定 `CURRENT` 補配本週。以 `Cycle.FirstFutureSlot(now)` 排除開始時間小於或等於現在的場次（C112）。

### 5.2 演算法（`internal/guild/domain/planner.go`，純函式）

`BuildMatchPlan(MatchInput) (Plan, error)` 每次處理一個公會的一個目標週期。呼叫端提供現任會員名下的啟用角色、帳號、職業、等級、Discord 綁定狀態、已合併的角色偏好及目標週期確認，另傳入公會共用的 `RequireDiscord` 與同公會同週期已佔席的角色 ID。每個角色和 BOSS 各一筆。

- **本次設定**　`MatchBoss` 使用驗證並套用本次覆寫後的 BOSS 設定，`MinMembers` 為零代表未指定，預設等於人數上限。`MatchInput.BossIDs` 為空時納入所有啟用的 BOSS，有值時只做篩選，保留角色的原始志願順位。配對不修改傳入的設定或偏好。
- **組隊順序**　依時段由早到晚。每次分配前先檢查該時段各 BOSS 的可用候選，記錄哪些角色曾經人數足夠卻缺必要職業。能成團的 BOSS 依可用候選的最前志願順位、BOSS ID 升序處理。每組成一隊就移除本日已入選的帳號，再判斷下一隊。同一 BOSS 在同一時段可以組成多隊。
- **席位分配**　依各必要席位的合格帳號總數由少到多嘗試，同數時沿用職業範本順序。遇到職業重疊時回溯比較整隊排名。必要席位都有合格人選後，其餘帳號可補自由席，因此能成團的最大人數就是可用帳號數與人數上限的較小值，且不得低於最低成團人數。
- **輸出**　`Plan.Parties` 依成團順序列出 BOSS、時段、最低人數、最低等級、隊長與所有席位，空席以空 UUID 表示。`Skipped` 和 `Unmatched` 各按角色 ID 升序附上原因。每個角色只出現一次，分類及隊長規則見附錄 §6.1–6.3 及 [已確認決策 C103–C108](08-confirmed-decisions.md#1-已確認決策)。

`internal/guild/domain/testdata/matching/*.json` 驗證固定輸出。試算、建立草案與每週排程共用同一套演算法。

### 5.3 用例

| 用例 | 說明 |
|---|---|
| `RunMatch` | `dry_run=true` 使用唯讀快照試算。`false` 在同一交易取消同週期舊草案，有隊伍才另建新草案。試算或沒有新草案時 `id=null` |
| `GetCurrentDraft` | 會長與幹部按週期取回 `DRAFT`，保留隊伍的原始索引與未入選原因 |
| `GenerateRun` | 依 §3 取得鎖並重驗職務、草案狀態、版本及週期。依附錄 §6.4 核對名單，更新草案狀態與版本。若有隊伍，在同一交易透過 `party.CreateGuildParties` 建隊，寫入隊伍對照與 outbox。任一步失敗都回滾 |
| `runScheduledMatch` | 每個公會一個交易，依 §5.4 直接生成或記錄已處理。建隊與通知和手動確認共用 |
| `ListMatchCandidates(boss_id)` | 幹部查看成員角色設定；`boss_id` 選填，排除已離會或停用角色 |
| 偏好、確認、BOSS 設定的讀寫 | 規則同附錄與 C99–C102（偏好每角色一筆、`boss_ids` 與 `time_slots` 皆不可空、`auto_schedule` 與 `confirmed_this_week` 省略維持／新角預設 `auto_schedule=true`，明確 `null` 拒絕；偏好請求在合併重複項目前，`items` 最多 100 筆，每筆 `boss_ids` 最多 64 個、`time_slots` 最多 336 個，超過回 400 `REQUEST_VALIDATION_FAILED`；`PUT /boss-configs` 整份取代，`GET /boss-configs` 開放成員讀取） |

試算與草案回應依週期列出 `parties`、`skipped`、`unmatched`。每隊附 BOSS、時段、開始時間、人數下限、等級門檻、隊長與有序席位，空席的 `character_id` 為 `null`。有儲存紀錄時附 `id`、`status` 和 `revision`，確認成功後各隊附 `party_id`。確認時只可按附錄 §6.4 覆寫成員與隊長。

確認時，同一個查詢讀取目標名稱、種類與啟用狀態。重查佔席後才判斷週期是否結束、哪些場次尚未開打。配對紀錄與建隊共用這個時間，若主機時鐘落後，最早採用草案建立時間。排程也必須在產生批次前再次檢查補跑期限。

儲存 BOSS 設定、草案與確認建隊的請求若帶冪等鍵，重送時須仍是現任會長或幹部才能取得先前回應。降職回 403，離會回 404，均不重做寫入（[ADR-DRAFT-24](../adr/ADR-DRAFT-24-idempotent-replay-authorization.md)）。

試算與草案的 `boss_ids`、兩種 `overrides` 及 BOSS 設定的 `items` 逐筆驗證，第一筆格式錯誤就整批拒絕。回應沿用 `400 REQUEST_VALIDATION_FAILED`，欄位路徑包含該筆索引。每隊最多 6 席、6 組職業需求，每組最多 64 個職業，驗證時先檢查長度。總批次沿用 HTTP 請求大小限制。

### 5.4 每週排程（`guild.weekly-match`）

- cron：每週四 08:00（遊戲時區）。
- 用 `platform.job_runs` 的 `(job, scheduled_for)` 唯一鍵確保同一週期不會同時跑兩次。
- **補跑**：worker 啟動時若發現本週期尚未執行，且目前時間仍在目標週期開始之前，立即補跑。
- 依公會 ID 分批取原排程時刻已建立且仍有效的公會，每批 100 筆。鎖定後再查該週期。有 `DRAFT` 或 `GENERATED` 時跳過。跳過或零隊時寫入 `SCHEDULED / CANCELLED` 作為處理完成的紀錄，不取消手動草案、不通知也不列入生成歷史（C113）。
- 先預讀有偏好的成員角色並依序鎖定，再鎖公會。預讀之後才送出偏好或加入公會的角色不在鎖定名冊內，視為晚於這次快照，不參與本次配對，也不讓該公會失敗。
- 公會忙碌或執行失敗時保留重試資格，繼續處理下一個公會。部分失敗記為 `PARTIAL`，全部失敗記為 `FAILED`。依 [framework/06 §4.2](../framework/06-events-and-jobs.md#42-工作定義) 在目標週期開始前重試，排除已有 `SCHEDULED` 紀錄的公會。逾期由幹部手動補配本週未開始的場次。

## 6. 行事曆與配對歷史

- `GET /guilds/{id}/me/calendar`：查詢範圍與內容同附錄；資料來源是 `party` 的公開方法（由消費端定義小介面，提供依帳號、公會、時間範圍的指派查詢）。
- `GET /guilds/{id}/match-runs` 僅列該公會仍存在的 `GENERATED` 紀錄，可省略 `status`。依生成時間與批次 ID 由新到舊分頁，使用 `cursor` 與 `limit`。兩種查詢都在同一唯讀快照確認現任成員資格與取得資料。

## 7. 內容過濾

公會描述、公告本文與公會聊天（由 messaging 儲存於 `chat_messages.body_html`）是**富文字**：寫入時以同一份公會 HTML 白名單（bluemonday）清洗，清洗後沒有有效文字視為空值（規則同附錄）。公會簡介與公告本文的原文分別不得超過 4000、20000 字，超過時在清洗、雜湊密碼與讀取圖示之前回 400 `REQUEST_VALIDATION_FAILED`；清洗後的 HTML 與可見文字另依附錄的上限檢查。標題、理由等純文字欄位原樣儲存（見 [ADR-07](../adr/ADR-DRAFT-07-read-time-join-and-raw-text.md)）。

公告列表與建立、編輯、刪除的路徑見 [API 全覽](07-api-surface.md)。公告回應包含 `id`、`guild_id`、`title`、`body_html`、`pinned`、`author_account_id`、`created_at`、`updated_at`。列表採 `{items, next_cursor: null}`。編輯時省略的欄位保持原值，拒絕空物件及明確的 null。編輯與刪除都用公會 ID 及公告 ID 鎖定目標，確認操作者的現任職務及作者身分。建立與編輯公告的請求若帶冪等鍵，重送時須仍是該公會的有效會員才能取得先前回應，與讀取公告列表的資格相同：降職後仍可取得，離會回 404，均不重做寫入。

## 8. 即時房間

- `guild:{id}`：有效會員；`guild:{id}:officers`：會長與幹部。
- 公告新增、修改（含置頂）和刪除分別透過 outbox 將 `guild.announcement.created`、`guild.announcement.updated`、`guild.announcement.deleted` 送至 `guild:{id}`。只帶 `guild_id`、`announcement_id` 供前端重讀列表，無個人通知。公會聊天只在同一房間發布 `chat.message_created`，見 [即時推播與聊天](05-realtime-notification-chat.md#4-聊天)。
- 生成隊伍時，公會房間收到一則 `guild.match.completed` 和每隊一則 `parties.changed`。被分配的帳號各自透過 `account:{id}` 收到 `guild.match.assigned`。事件內容見 [即時推播與聊天](05-realtime-notification-chat.md)。
- 離會、被踢、降職、轉讓或解散時，將 `subscription.revoked` 寫入 outbox 並於提交後直接發布。只撤銷失去資格的房間。仍在隊的卸任幹部保留隊伍狀態與隊聊訂閱，僅離隊但仍是幹部時保留隊伍狀態訂閱。

## 9. 對其他模組的公開介面（`internal/guild` 根套件）

`Rooms`、`Wire`、`GetMemberRole`、`LockMemberRole` 已提供。下表標記其他階段的方法隨各自的呼叫端建立。

| 方法 | 呼叫者 | 說明 |
|---|---|---|
| `Rooms()` | app、realtime | `guild:{id}` 與 `guild:{id}:officers` 的訂閱授權 |
| `Wire(parties, notifier)` | app | 接上隊伍的離會、撤銷、關團、配對建隊與查詢操作，以及 messaging 通知 |
| `Jobs()` | app | 提供 `guild.weekly-match` 排程與補跑條件，以及每日 05:00 的 `guild.match-run-retention` |
| `RemoveMatchRunPartyLinks(ctx, tx, partyIDs)` | party | 在隊伍整隊刪除的交易內先刪配對對照，呼叫端已鎖住這些隊伍，本方法不另開交易（C174） |
| `PrepareDemoGuild(clk)`、`(*DemoGuild).SeedDemoGuild(ctx, tx, owners)` | app、identity | 依示範角色對應帳號，在同一交易首次建立示範公會與職務。`ADMIN01` 為會長、`DEMO01` 為成員，重跑保留後續異動（C115） |
| `GetMemberRole(ctx, q, guildID, accountID)` | messaging | 讀取歷史時查詢有效公會的現任職務，不上鎖。非成員、公會不存在或已停用時一律回 `GUILD_NOT_FOUND` |
| `LockMemberRole(ctx, tx, guildID, accountIDs...)` | party、messaging | 先對有效公會取 `FOR SHARE`，再依帳號 ID 升序共用鎖定成員，回傳帳號 ID 到職務字串的對照。未加入、訪客與停用公會不列入 |
| `ForceDisband(ctx, tx, guildID, adminAccountID)` | moderation | 由同一交易中已重驗的全站管理員呼叫，沿用會長解散的停用、取消申請、移除成員、清除每週確認、關團及通知流程。查無或已停用視為成功 |
| `ListForAdmin(ctx, q, filter, req)` | moderation | 與管理員授權共用快照，依名稱片段和啟用狀態篩選，`guilds_admin_list_idx` 支援全公會建立時間及 ID 倒序分頁。已解散者成員數為 0，`disbanded_at` 取停用時的 `updated_at` |
| `MaxNameLen` | moderation（測試） | 公會名稱與名稱搜尋字串的字數上限，管理端公會搜尋的契約上限以它核對 |

guild 另實作 `realtime.RoomAuthorizer`（`guild:` 前綴）。

---

## 附錄：公會業務規則

> 本附錄定義公會、成員與職務、加入方式、公告、聊天、Boss／時段偏好、自動配對與行事曆的業務規則；已確認的補充決策見 [design/08](08-confirmed-decisions.md)。

### 1. 公會與成員

- 會員資格屬於**帳號**，不是角色；帳號的啟用角色提供顯示名稱與配對候選。
- 一個帳號可以同時加入多個公會；同一公會不能重複加入。
- 公會名稱可以重複。
- 成員及申請人顯示名稱由啟用角色依主要角色優先、等級降序、建立時間升序、角色 ID 升序決定。同時附上該角色的 `player_code`。沒有啟用角色時兩者皆為 `null`。

#### 1.1 公會資料

名稱、描述（允許有限 HTML，見 §8）、圖示版本、加入方式、人數上限、等級門檻、建立者、是否仍存在、目前人數，以及幹部名單（會長＋幹部）。查詢者是成員時另附自己的職務。

修改公會資料時：

- 沒給的欄位維持原值；明確清空與沒給不同。
- 描述給 `null`、空字串或清洗後沒有文字即清空。建立或編輯時可用 `icon_base64` 上傳本機圖檔，省略保留，`null` 清除。列表與詳情的 `icon_version` 為 `null` 時，前端直接顯示內建圖示，有值才請求公開的 `GET /guilds/{guildId}/icon?v=<icon_version>`，404 則退回內建圖示（C175、[ADR-DRAFT-41](../adr/ADR-DRAFT-41-uploaded-icons.md)）。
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
   - `APPROVAL` 送出待審申請，重送沿用同一筆，不重複通知。會長或幹部可核准或拒絕，拒絕可附原文理由（最多 500 字）。改成公開或密碼加入後，既有待審申請仍可審核。本人直接加入成功或公會解散時自動取消待審。
3. 直接加入與審核通過時在公會列鎖內檢查人數上限。滿員回 `409 GUILD_FULL`，申請維持待審。已是成員回 `409 GUILD_ALREADY_MEMBER`。審核結果送申請人，即使曾關閉 `application_status` 也會收到站內通知（C160）。
4. 離開或被踢：移除會員資格，並從公會隊伍移出（規則見 [隊伍業務規則](03-party.md#附錄隊伍業務規則) §9）。
5. 會長自行離開時依幹部優先、加入時間較早、帳號 ID 較小的順序選出接任者。最後一位成員離開則解散公會。
6. 會長可主動轉讓給另一位現任成員。原會長改為 `MEMBER`，再將目標升為 `LEADER`。轉讓時重新確認操作者仍是會長，同一位會長同時發起的轉讓只能成功一次。
7. 解散時先用 `GUILD_DISBANDED` 關閉所有未關閉隊伍，取消待審、停用公會並移除成員，在同一交易內登記受影響帳號的通知與撤銷事件。
8. 「我的公會」列出所有加入的公會。

- 離開後偏好設定可保留作為下次的預設值，但非現任成員不會被配對。
- 每週參與確認在離開時刪除，重新加入不會恢復。

### 4. 公會隊伍

- 公會隊伍的建立、申請、席位、權限規則見 [隊伍業務規則](03-party.md#附錄隊伍業務規則) §9。
- `GET /parties?guild_id=…` 限現任成員，不能併用 `mine=true`。預設列出 `RECRUITING` 與 `ACTIVE`，指定 `status=CLOSED` 才列關團歷史；關團滿 7 天的隊伍由每日清理刪除後才消失，沒有讀取期限（C174）。卡片附席位條件、佔用狀態、備註、目標名稱與可用的隊長資料，不含完整名單。隱藏隊伍不列出，隊長、會長與幹部仍可依 ID 編輯。
- 關團後一律唯讀。詳情限關團時在隊的現任公會成員於 72 小時內查看。離會、被踢或解散後，個人的隊伍、詳情、申請與參與歷史都不再顯示該公會的紀錄。

### 5. Boss／時段偏好

- 以**角色**為單位設定（`PUT /guilds/{id}/me/preferences` 請求每筆對應一個角色）：角色（必須是自己的啟用中角色）、Boss 偏好順位（第一個是第一順位，只能選公會已啟用且目錄啟用的 Boss）、可參加時段、是否自動參加（`auto_schedule`）、本週期是否確認參加（`confirmed_this_week`）。
- 時段：以台灣時間週一 00:00 起算，每 30 分鐘一格，共 336 格（編號 0～335）；超出範圍不合法。
- 每個角色項目的 `boss_ids` 與 `time_slots` 皆至少需填 1 筆，不允許儲存缺 Boss 或缺時段的不完整設定（C99）。
- 同一角色重複出現時合併：Boss 順位保留第一次出現的順序去重，時段升序去重，最後一個明確給的 `auto_schedule` 與 `confirmed_this_week` 為準。
- `auto_schedule` 省略時，既有角色維持原值、新角色預設 `true`；`confirmed_this_week` 省略維持現狀；兩者明確傳 `null` 一律回 400（C100）。
- 儲存是「整份取代」：沒列在本次設定中的啟用角色，連同其本週期確認一起移除；送 `{"items": []}` 會清空本帳號在該公會所有啟用角色的偏好與本週期確認。
- 角色停用（軟刪除）後，`GET /me/preferences` 與幹部「成員設定總覽」皆隱藏該角色，編輯其他角色時仍保留停用角色的偏好資料列；重新啟用後恢復顯示（C99）。
- `PUT /guilds/{guildId}/me/preferences` 重放前重新確認目前的公會成員資格，已離會者不得取回先前的偏好回應。

#### 5.1 配對週期與每週確認

- 週期：台灣時間「下一個」週一 00:00 開始（今天就是週一也指下週一），到該週日 23:59:59 結束（內部以 `[cycle_start, cycle_start + 7d)` 半開區間計算，API 回傳 `cycle_start` 與對應週日 23:59:59 的 `cycle_end` UTC 時間，見 C102）。
- 欄位名稱雖然叫 `confirmed_this_week`，實際指的是**下一個配對週期**，不是瀏覽器所在的這一週；畫面應使用伺服器回傳的週期起訖時間。
- 確認值：`true` 確認、`false` 取消、不給則維持原狀。
- 每週確認按週期分開。偏好頁切換到下一個目標週期時，未確認的角色讀到 `false`。幹部補配本週時依本週原有的確認紀錄或自動參加設定判斷，不借用下週的確認（C112）。
- 角色須有有效的 Boss 與時段設定，且開啟自動參加（未設定時預設開啟）或已確認本週期參加。關閉自動參加本身不代表確認。其他資格見附錄 §6.2。

### 6. Boss 配對

#### 6.1 Boss 設定（公會層級）

- `GET /guilds/{id}/boss-configs` 開放現任公會成員讀取（回傳公會已儲存的設定，供偏好頁顯示已啟用 Boss）；`PUT /guilds/{id}/boss-configs` 限會長與幹部，採整份取代（C101）。
- `require_discord` 與 `items` 同層，適用全公會的配對，預設 `false`。寫入時省略就保留原值，明確給 `null` 則拒絕。清空 BOSS 清單不重設綁定要求（C111）。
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
- **產生草案**　有隊伍時取代所選週期的草案，結果為空就只取消該週期的舊草案。本週與下週各自獨立。補配本週只選尚未開始的場次，確認時也會略過已開始的隊伍。整個週期已結束則拒絕確認（C112）。
- **確認草案**：必須帶上草案版本，草案已被別人改過就拒絕。可以修改每隊的成員與隊長，但不能改隊伍數量與順序、Boss、時段、開始時間、人數上限、最低人數、職業需求形狀，也不能降低最低人數。
  - `overrides` 每筆提供唯一的 `party_index`（從 0 起）、`leader_character_id` 和完整席位陣列 `character_ids`。空席填 `null`，未列出的隊伍保留原名單。
  - 可指派沒有偏好、已撤回參加、未選該 Boss 或時段的角色。成員資料一律重查。若公會或目錄已停用 Boss、有人離會、角色停用、不符等級、職業或 Discord 要求，整筆拒絕，保留草案供換人或重新配對。綁定要求與 Boss 啟用狀態取最新值，等級、人數與職業範本沿用草案（C109、C111）。
  - 隊長必須是該隊成員；等級與席位條件必須符合；同一隊不能重複同一角色。
  - 刻意允許（與自動配對不同）：同帳號多角色同隊、同帳號同日多隊、同角色在送出的計畫中出現在不同隊。
  - 建隊前按 C104 一次查出已佔席角色，從本次所有隊伍剔除。隊長被剔除時，由調位前依席位順序第一位留隊者接任。可用留隊角色調位補足必要職業，仍缺人或職業才移除該隊。全部移除就取消草案（C110）。
- 同一週期可以為還沒被分配的角色再產生新草案；已有產生過的隊伍不代表整個週期鎖住。
- 偏好修改不會自動重算草案，也不會撤銷已產生的隊伍。

#### 6.5 每週自動執行

- 每週四 08:00（台灣時間）自動執行，沒有幹部確認步驟，直接產生隊伍。
- 該公會該週期已有草案或已生成隊伍時跳過。跳過或沒有成團都算處理完成，不因其他公會失敗而重算（C113）。
- 單一公會失敗不影響其他公會。
- 錯過排程時的補跑依 C15，補跑與失敗重試的期限及條件見本文 §5.4。

#### 6.6 產生的隊伍

- `BOSS` 類型、公會限定、標記為配對產生；依一般規則設定初始狀態，滿員即 `ACTIVE`（C41）。
- 開始時間 = 週期開始 + 時段 × 30 分鐘；有效期限 = 開始時間 + 2 小時。
- 已分配的成員佔席，其餘為空席。不設密碼、免審核。配對建隊沿用公會共用的 Discord 要求，預設允許未綁定者參加（`allow_unlinked=true`），只有公會要求綁定時才設為 `false`（C103）。
- 隊名使用 Boss 名稱。公會收到批次摘要，每個入隊帳號每隊收到一則即時通知，列出本人在該隊的所有角色。沒有建隊時不送通知（C114）。

#### 6.7 配對紀錄

- 列出仍存在的已生成批次。隊伍關團滿 7 天會被刪除，`parties` 只含仍存在的隊伍，且不一定與計畫的隊數相同；整批隊伍都刪除後，批次在下一次每日清理才消失，期間列表可能回傳 `parties: []` 的批次（C174）。現任公會成員可查看整個公會已生成的批次 ID、來源、狀態、週期起訖、生成時間及隊伍摘要（隊伍 ID、Boss ID、開始時間）。不列草案、取消紀錄、角色名冊或未入選原因。試算與草案中的跳過及未配對原因僅供會長與幹部查看（C114）。

### 7. 公會行事曆

- 列出目前帳號所有啟用角色，在「招募中或已滿員」的預約 Boss 公會隊伍中已分配的場次：開始時間、目標名稱、角色名稱、玩家代碼、隊伍。
- 從今天台灣時間 00:00 起，至下週結束，依開始時間排序。包括手動建立與配對生成的隊伍。自訂目標的 `boss_id` 為 `null`。

### 8. 公告與聊天

- 公告標題為非空白純文字，原樣儲存，最多 128 字。內文須有可見文字，清洗後的可見文字最多 10000 字、HTML 全長最多 20000 字。
- 先依建立時間由新到舊取 50 則，同時間以 ID 降冪決定先後。只在這 50 則中將置頂公告排在前面，各組沿用原本順序。置頂數量不限，編輯和置頂不會改變建立順序。新增時保留舊公告，手動刪除後下一則會遞補。
- 公會描述、公告內文、聊天內容都經 HTML 清洗。清洗後沒有文字時，描述清空，公告與聊天拒絕寫入。
- 新增或修改公告以及公會聊天發言時，JSON 解碼後的 `body_html` 原文含零字元（U+0000）就拒絕整筆請求，不寫入也不推播。公告回 HTTP 400 `GUILD_INVALID`，聊天回 `REQUEST_VALIDATION_FAILED`。公會描述仍由清洗器移除零字元。
- 公會聊天限現任成員讀取，發言須有目前角色。可讀取加入前的訊息，限最近 7 天內的最新 100 則（C174），預設每頁 20 則。游標往前翻，每頁由舊到新。
- 聊天長度以清洗後**看得到的文字**計 10000 字，另限清洗後 HTML 全長 20000 字（已確認 Q19，C33）。

### 9. 錯誤情境

| 情境 |
|---|
| 公會、目標成員、加入申請、公告不存在；目前週期沒有配對草案 |
| 已是該公會成員 |
| 公會人數已滿 |
| 草案已被其他操作變更、已確認、已取消或已過期 |
| 成員或角色資格已改變、Boss 已停用（保留草案供調整） |
| 密碼方式加入或設定未給密碼；加入密碼錯誤 |
| 權限不足（職務不夠、對自己踢人／轉讓／改職務等） |
| 時段超出範圍；偏好填入非本人角色 |
| 職業範本不合法；手動草案未通過驗證 |
| 公告標題或內文為空；聊天內容為空或過長 |
| 人數上限為負數或低於目前人數 |

> HTTP 狀態碼與錯誤代碼屬於 API 契約，依 design/08 C2 定義，不列於此。
