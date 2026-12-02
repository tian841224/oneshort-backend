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
| 加入是否佔用活動排他 | `timing=IMMEDIATE`：一般與快速隊伍都算，同一角色同時只能在一個即時隊伍（已確認 Q11）。預約隊伍一律不佔用、也不受限制 |
| 是否有 visitor（進入房間但未入隊） | `kind=QUICK` |
| 被踢次數上限 | 所有種類：同一帳號在同一隊被踢滿 3 次後，不能再申請或加入這一隊；QUICK 也不能再進房（已確認 Q13）。這條規則不因種類而異，列在這裡是為了集中管理 |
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
| `parties` | `id`, `kind`, `scope`, `guild_id`, `timing`, `scheduled_at`, `type`, `target_raid_id`, `target_map_id`, `target_custom_name`, `title`, `note`, `channel`, `requires_password`, `password_ciphertext`, `requires_approval`, `allow_unlinked`, `show_channel_on_card`, `status`, `hidden_reason`, `idle_stage`, `last_activity_at`, `active_until`, `close_reason`, `closed_at`, `generated_by_match_run_id`, `revision`, `created_at`, `updated_at` | CHECK：種類組合合法、目標欄位與 `type` 一致（三擇一）、`password_ciphertext` 與 `requires_password` 一致。**沒有 `recruit_until`**（已確認 Q10：舊系統的這個欄位存了但沒有任何作用，閒置 1 小時自動隱藏已涵蓋同樣目的） |
| `party_slots` | `id`, `party_id`, `slot_order`, `job_class_ids int[]`, `min_level`, `max_level`, `is_required`, `note` | `UNIQUE(party_id, slot_order) DEFERRABLE INITIALLY DEFERRED`；每隊 1–6 格 |
| `party_members` | `id`, `party_id`, `slot_id`（只有舊資料匯入的歷史列可為 NULL）, `character_id`（NULL = 手動佔位）, `role`（`LEADER`／`MEMBER`）, `exclusive`, `placeholder_label`, `joined_at`, `left_at`, `leave_reason` | 見下方索引；**不刪除，只結束** |
| `party_applications` | `id`, `party_id`, `character_id`, `preferred_slot_id`, `status`, `cancel_reason`, `message`, `created_at`, `decided_at`, `decided_by` | `UNIQUE(party_id, character_id) WHERE status='PENDING'` |
| `party_visitors` | `party_id`, `character_id`, `password_verified`, `entered_at` | 只用於 QUICK；`PRIMARY KEY(party_id, character_id)` |

關鍵索引與約束：

| 名稱 | 定義 | 目的 |
|---|---|---|
| 席位佔用唯一 | `EXCLUDE (slot_id WITH =) WHERE (left_at IS NULL) DEFERRABLE INITIALLY DEFERRED` | 一格一人；可延遲到 commit，整包編輯的換格／交換不需要暫存順序 |
| 同隊角色唯一 | `UNIQUE(party_id, character_id) WHERE left_at IS NULL AND character_id IS NOT NULL` | 同一角色不能佔兩格 |
| **活動排他** | `UNIQUE(character_id) WHERE left_at IS NULL AND exclusive` | 一個角色同時只能在一個即時隊伍（一般或快速）；違反時回 409 `PARTY_ACTIVITY_CONFLICT`。取代舊的 `activity_presence_locks` 與 Redis 訪客鎖 |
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
 任何非 CLOSED ── 隊長解散／管理員／公會解散／訪客隊長過期 ─► CLOSED
 CLOSED：唯讀，不可恢復
```

- `status` 由 domain 在每次變更後以單一函式 `recomputeStatus()` 重算；HIDDEN 與 CLOSED 不會因人數變化而重新公開。
- `close_reason`：`LEADER_CLOSED`、`IDLE_TIMEOUT`、`EXPIRED`（只用於舊資料匯入的歷史隊伍）、`LEADER_EXPIRED`（訪客隊長過期；取代舊 `MISSING_CREATOR`）、`ADMIN`、`GUILD_DISBANDED`、`EMPTY`（隊長離開後沒有其他成員可以接任：公會踢人、訪客合併時的活動衝突）。
- `leave_reason`：`LEFT`、`KICKED`、`GUEST_EXPIRED`、`GUILD_LEFT`、`PARTY_CLOSED`、`MERGE_CONFLICT`、`REMOVED_BY_EDIT`。
- 隊伍關閉時，所有仍在的成員一起寫入 `left_at` 與 `leave_reason=PARTY_CLOSED`，排他自動解除；待審申請改為 CANCELLED。
- **`active_until`**（已確認 Q10，沿用舊行為）：建立時 = 開始時間（即時隊伍 = 建立時間）+ 24 小時，可用 PATCH 調整。只用於列表的「進行中／即將開始」篩選，**不會**因到期而關閉隊伍。
- **`timing` 建立後不能改**（即時 ↔ 預約都不行）。
- **閒置計時**（已確認 Q9）：
  - 最後活動時間 = max(`last_activity_at`, 該隊最後一則聊天的時間)。
  - 計時起點：即時隊伍 = 最後活動時間；預約隊伍 = max(最後活動時間, `scheduled_at`)，開始時間還沒到不計時。
  - 會更新 `last_activity_at` 的操作：建立、改設定或席位（PATCH、PUT、席位增刪改）、申請、接受、加入、離隊、踢人、確認仍在。不更新：拒絕申請、申請人自行取消、visitor 進房。
  - **聊天也算活動，但發聊天時不寫隊伍資料**：`party.lifecycle-sweep` 判斷閒置時，從 `messaging.party_chat_activity_v` 讀該隊最後一則聊天的時間。這樣聊天路徑沒有任何額外寫入，也不會和隊長編輯搶隊伍列的鎖；掃描只對「依 `last_activity_at` 已到門檻」的候選隊伍多做一次索引查詢。掃描發現有較新的聊天時，把 `last_activity_at` 補成該訊息時間（每隊每個閒置週期最多寫一次），之後就不會每分鐘重查。
  - 已進入閒置提醒（自動隱藏）後才有人聊天：掃描時視同確認仍在，恢復顯示並清除提醒階段。
  - 隊長手動隱藏的隊伍不計時；取消隱藏視同確認仍在。

### 3.1 快速隊伍的參與者（已確認 Q13，沿用舊行為並加上被踢上限）

| 動作 | 結果 |
|---|---|
| 點進隊伍（`EnterQuickParty`） | 成為 visitor；有密碼時在這一步驗證，`password_verified=true`。之前是「被拒」的人回到 visitor |
| 直接加入（不必先點進來） | 有密碼時要輸入；已是 visitor 且驗過密碼的人免輸 |
| 申請（需審核的隊伍） | 待審 |
| 被拒絕 | 「被拒」；再點進來回到 visitor，可以再申請 |
| 自己取消申請、自己離隊 | 回到 visitor（隊長不能離隊，要結束請解散） |
| 被踢 | 「被拒」，可以再點進來、再加入；同一帳號在這一隊被踢滿 3 次後，進房、申請、加入一律回 403 `PARTY_KICK_LIMIT_REACHED`（一般隊伍同樣有這個上限，見 §1.1） |
| 關團、訪客過期 | 清除該隊所有 visitor 紀錄 |

- 「被拒」不另存狀態：由該角色在本隊最近一筆申請是 `REJECTED`、或最近一筆成員紀錄是 `leave_reason=KICKED` 推導。
- 被踢次數 = 該帳號所有角色在本隊 `leave_reason=KICKED` 的成員紀錄數（成員紀錄只結束、不刪除，所以不需要新的欄位或表）。訪客清除 cookie 換新身分可以繞過，這是拋棄式訪客的固有限制。
- 「關閉席位」= 刪除空席位，人數上限由剩下的席位數推導（沿用舊規則）。

## 4. 用例清單（`internal/party/app`，一個用例一個檔案）

| 用例 | 交易內步驟摘要 |
|---|---|
| `CreateParty` | `identity.LockCharacterForAction`（隊長角色）→ 解析目標（catalog）→ GUILD 時 `guild.LockMemberRole` → domain 建立 → 存 → outbox |
| `UpdateParty`（PATCH） | （GUILD 時先 `guild.LockMemberRole`）→ 鎖隊伍 → 授權 → domain 套用部分欄位（時間窗口規則同舊規格）→ 存 |
| `ReplaceParty`（PUT，帶 `revision`） | 無鎖讀出新舊名單涉及的角色 → `identity.LockCharacters` → 鎖隊伍 → 比對 revision（衝突分類沿用舊規格：一般漂移 409 `PARTY_REVISION_CONFLICT` 可自動重送；硬衝突 409 `PARTY_SLOT_CONFLICT` 需隊長確認）→ domain 規劃最終席位與成員（含換格、交換）→ 真正離隊的角色寫 `left_at`、取消其本隊申請 → 存（延遲約束在 commit 檢查）。**只能移動、交換、移除現有成員與改席位定義，不能放入原本不在隊上的角色**（回 409 `PARTY_REPLACE_NEW_MEMBER`，要加人請審核申請；已確認 Q12）；隊長必須仍在名單 |
| `CloseParty` | 鎖 → 授權 → domain 關閉 → 存 → `messaging.DeletePartyChat` → 通知 |
| `JoinParty`（只限 QUICK：OPEN／PASSWORD 直接加入；STANDARD 一律走 `Apply`） | `identity.LockCharacterForAction` → 鎖隊伍 → 驗被踢次數上限、密碼、排他、席位相容 → 指派席位 → 存 |
| `EnterQuickParty`（visitor） | `identity.GetCharacterForAction` → 鎖隊伍 → 檢查被踢次數上限 → 驗密碼（若有）→ upsert visitor（規則見 §3.1） |
| `LeaveParty` | 鎖 → 隊長不能離隊（409，要結束請解散）→ 結束成員（QUICK 改回 visitor，沿用舊行為）→ 存 |
| `KickMember` | 鎖 → 授權（不能踢隊長）→ 結束成員或刪除手動佔位 → 存 |
| `Apply` | `identity.LockCharacterForAction` → 鎖隊伍 → 驗資格（`allow_unlinked`、密碼、至少一個相容空位、被踢次數上限）→ 建 PENDING（排他不在申請時檢查，接受時才檢查）；不需審核時在同一交易內接著執行下列 accept 步驟（受影響隊伍集合要在鎖隊伍之前算好） |
| `ReviewApplication` | 無鎖讀申請，算出受影響隊伍集合（本隊；本隊是即時隊伍時，再加上該角色有 PENDING 的其他即時隊伍，一般與快速都算，預約隊伍不算；已確認 Q11）→ `identity.LockCharacterForAction`（申請角色）→ 單一語句依 id 升序鎖住整個集合 → 重讀確認 PENDING 且集合未變（變大回 409 `PARTY_CONCURRENT_CHANGE`）→ accept：選最佳席位（規則同舊規格）、建成員、取消其他隊伍的 PENDING、重新安排指向同一格的其他 PENDING；reject：改 REJECTED |
| `CancelApplication` | 鎖隊伍 → 驗申請人本人 → CANCELLED |
| `AddSlot`／`UpdateSlot`／`DeleteSlot` | 鎖 → 授權 → domain（隊長席不可清空；有人的格子不可直接換人或刪除）→ 存 |
| `ConfirmLiveness` | 鎖 → 授權 → 清 `idle_stage`、恢復 IDLE 隱藏、更新 `last_activity_at` |
| `VerifyPassword` | 讀 → 比對；不授予任何權限 |
| 查詢：`ListParties`、`GetParty`、`ListApplications`、`ListMyApplications`、`ListMyHistory`、`RecentActivity` | 直接查 store 的讀取查詢（不經 domain），JOIN `character_profiles_v` 與 catalog view |

**踢人、離隊、關閉時**：不再需要「先讀 Redis 再刪」或手動釋放活動鎖——結束成員資格（寫 `left_at`）就自動解除排他。

## 5. 對其他模組的公開介面（`internal/party` 根套件）

| 方法 | 呼叫者 | 說明 |
|---|---|---|
| `CreateGuildParties(ctx, tx, guildID, plans)` | guild | 配對生成；回傳 party ID；不另外驗公會權限（呼叫者已在同交易內驗證）。生成隊伍固定為 `BOSS`／`GUILD`／`SCHEDULED`、無密碼、免審核、`allow_unlinked=false`、`active_until = scheduled_at + 2 小時`（沿用舊系統）；狀態照一般規則重算，滿員即 ACTIVE（已確認 Q16） |
| `EvictFromGuildParties(ctx, tx, guildID, accountID)` | guild | 離會／被踢：從該公會**所有未關閉**的隊伍移出該帳號所有角色（`leave_reason=GUILD_LEFT`），不論是否滿員、是否已開打（已確認 Q15）；他是隊長時由席位順序最前的其他成員接任（跳過手動佔位），沒有其他成員就關閉（`EMPTY`）；同時取消他在這些隊伍的待審申請 |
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
| `party.lifecycle-sweep` | 每 1 分鐘 | 以索引查出到期候選，`FOR UPDATE SKIP LOCKED` 逐筆在獨立交易處理：閒置 1 小時 → 隱藏並提醒；再 55 分鐘 → 最後提醒；再 5 分鐘 → 關閉。最後活動時間的算法（含聊天）見 §3。處理前重驗條件，剛確認仍在或剛有人聊天的隊伍不會被誤關 |

提醒對象沿用舊規則：STANDARD 送隊長、成員與隊伍房間；QUICK 只送隊長。

## 9. 密碼

隊長需要看到原文，所以用 AES-GCM 加密而非雜湊（`platform/crypto` 的 keyring，支援金鑰輪替；格式相容舊系統以便資料搬遷）。
