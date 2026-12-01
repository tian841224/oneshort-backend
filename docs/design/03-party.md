# 03 — 隊伍（party 模組）

業務規則基準：舊規格 `legacy-specs/specs/party.md`、`legacy-specs/party-lifecycle.md`、`legacy-specs/specs/field-ranges.md`。舊規格中關於 Redis 快照、補償、索引修補、快取版本的內容不實作。

## 1. 一種隊伍，屬性組合

| 屬性 | 值 | 說明 |
|---|---|---|
| `kind` | `STANDARD`／`QUICK` | QUICK = 快速隊伍：席位只有開關與佔用，沒有職業／等級條件；有「訪客（visitor）」概念 |
| `scope` | `PUBLIC`／`GUILD` | GUILD 必須有 `guild_id`，只有公會成員可見 |
| `timing` | `IMMEDIATE`／`SCHEDULED` | SCHEDULED 必須有 `scheduled_at` |
| `type` | `BOSS`／`GROUP`／`TRAINING` | 決定目標參照 |
| `requires_password`、`requires_approval`、`allow_unlinked` | bool | 加入規則；QUICK 的密碼與審核不可同時為 true（對應舊的 OPEN/PASSWORD/APPROVAL） |

### 1.1 PartyPolicy（`internal/party/domain/policy.go`，純函式）

所有「因種類而異」的規則都只能寫在這裡，app 與 handler 不得自行判斷 `kind`／`scope`／`timing`。

| 規則 | 推導 |
|---|---|
| 是否允許訪客參與 | `scope=PUBLIC && timing=IMMEDIATE` |
| 訪客能否建立 | 同上，且 `guild_id` 為空 |
| 席位可否設職業／等級／必填條件 | `kind=STANDARD` |
| 加入是否佔用活動排他 | `kind=STANDARD && timing=IMMEDIATE` |
| 是否有 visitor（進入房間但未入隊） | `kind=QUICK` |
| 入隊方式 | `kind=QUICK`：直接加入（`POST /parties/{id}/members`，依密碼／審核設定；需審核時走申請）。`kind=STANDARD`：一律走申請（`POST /parties/{id}/applications`），`requires_approval=false` 時同一交易內自動接受；對 STANDARD 呼叫直接加入回 409 `PARTY_JOIN_METHOD_INVALID`（沿用舊系統：一般隊伍沒有直接加入端點） |
| 誰能管理（審核、踢人、改設定、關閉） | 隊長；`scope=GUILD` 時加上公會 LEADER／OFFICER；管理員只能強制關閉 |
| 誰能確認仍在（liveness） | STANDARD：任何成員；QUICK：只有隊長（沿用舊規則） |
| 頻道（`channel`）對誰可見 | 成員與管理者；QUICK 依舊規則（開放房間進入後可見、`show_channel_on_card` 時卡片可見） |
| 可否改成預約隊伍 | 不行（IMMEDIATE → SCHEDULED 一律拒絕，沿用舊行為） |

### 1.2 建立時的分類

| 舊系統 | 新系統 |
|---|---|
| 一般公開即時隊伍（Redis） | `STANDARD / PUBLIC / IMMEDIATE` |
| 一般公開預約隊伍（SQL） | `STANDARD / PUBLIC / SCHEDULED` |
| 公會隊伍、配對生成隊伍（SQL） | `STANDARD / GUILD / SCHEDULED 或 IMMEDIATE` |
| 快速隊伍（Redis） | `QUICK / PUBLIC / IMMEDIATE` |
| 訪客建立的隊伍（Redis） | 同上兩種之一，隊長是訪客帳號的角色 |

## 2. 資料表（schema `party`）

| 表 | 主要欄位 | 約束與說明 |
|---|---|---|
| `parties` | `id`, `kind`, `scope`, `guild_id`, `timing`, `scheduled_at`, `type`, `target_raid_id`, `target_map_id`, `target_custom_name`, `title`, `note`, `channel`, `requires_password`, `password_ciphertext`, `requires_approval`, `allow_unlinked`, `show_channel_on_card`, `status`, `hidden_reason`, `idle_stage`, `last_activity_at`, `recruit_until`, `active_until`, `close_reason`, `closed_at`, `generated_by_match_run_id`, `revision`, `created_at`, `updated_at` | CHECK：種類組合合法、目標欄位與 `type` 一致（三擇一）、`recruit_until <= active_until`、`password_ciphertext` 與 `requires_password` 一致 |
| `party_slots` | `id`, `party_id`, `slot_order`, `job_class_ids int[]`, `min_level`, `max_level`, `is_required`, `note` | `UNIQUE(party_id, slot_order) DEFERRABLE INITIALLY DEFERRED`；每隊 1–6 格 |
| `party_members` | `id`, `party_id`, `slot_id`（只有舊資料匯入的歷史列可為 NULL）, `character_id`（NULL = 手動佔位）, `role`（`LEADER`／`MEMBER`）, `exclusive`, `placeholder_label`, `joined_at`, `left_at`, `leave_reason` | 見下方索引；**不刪除，只結束** |
| `party_applications` | `id`, `party_id`, `character_id`, `preferred_slot_id`, `status`, `cancel_reason`, `message`, `created_at`, `decided_at`, `decided_by` | `UNIQUE(party_id, character_id) WHERE status='PENDING'` |
| `party_visitors` | `party_id`, `character_id`, `password_verified`, `entered_at` | 只用於 QUICK；`PRIMARY KEY(party_id, character_id)` |

關鍵索引與約束：

| 名稱 | 定義 | 目的 |
|---|---|---|
| 席位佔用唯一 | `EXCLUDE (slot_id WITH =) WHERE (left_at IS NULL) DEFERRABLE INITIALLY DEFERRED` | 一格一人；可延遲到 commit，整包編輯的換格／交換不需要暫存順序 |
| 同隊角色唯一 | `UNIQUE(party_id, character_id) WHERE left_at IS NULL AND character_id IS NOT NULL` | 同一角色不能佔兩格 |
| **活動排他** | `UNIQUE(character_id) WHERE left_at IS NULL AND exclusive` | 一個角色同時只能在一個進行中的一般即時隊伍；違反時回 409 `PARTY_ACTIVITY_CONFLICT`。取代舊的 `activity_presence_locks` 與 Redis 訪客鎖 |
| 每隊一位隊長 | `UNIQUE(party_id) WHERE role='LEADER' AND left_at IS NULL` | |
| 列表查詢 | `(scope, status, timing, type, created_at DESC)`、`(guild_id, status)` | 公開列表與公會列表 |
| 閒置掃描 | `(status, last_activity_at) WHERE status IN ('RECRUITING','ACTIVE','HIDDEN')` | worker |

外鍵與刪除行為：
- `party_members.character_id`、`party_applications.character_id`、`party_visitors.character_id` → `identity.characters(id)` `ON DELETE CASCADE`（只有訪客清除會真的刪角色；會員角色是軟刪除）。
- `target_raid_id` → `catalog.raid_targets(id)`、`target_map_id` → `catalog.maps(id)`。
- `guild_id` → `guild.guilds(id)`（公會只軟刪除）。

## 3. 聚合與狀態機

聚合根 `domain.Party` 包含：隊伍欄位、`Slots`、目前成員（`left_at IS NULL`）、QUICK 時的 visitors。申請另外載入（只有審核、申請、整包編輯需要）。

```text
            ┌─ 人數未滿 ─► RECRUITING ◄─┐
 建立 ──────┤                           │ 有空位
            └─ 人數已滿 ─► ACTIVE ──────┘
 RECRUITING/ACTIVE ── 隊長手動隱藏 ──► HIDDEN(hidden_reason=MANUAL)
 RECRUITING/ACTIVE ── 閒置 1 小時 ───► HIDDEN(hidden_reason=IDLE, idle_stage=WARNED)
 HIDDEN(IDLE) ── 有權者確認仍在（見 §1.1）──► RECRUITING/ACTIVE
 HIDDEN(MANUAL) ── 隊長取消隱藏 ────► RECRUITING/ACTIVE
 HIDDEN(IDLE, WARNED) ── 再 55 分鐘 ─► idle_stage=FINAL_WARNED（最後提醒）
 HIDDEN(IDLE, FINAL_WARNED) ── 再 5 分鐘 ─► CLOSED(IDLE_TIMEOUT)
 任何非 CLOSED ── 隊長解散／管理員／公會解散／訪客隊長過期／active_until 到期 ─► CLOSED
 CLOSED：唯讀，不可恢復
```

- `status` 由 domain 在每次變更後以單一函式 `recomputeStatus()` 重算；HIDDEN 與 CLOSED 不會因人數變化而重新公開。
- `close_reason`：`LEADER_CLOSED`、`IDLE_TIMEOUT`、`EXPIRED`（`active_until` 到期）、`LEADER_EXPIRED`（訪客隊長過期；取代舊 `MISSING_CREATOR`）、`ADMIN`、`GUILD_DISBANDED`、`EMPTY`（隊長離開後沒有其他成員可以接任：公會踢人、訪客合併時的活動衝突）。
- `leave_reason`：`LEFT`、`KICKED`、`GUEST_EXPIRED`、`GUILD_LEFT`、`PARTY_CLOSED`、`MERGE_CONFLICT`、`REMOVED_BY_EDIT`。
- 隊伍關閉時，所有仍在的成員一起寫入 `left_at` 與 `leave_reason=PARTY_CLOSED`，排他自動解除；待審申請改為 CANCELLED。
- **會更新 `last_activity_at` 的操作**：沿用舊規格「會延長招募生命週期的成員操作」與 liveness 確認；拒絕申請、申請人自行取消不算。`recruit_until` 的滑動延長規則同舊規格。

## 4. 用例清單（`internal/party/app`，一個用例一個檔案）

| 用例 | 交易內步驟摘要 |
|---|---|
| `CreateParty` | `identity.LockCharacterForAction`（隊長角色）→ 解析目標（catalog）→ GUILD 時 `guild.LockMemberRole` → domain 建立 → 存 → outbox |
| `UpdateParty`（PATCH） | （GUILD 時先 `guild.LockMemberRole`）→ 鎖隊伍 → 授權 → domain 套用部分欄位（時間窗口規則同舊規格）→ 存 |
| `ReplaceParty`（PUT，帶 `revision`） | 無鎖讀出新舊名單涉及的角色 → `identity.LockCharacters` → 鎖隊伍 → 比對 revision → domain 規劃最終席位與成員（含換格、交換）→ 真正離隊的角色寫 `left_at`、取消其本隊申請 → 存（延遲約束在 commit 檢查） |
| `CloseParty` | 鎖 → 授權 → domain 關閉 → 存 → `messaging.DeletePartyChat` → 通知 |
| `JoinParty`（只限 QUICK：OPEN／PASSWORD 直接加入；STANDARD 一律走 `Apply`） | `identity.LockCharacterForAction` → 鎖隊伍 → 驗密碼、排他、席位相容 → 指派席位 → 存 |
| `EnterQuickParty`（visitor） | `identity.GetCharacterForAction` → 鎖隊伍 → 驗密碼（若有）→ upsert visitor |
| `LeaveParty` | 鎖 → 結束成員（QUICK 改回 visitor，沿用舊行為）→ 存 |
| `KickMember` | 鎖 → 授權（不能踢隊長）→ 結束成員或刪除手動佔位 → 存 |
| `Apply` | `identity.LockCharacterForAction` → 鎖隊伍 → 驗資格（`allow_unlinked`、密碼、至少一個相容空位、排他預檢）→ 建 PENDING；不需審核時在同一交易內接著執行下列 accept 步驟（受影響隊伍集合要在鎖隊伍之前算好） |
| `ReviewApplication` | 無鎖讀申請，算出受影響隊伍集合（本隊 + 該角色有 PENDING 且接受後要取消的其他排他隊伍）→ `identity.LockCharacterForAction`（申請角色）→ 單一語句依 id 升序鎖住整個集合 → 重讀確認 PENDING 且集合未變（變大回 409 `PARTY_CONCURRENT_CHANGE`）→ accept：選最佳席位（規則同舊規格）、建成員、取消其他隊伍的 PENDING、重新安排指向同一格的其他 PENDING；reject：改 REJECTED |
| `CancelApplication` | 鎖隊伍 → 驗申請人本人 → CANCELLED |
| `AddSlot`／`UpdateSlot`／`DeleteSlot` | 鎖 → 授權 → domain（隊長席不可清空；有人的格子不可直接換人或刪除）→ 存 |
| `ConfirmLiveness` | 鎖 → 授權 → 清 `idle_stage`、恢復 IDLE 隱藏、更新 `last_activity_at` |
| `VerifyPassword` | 讀 → 比對；不授予任何權限 |
| 查詢：`ListParties`、`GetParty`、`ListApplications`、`ListMyApplications`、`ListMyHistory`、`RecentActivity` | 直接查 store 的讀取查詢（不經 domain），JOIN `character_profiles_v` 與 catalog view |

**踢人、離隊、關閉時**：不再需要「先讀 Redis 再刪」或手動釋放活動鎖——結束成員資格（寫 `left_at`）就自動解除排他。

## 5. 對其他模組的公開介面（`internal/party` 根套件）

| 方法 | 呼叫者 | 說明 |
|---|---|---|
| `CreateGuildParties(ctx, tx, guildID, plans)` | guild | 配對生成；回傳 party ID；不另外驗公會權限（呼叫者已在同交易內驗證） |
| `EvictFromGuildParties(ctx, tx, guildID, accountID)` | guild | 離會／被踢：從該公會**招募中**的隊伍移出其角色；空隊關閉（`EMPTY`） |
| `CloseGuildParties(ctx, tx, guildID)` | guild（含 guild 處理管理員強制解散時） | 公會解散：關閉所有未關閉的公會隊伍 |
| `ForceClose(ctx, tx, partyID, adminAccountID)` | moderation | 管理員強制關閉 |
| `CountActiveParties(ctx, q)` | moderation | 儀表板：RECRUITING＋ACTIVE 數量 |
| `ListGuildBossAssignments(ctx, q, guildID, cycle)` | guild | 配對時排除已指派的角色 |
| `ListAccountGuildSchedule(ctx, q, accountID, guildID, from, to)` | guild | 公會行事曆：該帳號角色已指派的 BOSS 公會隊伍 |
| `GetMemberCapabilities(ctx, q, partyID, principal)` | messaging、guide、realtime 房間授權 | 回傳 `{IsMember, IsManager, IsVisitor, HasPendingApplication}` |
| `ListForAdmin(ctx, q, filter)` | moderation | 管理後台列表（不過濾狀態） |

party 也實作 `identity.MergeParticipant` 與 `identity.GuestLifecycleHook`（見 [02 §5](02-identity-and-session.md#5-訪客生命週期)）。

## 6. 列表與詳情

- 一條 SQL + 上述索引 + keyset 分頁；目標名稱 JOIN catalog view；顯示資料 JOIN `character_profiles_v`。
- 三種列表模式（互斥）：
  - 預設（公開）：`scope=PUBLIC` 且 `status IN (RECRUITING, ACTIVE)`；`status` 篩選只接受這兩個值，其他值回 400。
  - `guild_id=…`：該公會的隊伍，需公會會員資格；`status` 同上限制。
  - `mine=true`：自己參與的 RECRUITING／ACTIVE／HIDDEN 與 72 小時內 CLOSED 的隊伍（取代舊 `include_closed=true`）；需 session。
- 密碼只回給管理者；頻道依 Policy 遮罩。
- **沒有列表快取**。上線後若量測到瓶頸，才對匿名公開列表加 2–5 秒程序內快取（需新 ADR）。

## 7. 參與歷史

`GET /me/party-history`：查詢目前帳號所有角色（含合併進來的）的 `party_members`，條件為「仍在隊中」或「`left_at` 在 30 天內」；同一隊伍多個角色合併為一筆，曾為隊長則角色顯示 LEADER；排序 `joined_at DESC, party_id DESC`；`limit` 預設 20、最大 100，回傳 `total`。

不再需要 ledger、快照版本表或 trigger。

## 8. 排程工作（`internal/party/jobs`）

| 工作 | 頻率 | 內容 |
|---|---|---|
| `party.lifecycle-sweep` | 每 1 分鐘 | 以索引查出到期候選，`FOR UPDATE SKIP LOCKED` 逐筆在獨立交易處理：閒置 1 小時 → 隱藏並提醒；再 55 分鐘 → 最後提醒；再 5 分鐘 → 關閉；`active_until` 到期 → 關閉。處理前重驗條件，剛確認仍在的隊伍不會被誤關 |

提醒對象沿用舊規則：STANDARD 送隊長、成員與隊伍房間；QUICK 只送隊長。

## 9. 密碼

隊長需要看到原文，所以用 AES-GCM 加密而非雜湊（`platform/crypto` 的 keyring，支援金鑰輪替；格式相容舊系統以便資料搬遷）。
