# 04 — 公會與配對（guild 模組）

業務規則基準：舊規格 `legacy-specs/specs/guild.md`、`legacy-specs/guild-workflows.md`。本文定義新架構與刻意變更。

## 1. 子領域

舊 guild 模組是 46／37 個方法的大型模組。新設計在同一個模組內拆成三個子領域，各自有獨立的 domain 套件與用例檔案：

| 子領域 | 範圍 | domain 套件 |
|---|---|---|
| membership | 公會、成員、職務（LEADER／OFFICER／MEMBER）、入會申請、轉讓會長、解散 | `internal/guild/domain/membership` |
| content | 公告（聊天改由 messaging 處理） | `internal/guild/domain/content` |
| matching | 角色偏好、每週人工確認、BOSS 設定、配對演算法、配對紀錄（草案／生成） | `internal/guild/domain/matching` |

## 2. 資料表（schema `guild`）

| 表 | 主要欄位 | 說明 |
|---|---|---|
| `guilds` | `id`, `slug`, `name`, `description_html`, `join_mode`（OPEN／PASSWORD／APPROVAL）, `password_hash`, `capacity`, `min_level`, `is_active`, `created_at`, `updated_at` | `min_level` 只儲存顯示，不強制（沿用舊行為） |
| `guild_members` | `guild_id`, `account_id`, `role`, `joined_at` | `PRIMARY KEY(guild_id, account_id)`；`UNIQUE(guild_id) WHERE role='LEADER'` 保證最多一位會長；「至少一位」由改變職務或移除成員的用例在 commit 前查詢確認（不用 trigger）；一個帳號可加入多個公會 |
| `guild_join_requests` | `id`, `guild_id`, `account_id`, `status`, `reason`, `created_at`, `decided_by`, `decided_at` | |
| `guild_announcements` | `id`, `guild_id`, `title`, `body_html`, `pinned`, `author_account_id`, `created_at`, `updated_at` | 保留規則同舊規格（最多 50 筆、置頂優先） |
| `guild_member_preferences` | `guild_id`, `character_id`, `boss_ids uuid[]`（依偏好順序）, `time_slots bit(336)`, `auto_schedule`, `updated_at` | 每角色一筆 |
| `guild_weekly_participations` | `guild_id`, `character_id`, `cycle_start` | 每角色每週期的人工確認 |
| `guild_boss_configs` | `guild_id`, `raid_target_id`, `max_members`, `min_level`, `job_slots jsonb`, `enabled` | |
| `guild_match_runs` | `id`, `guild_id`, `cycle_start`, `mode`（MANUAL／SCHEDULED）, `status`（DRAFT／GENERATED／CANCELLED）, `plan jsonb`, `revision int`, `created_by`, `created_at`, `generated_at` | 同一公會同週期最多一個 DRAFT；草案版本改用整數 `revision`（舊系統用 `updated_at` 字串） |
| `guild_match_run_parties` | `run_id`, `party_id` | 生成的隊伍 |

外鍵：`guild_members.account_id` → `identity.accounts`；偏好與確認的 `character_id` → `identity.characters`。偏好在離會後保留，但不在會員時不參與配對；確認隨會員資格刪除（沿用舊行為）。

## 3. 授權與鎖

- 所有需要職務的寫入，**只在交易內授權一次**：鎖 `guilds` 列（`FOR UPDATE`）→ 鎖操作者的 `guild_members` 列（`FOR SHARE`）→ 呼叫 domain policy。舊系統「先無鎖快速檢查、交易內再檢查」的雙重授權取消。
- 公會列鎖序列化所有會員異動，與 [01 §6 鎖順序](01-system-architecture.md#6-全域鎖順序防死鎖的唯一規則) 一致：guilds → guild_members → parties。
- 會長離開：由最早加入的幹部接任，否則最早加入的成員；最後一人離開 → 公會停用（沿用舊規則）。

## 4. 與隊伍的互動（只透過 party 公開 API）

| 公會事件 | 呼叫 | 同一交易內 |
|---|---|---|
| 成員離開／被踢 | `party.EvictFromGuildParties(ctx, tx, guildID, accountID)`：從所有未關閉的公會隊伍移出（已確認 Q15，規則見 [03 §5](03-party.md#5-對其他模組的公開介面internalparty-根套件)） | 是 |
| 公會解散（會長解散，或 moderation 呼叫 `guild.ForceDisband`） | `party.CloseGuildParties(ctx, tx, guildID)` | 是 |
| 配對草案確認、排程直接生成 | `party.CreateGuildParties(ctx, tx, guildID, plans)` | 是 |
| 配對時排除已指派的角色 | `party.ListGuildBossAssignments(ctx, q, guildID, cycle)` | 讀取 |
| 公會行事曆 | `party.ListAccountGuildSchedule(ctx, q, accountID, guildID, from, to)` | 讀取 |
| 公會隊伍列表 | 不在 guild：前端呼叫 `GET /api/v3/parties?guild_id=` | — |
| 隊伍授權需要公會職務 | party 呼叫 `guild.LockMemberRole(ctx, tx, guildID, accountID)`（`FOR SHARE`） | 是 |

guild **不得**直接寫 `party` schema（舊系統 `INSERT INTO parties` 的做法取消）。

## 5. 配對

### 5.1 遊戲週期

- 由 `internal/kernel/gamecalendar`（使用 `GAME_TIMEZONE`）統一計算：目標週期 = 下一個週一 00:00 起的一週；336 個半小時格，格 0 = 週一 00:00。
- 生成隊伍的 `scheduled_at = cycle_start + slot × 30 分鐘`，以 UTC 儲存。
- 舊系統兩處寫死 `Asia/Taipei` 的做法取消。

### 5.2 演算法（`internal/guild/domain/matching/planner.go`，純函式）

- 輸入：會員角色（有效、屬於該帳號）、偏好、當週確認、BOSS 設定、已指派排除集合、篩選參數（`boss_ids`、`min_members`）。
- 輸出：`Plan{Parties[], Skipped[], Unmatched[]}`，相同輸入必得相同輸出（確定性）。
- 演算法本身完整沿用舊系統 `BuildMatchPlan`（時段 → 偏好順位 → BOSS 依 ID 排序 → 候選篩選 → 由大到小嘗試隊伍人數 → 依限制最多的席位優先回溯填位），以及所有限制：同角色每週期一隊、同帳號同日一隊、同隊不放同帳號多角色、職業 OR 條件為硬限制。
- 以「舊系統輸出 = 新系統輸出」的黃金測試資料鎖住行為（搬遷時從舊系統匯出 fixtures）。

### 5.3 用例

| 用例 | 說明 |
|---|---|
| `RunMatch(guild, cycle, mode, params)` | 手動與排程共用。`dry_run` 只回傳試算；手動非試算 → 取代目前 DRAFT（舊草案 CANCELLED）；排程（`mode=SCHEDULED`）→ 直接呼叫生成，不經草案 |
| `GenerateRun(runID, revision, overrides)` | 無鎖讀草案，收集所有角色 ID → `identity.LockCharacters`（依 id 升序 `FOR SHARE`）→ 鎖公會 → 驗 `revision` → 重新驗證會員、角色、席位條件與已指派排除 → `party.CreateGuildParties` → run 改 GENERATED |
| `ListMatchCandidates(boss_id)` | 幹部查看選了該 BOSS 的成員設定 |
| 偏好、確認、BOSS 設定的讀寫 | 規則同舊規格（omitted 保留、false 取消確認） |

人工覆寫規則（可改成員與隊長、不可改隊伍數量／順序／BOSS／時段／容量／最低人數／職業格形狀）沿用舊規格。

### 5.4 每週排程（`guild.weekly-match`）

- cron：每週四 08:00（`GAME_TIMEZONE`）。
- 用 `platform.job_runs` 的 `(job, scheduled_for)` 唯一鍵確保同一週期只跑一次。
- **補跑（刻意變更）**：worker 啟動時若發現本週期尚未執行，且目前時間仍在目標週期開始之前，立即補跑。舊系統沒有補跑。
- 已有該週期非試算的 DRAFT／GENERATED 時跳過；單一公會失敗記錄後繼續處理其他公會。

## 6. 行事曆與配對歷史

- `GET /guilds/{id}/me/calendar`：查詢範圍與內容同舊規格；資料來源是 party 的公開 API（`party.API` 提供依帳號、公會、時間範圍的指派查詢）。
- 舊 `GET /guilds/:id/me/match-history` 實際回傳整個公會的 GENERATED 紀錄，路徑有誤導性。新路徑改為 `GET /guilds/{id}/match-runs?status=GENERATED`，內容不變。

## 7. 內容過濾

公會描述、公告本文與公會聊天（由 messaging 儲存於 `chat_messages.body_html`）是**富文字**：寫入時以同一份公會 HTML 白名單（bluemonday）清洗，清洗後沒有有效文字視為空值（規則同舊規格）。標題、理由等純文字欄位原樣儲存（見 [ADR-07](../adr/ADR-DRAFT-07-read-time-join-and-raw-text.md)）。

## 8. 即時房間

- `guild:{id}`：有效會員；`guild:{id}:officers`：會長與幹部。
- 離會、被踢、降職、解散時，outbox 寫入 `subscription.revoked` 控制事件，gateway 移除對應訂閱（見 [05 §2](05-realtime-notification-chat.md#2-websocket-gateway)）。

## 9. 對其他模組的公開介面（`internal/guild` 根套件）

| 方法 | 呼叫者 | 說明 |
|---|---|---|
| `GetMemberRole(ctx, q, guildID, accountID)` | messaging、realtime 房間授權 | 回傳職務或「非會員」，不上鎖 |
| `LockMemberRole(ctx, tx, guildID, accountID)` | party | 同上並對該會員列 `FOR SHARE`；公會已停用視為非會員 |
| `ForceDisband(ctx, tx, guildID, adminAccountID)` | moderation | 管理員強制解散：在 guild 內部完成停用、移除成員、`party.CloseGuildParties`、事件 |
| `ListForAdmin(ctx, q, filter)` | moderation | 管理後台公會列表（含成員數） |

guild 也實作 `identity.MergeParticipant`：合併 blocker 沿用舊規格；**會員資格搬到目標帳號**，兩邊在同一公會時保留較高的職務（會長 > 幹部 > 成員），來源若是會長而目標也在同公會，目標成為會長，會長唯一的約束不會被破壞；每週確認隨來源會員資格刪除（已確認 Q17，刻意變更 C39）與 `realtime.RoomAuthorizer`（`guild:` 前綴）。
