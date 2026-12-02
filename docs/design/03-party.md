# 03 — 隊伍（party 模組）

業務規則基準：本文[附錄](#附錄隊伍業務規則)、[design/01 附錄的欄位範圍](01-system-architecture.md#附錄跨模組欄位範圍)（只含業務邏輯，不必沿用舊程式設計）。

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
| 可否改即時／預約 | IMMEDIATE → SCHEDULED 不行（沿用舊行為）；SCHEDULED → IMMEDIATE 可以，等於「改成現在開始」（已確認 Q23，沿用舊行為），規則見 §3 |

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
| `party_password_grants` | `party_id`, `account_id`, `granted_at`, `expires_at` | 密碼驗證成功後的短效檢視授權（見 §9）；`PRIMARY KEY(party_id, account_id)`；`account_id` → `identity.accounts(id)` `ON DELETE CASCADE` |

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
- **`timing` 只能從預約改成即時**（已確認 Q23，沿用舊行為）：PATCH 把 `scheduled_at` 改成「現在」或清空時，隊伍變成即時隊伍，開始時間 = 修改當下。即時改預約一律拒絕（要改就另建預約隊伍）。
  - 變成即時後，所有現任成員開始佔用活動排他（`exclusive=true`）。任一成員已在其他即時隊伍時，整次修改回 409 `PARTY_ACTIVITY_CONFLICT`，隊伍不變。
  - 成功時，比照「被接受進即時隊伍」：取消這些成員在其他即時隊伍的待審申請並通知。
  - 公開隊伍變成即時後，依 §1.1 推導開放訪客參與；閒置計時從修改當下開始。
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

**上鎖順序（所有寫入用例共用）**，依 [01 §6](01-system-architecture.md#6-全域鎖順序防死鎖的唯一規則)：

1. 無鎖讀出隊伍的 `scope`、`guild_id`（建立後不會改變）與需要上鎖的角色、隊伍集合。
2. `identity.LockCharacterForAction`／`identity.LockCharacters`（角色，依 id 升序）。
3. `scope=GUILD` 時：`guild.LockMemberRole`，對象是**操作者**（判斷會長／幹部或會員資格），以及需要「目前仍是公會成員」的**申請人或被加入者**（[附錄](#附錄隊伍業務規則) §9）；多個帳號時依 account id 升序。公會已停用或不是成員 → 依 [framework/07 §1](../framework/07-security.md#1-授權的三層) 回 404。
4. 鎖隊伍（集合時依 id 升序、單一語句）。
5. 重讀並驗證第 1 步的前提，再授權與執行。

下表只寫各用例特有的步驟；沒寫出來的鎖一律照上面順序插入。

| 用例 | 交易內步驟摘要 |
|---|---|
| `CreateParty` | `identity.LockCharacterForAction`（隊長角色）→ 解析目標（catalog）→ GUILD 時 `guild.LockMemberRole` → domain 建立 → 存 → outbox |
| `UpdateParty`（PATCH） | （GUILD 時 `guild.LockMemberRole`）→ 鎖隊伍 → 授權 → domain 套用部分欄位（時間窗口規則同附錄）→ 存。**預約改即時**時，先無鎖讀出現任成員與他們在其他即時隊伍的 PENDING → `identity.LockCharacters` →（GUILD 時 `guild.LockMemberRole`，必須在角色之後）→ 單一語句依 id 升序鎖住本隊與那些即時隊伍 → 重讀確認成員與集合不變（變了回 409 `PARTY_CONCURRENT_CHANGE`）→ 設 `exclusive` → 取消其他即時隊伍的 PENDING（規則見 §3） |
| `ReplaceParty`（PUT，帶 `revision`） | 無鎖讀出新舊名單涉及的角色 → `identity.LockCharacters` → 鎖隊伍 → 比對 revision（衝突分類沿用附錄：一般漂移 409 `PARTY_REVISION_CONFLICT` 可自動重送；硬衝突 409 `PARTY_SLOT_CONFLICT` 需隊長確認）→ domain 規劃最終席位與成員（含換格、交換）→ 真正離隊的角色寫 `left_at`、取消其本隊申請 → 存（延遲約束在 commit 檢查）。**只能移動、交換、移除現有成員與改席位定義，不能放入原本不在隊上的角色**（回 409 `PARTY_REPLACE_NEW_MEMBER`，要加人請審核申請；已確認 Q12）；隊長必須仍在名單 |
| `CloseParty` | 鎖 → 授權 → domain 關閉 → 存 → `messaging.DeletePartyChat` → 通知 |
| `JoinParty`（只限 QUICK：OPEN／PASSWORD 直接加入；STANDARD 一律走 `Apply`） | `identity.LockCharacterForAction` → 鎖隊伍 → 驗被踢次數上限、密碼、排他、席位相容 → 指派席位 → 存 |
| `EnterQuickParty`（visitor） | `identity.GetCharacterForAction` → 鎖隊伍 → 檢查被踢次數上限 → 驗密碼（若有）→ upsert visitor（規則見 §3.1） |
| `LeaveParty` | 鎖 → 隊長不能離隊（409，要結束請解散）→ 結束成員（QUICK 改回 visitor，沿用舊行為）→ 存 |
| `KickMember` | 鎖 → 授權（不能踢隊長）→ 結束成員或刪除手動佔位 → 存 |
| `Apply` | `identity.LockCharacterForAction` → 鎖隊伍 → 驗資格（`allow_unlinked`、密碼、至少一個相容空位、被踢次數上限）→ 建 PENDING（排他不在申請時檢查，接受時才檢查）；不需審核時在同一交易內接著執行下列 accept 步驟（受影響隊伍集合要在鎖隊伍之前算好） |
| `ReviewApplication` | 無鎖讀申請，算出受影響隊伍集合（本隊；本隊是即時隊伍時，再加上該角色有 PENDING 的其他即時隊伍，一般與快速都算，預約隊伍不算；已確認 Q11）→ `identity.LockCharacterForAction`（申請角色）→（GUILD 時 `guild.LockMemberRole`：審核者與申請人，accept 時申請人必須仍是成員）→ 單一語句依 id 升序鎖住整個集合 → 重讀確認 PENDING 且集合未變（變大回 409 `PARTY_CONCURRENT_CHANGE`）→ accept：選最佳席位（規則同附錄）、建成員、取消其他隊伍的 PENDING、重新安排指向同一格的其他 PENDING；reject：改 REJECTED |
| `CancelApplication` | 鎖隊伍 → 驗申請人本人 → CANCELLED |
| `AddSlot`／`UpdateSlot`／`DeleteSlot` | 鎖 → 授權 → domain（隊長席不可清空；有人的格子不可直接換人或刪除）→ 存 |
| `ConfirmLiveness` | 鎖 → 授權 → 清 `idle_stage`、恢復 IDLE 隱藏、更新 `last_activity_at` |
| `VerifyPassword` | 鎖隊伍 → 比對 → 成功時 upsert `party_password_grants`（只授予檢視詳情，見 §9）；失敗計入 `party_password` 限流 |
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

**驗證後的檢視授權**（2026-12-02 Tian 確認：驗證成功後記住一段時間）：

- `POST /parties/{id}/password-checks` 驗證成功時，寫入一筆 `party_password_grants`（帳號 × 隊伍），有效 24 小時（程式常數，`internal/party/domain`）。
- 授權只讓該帳號**檢視隊伍詳情**（附錄 §8）；不代表成為成員，不能聊天，也看不到頻道與密碼本身。申請、加入仍要照規則帶密碼（隊長本人免密碼）。
- 授權失效的情況：到期、隊長修改或取消密碼（同一交易刪除該隊所有授權）、隊伍關閉（同一交易刪除）。
- `GetParty` 判斷「非成員看有密碼的隊伍」時，以下任一成立即可看：是成員或管理者；對本隊有待審申請（附錄 §8 的例外）；有未到期的授權；QUICK 的 visitor 已 `password_verified`。都不成立回 403（附錄要求）。
- 防暴力破解：所有會比對隊伍密碼的操作（`password-checks`、申請、快速隊伍加入與進房）共用限流類別 `party_password`（[framework/07 §6](../framework/07-security.md#6-限流platformratelimit)），只計失敗次數。
- 過期授權由 `party.password-grant-retention` 每小時刪除。

---

## 附錄：隊伍業務規則

> 舊系統的隊伍業務規則。只描述使用者看得到的規則、狀態、限制與權限；舊系統的儲存方式、快取、鎖、補償與程式流程不在此列，新系統不必沿用。與新系統不同之處以 [design/08 刻意變更清單](08-intentional-changes-and-migration.md) 為準。
> 標記「⚠ 待確認」的條目，是難以判斷屬於業務規則還是舊實作副作用的內容。
> 來源：舊後端 `oneshort-backend-old` commit `e474c97` 的規格，只保留業務邏輯。本附錄內的「§N」指本附錄的第 N 節。

### 1. 隊伍種類

#### 1.1 目標類型

| 類型 | 說明 | 目標 |
|---|---|---|
| `BOSS` | Boss 討伐（即時或預約） | 從預設 Boss／任務清單選擇，或自訂名稱 |
| `GROUP` | 一般組隊任務 | 同上（前端從預設任務清單選擇） |
| `TRAINING` | 練功 | 從地圖清單選擇 |

- 預設清單中找不到的 `BOSS`／`GROUP` 目標名稱，視為自訂名稱。
- 清單、詳情與篩選中的目標一律以**顯示名稱**呈現與比對。

#### 1.2 其他屬性

- **即時／預約**：沒有預定開始時間（`scheduled_at`）的是即時隊伍；有的是預約隊伍。
- **公開／公會限定**：公會限定隊伍只有該公會成員看得到、能參與（見 §9）。建立公開隊伍不需要公會資格。
- **一般／快速**：快速隊伍的規則見 §10。

### 2. 身分

- 帳號（actor）是使用者；角色（character）是帳號底下的遊戲角色。
- 申請、佔席位、擔任隊長都以**角色**為單位；歷史紀錄、通知以**帳號**為單位。
- 未登入的訪客可以參與部分隊伍（見 §11）。

### 3. 狀態

| 狀態 | 意義 | 公開搜尋可見 |
|---|---|---|
| `RECRUITING` | 招募中（有空位） | 是 |
| `ACTIVE` | 已滿員 | 是 |
| `HIDDEN` | 暫時隱藏（隊長手動，或系統因閒置自動隱藏） | 否 |
| `CLOSED` | 已關閉，唯讀 | 否 |

```
RECRUITING ⇄ ACTIVE        依席位是否全滿自動切換
RECRUITING / ACTIVE → HIDDEN   隊長手動隱藏，或閒置 1 小時自動隱藏
HIDDEN → RECRUITING / ACTIVE   手動隱藏：隊長重新顯示；自動隱藏：任一成員確認仍在
任何未關閉狀態 → CLOSED        隊長解散，或閒置流程最終關閉
CLOSED                       唯讀，不能修改、不能重新顯示
```

- 舊資料中另有 `EXPIRED`／`DISBANDED` 兩種已終止狀態，意義等同 `CLOSED`。
- 隱藏或已關閉的隊伍不會因席位增減而自動變回可見。
- 建立時的初始狀態只看席位：全滿為 `ACTIVE`，否則 `RECRUITING`；與是否為預約隊伍無關。

### 4. 建立隊伍

1. 必須指定隊長角色，且該角色屬於建立者、仍為啟用狀態。
2. 隊伍類型與目標必須相符（§1.1）。
3. 席位：至少 1 格、最多 6 格；人數上限永遠等於席位數。
4. 建立時可把建立者自己的角色預先放進空席位；同一角色不能同時佔兩格；隊長必須佔其中一格。
5. 設定「加入需要密碼」時必須提供密碼；關閉時清除密碼。
6. 「允許未綁 Discord 的參與者」（`allow_quick_login_players`）未指定時預設為允許。
7. 時間：`recruit_until`（招募截止）不得晚於 `active_until`（有效期限）。

#### 4.1 時間欄位

| 欄位 | 預設 |
|---|---|
| `scheduled_at` | 空值代表即時隊伍 |
| `recruit_until` | 現在（預約隊伍為 `scheduled_at`）＋ 1 小時 |
| `active_until` | 現在（預約隊伍為 `scheduled_at`）＋ 24 小時 |

- 申請、接受、席位或隊伍內容變更等成員活動，會把 `recruit_until` 延到「現在＋1 小時」，但不超過 `active_until`。拒絕申請、申請者自行取消**不**延長。
- 修改時間時，明確給的 `recruit_until` 晚於 `active_until` 要拒絕，整次修改不生效；兩者相等合法。只縮短 `active_until` 時，若原本的 `recruit_until` 超出新期限，就截到新期限。
- `recruit_until` 在舊系統存著並隨活動延長，但到期沒有任何效果；新系統**移除這個欄位**，上面與它有關的預設值、延長與截斷規則都不實作（已確認 Q10，刻意變更 C35）。
- 即時公開隊伍不能改成預約隊伍（要改就另建預約隊伍）；預約隊伍可改成「現在」開始。新系統沿用（已確認 Q23，規則見本文 §3）。

### 5. 席位

- 每格可設職業（`job_class`）、等級區間（`min_level`～`max_level`，範圍見 [跨模組欄位範圍](01-system-architecture.md#附錄跨模組欄位範圍)）、是否必要（`is_required`）、備註。
- 隊伍目前人數 = 已佔用的席位數。
- 隊長的席位不能被清空或換人；要結束隊伍就解散。
- 有人佔用的席位不能刪除，要先移出該成員。
- 已有角色或訪客佔用的席位，不能用「編輯席位」清空或換人，必須走踢人／離隊（這樣才會一併釋放活動佔用、處理申請）。沒有對應身分的手動佔位（只標記已佔用）可以直接編輯或由管理者移除。
- 空席位可填入：隊長自己的角色、已在隊伍中的角色，或對此隊伍有待審申請的角色。同一角色不能出現在兩格。
- 新增、修改、刪除席位與整隊編輯，只有隊長可做；公會隊伍另允許該公會的會長／幹部。
- 已關閉的隊伍不能新增、修改、刪除席位或踢人。
- 席位會顯示佔用者的名稱、角色代碼、職業、等級。
- 隊伍、席位、成員任何變動都會讓隊伍版本號（`revision`）加一。

### 6. 申請與加入

#### 6.1 申請

1. 必須指定自己名下、啟用中的角色。
2. 隊伍設定不允許未綁 Discord 的參與者時：只有快速登入、沒有綁 Discord 的帳號不能申請，未登入訪客也不能。
3. 有密碼的隊伍需提供正確密碼；隊長帳號本人免密碼。
4. 可指定偏好席位，但只是偏好，不保證分到該格；指定的席位必須屬於此隊伍。
5. 角色必須至少符合一個目前**存在且空著**的席位（職業、等級全部符合）。不會因為還有容量就自動多開席位。
6. 隊伍需要審核時建立待審申請；不需要審核時立即接受（規則同 §6.2）。

「我的待審申請」列表列出目前帳號所有待審中的申請，每筆附隊伍摘要。

#### 6.2 審核

- 隊長可以審核；公會隊伍另允許會長／幹部。已關閉的隊伍不能審核。
- 接受前重新確認申請角色仍存在、屬於原申請人、仍為啟用。不符合就不能接受，申請維持待審（隊長仍可拒絕、申請人仍可取消；角色重新啟用後可再接受）。
- 接受時從「所有空著且符合條件」的席位挑最合適的一格，優先順序：
  1. 有明確職業要求且符合者，優先於不限職業者
  2. 等級區間較窄者
  3. 必要席位
  4. 席位順序較前者
- 其他原本指向同一格的待審申請，依申請先後重新判斷：還有其他符合的空位就保留待審並改指向該格；沒有就自動取消並通知申請人。
- 拒絕：申請改為已拒絕，不延長招募時間。

#### 6.3 活動排他

- 同一角色同時只能在一個「進行中」的活動。加入進行中的隊伍時佔用該角色；衝突時無法加入。
- 加入未來才開始的預約隊伍不佔用，可以同時排多個預約隊伍。
- 快速隊伍不受此限制，可以同時加入多個快速隊伍。新系統改為快速隊伍也算即時隊伍、互相排他（刻意變更 C37）。
- 被接受（或自動接受）後，取消該帳號在其他隊伍的待審申請，並逐筆通知。
- 離隊、被踢、隊伍關閉時釋放佔用。
- 「被接受後取消其他待審申請」：只有被接受進**即時隊伍**時，才取消該角色在其他即時隊伍（一般與快速都算）的待審申請；預約隊伍的申請不取消（已確認 Q11，刻意變更 C37）。
- 舊系統訪客的佔用在 2 小時後自動失效。新系統**不設這個期限**：訪客與登入玩家相同，佔用到離隊、被踢、隊伍關閉或訪客身分過期為止（已確認 Q24，刻意變更 C46）。

### 7. 離隊與踢人

- 隊長可以踢其他成員；成員可以自己離開。公會隊伍另允許會長／幹部踢人。
- 隊長不能踢自己；隊長要結束隊伍只能解散。
- 移出後重算人數與狀態：可見隊伍有空位就回到 `RECRUITING`；隱藏或已關閉的不會被重新公開。
- 通知：成員被移出（不論被踢或自己離開）通知隊長與隊伍成員；被踢時另外通知被踢者本人。

### 8. 檢視、密碼與遊戲頻道

- 能管理該隊伍的人（隊長、公會隊伍的會長／幹部）看得到隊伍密碼；其他人看不到。
- 非成員查看有密碼的隊伍詳情會被拒絕，需先驗證密碼；驗證密碼不代表成為成員，也不能聊天。
- 例外：訪客對有密碼的隊伍已有待審申請時，可以看到隱藏密碼與頻道後的詳情，狀態標示為「等待審核」，仍不能聊天、看不到頻道。
- 遊戲頻道（`channel`，只能是 1～4 位數字）只給成員與管理者看。快速隊伍例外見 §10。

### 9. 公會限定隊伍

- 只能由該公會成員建立。
- 讀取、修改、刪除、驗證密碼、申請、審核、席位操作、在待審申請列表中出現、收到即時更新，都需要目前仍是該公會成員。公會資訊缺漏或矛盾時一律拒絕。
- 公會會長／幹部可以管理公會底下所有公會隊伍（包含手動建立與配對產生的）；一般成員可查看與申請，自己當隊長的仍可管理。
- 公開隊伍列表永遠不出現公會隊伍。
- 公會隊伍不開放訪客。
- 成員離開或被踢出公會時，從該公會所有**招募中**（`RECRUITING`）公會隊伍移出（已滿員的 `ACTIVE` 隊伍不動）；重算人數；若移出的是隊長，由剩下席位順序最前者接任；沒人了就關閉該隊伍。新系統改為從所有未關閉的公會隊伍移出（刻意變更 C40）。
- 公會列表、配對與行事曆見 [公會業務規則](04-guild.md#附錄公會業務規則)。

### 10. 快速隊伍

- 席位只代表空位開／關與是否佔用，**沒有**職業、等級、必要等加入條件；修改快速隊伍設定時這些條件會被清除。人數上限 = 保留的席位數。
- 建立者是房主（HOST），負責審核、踢人、修改設定、關閉。
- 加入方式：開放、密碼、審核三種。審核制下申請建立待審；接受時同樣重新確認申請角色仍有效（§6.2）。
- 已是成員的人再次加入，視為成功、不重複加入。
- 同一身分可以同時在多個快速隊伍（不受 §6.3 限制）。新系統不沿用，快速隊伍也受排他限制（刻意變更 C37）。
- 有「訪客（visitor）」狀態：進房但尚未成為成員的人。聊天只有房主與已加入的成員能讀、能發；visitor 與待審者不行。
- 遊戲頻道：開放房在進入聊天前就看得到；大廳卡片在房主開啟「卡片顯示頻道」時顯示；密碼房與審核房未公開時一律隱藏。
- 訪客佔位者若同時提供職業與等級，席位顯示比照一般隊伍；只提供其一則只顯示暱稱。這只影響顯示，不影響誰能加入。
- 閒置提醒只發給房主，確認仍在也由房主進行；找不到房主時不提醒，直接關閉（舊原因 `MISSING_CREATOR`）。
- 房內聊天訊息另外推送給可讀聊天的參與者，作為不在房內時的提示。

### 11. 未登入訪客（舊系統行為，新系統見 design/08 C3～C7、C24）

- 只能參與「即時、公開、一般」隊伍；預約隊伍與公會隊伍不開放（訪客身分只有 24 小時，無法承諾未來時間；公會功能本就要求登入）。
- 訪客以暱稱（最多 20 字）、職業、等級作為顯示資料；身分有效 24 小時，不續期，過期後重新建立會得到新身分。
- 訪客可以：建立隊伍並擔任隊長、申請或加入隊伍（訪客與登入者互相申請對方的隊伍都可以）、以隊長身分做所有管理（審核、踢人、關閉、確認仍在、修改不涉及排程的設定）、在參與的隊伍聊天。
- 訪客同樣受活動排他限制；審核制隊伍的待審申請不佔用，接受時才佔用。
- 訪客的通知只即時推送，不保存。
- **登入後認領**：訪客登入後，把訪客名下的隊伍身分改成登入帳號：
  - 訪客是隊長 → 隊長改為登入角色。
  - 訪客是成員 → 席位改為登入角色；角色不符合席位條件時**不移出**，只回報警告。
  - 訪客有待審申請 → 申請人改為登入角色，不需重新申請。
  - 每個隊伍各自判斷，單一隊伍失敗（沒有角色、活動衝突、隊伍已關閉、暫時忙碌、儲存失敗）不影響其他隊伍；重複執行結果相同。
  - 有可重試的失敗時保留訪客身分讓使用者重試；全部完成後才清除訪客身分。

### 12. 整隊編輯與衝突

整隊編輯會送出完整隊伍內容、編輯開始時的版本號，以及每格「開始編輯時看到的狀態」：

- 版本號不同但沒有撞到下列硬衝突：回「版本衝突」，前端可以刷新後（若使用者編輯的內容不受影響）自動重送一次。
- 硬衝突（不能自動覆蓋或重送，需隊長看過最新內容再確認）：
  - 正在修改的席位，期間被新成員佔用
  - 正在修改的席位，期間佔用者換人
  - 打算刪除的席位，期間被新成員佔用
- 有人離開造成席位變空，不算硬衝突。
- 送出時省略某格的佔用者，視為保留現有佔用者；明確清空才會清空。
- 成員可以在席位間移動或互換；隊長身分必須仍在隊伍中，但不必在原本那格（這不是轉移隊長）。
- 同一格（相同席位 ID）不能出現兩次。
- 編輯後不再出現在任何一格的角色視為離隊：取消他在本隊的申請、釋放活動佔用。仍留在隊伍中的角色，原本的加入時間與狀態不變。

### 13. 閒置與自動關閉

| 階段 | 條件 | 結果 |
|---|---|---|
| 第一次提醒 | `RECRUITING`／`ACTIVE` 隊伍閒置 1 小時（預約隊伍：開始時間與最後更新都超過 1 小時） | 自動隱藏；通知隊長、成員與隊伍 |
| 最後提醒 | 自動隱藏後又過 55 分鐘仍無人確認 | 再提醒一次，告知 5 分鐘後關閉 |
| 關閉 | 最後提醒後 5 分鐘仍無人確認 | 關閉並通知 |

- 系統每分鐘檢查一次；總閒置 2 小時關閉。
- 任一現有成員都可以「確認仍在」：自動隱藏的恢復為 `RECRUITING`／`ACTIVE`，手動隱藏的維持隱藏；重新計時。
- 關閉前要以當下狀態再確認一次，不能關掉剛確認仍在的隊伍。
- 重新顯示只能用在隱藏中的隊伍，不能讓已關閉的隊伍復活。
- 提醒按鈕的過期操作（隊伍已不存在、已關閉、你已不是成員）不算錯誤，前端靜默完成即可。

### 14. 解散與關閉

- 隊長可以解散；公會隊伍另允許會長／幹部；管理員可強制關閉任何隊伍。
- 關閉後：釋放所有成員的活動佔用、取消待審申請、通知隊伍與成員。
- 已關閉的隊伍在「我的隊伍」保留 72 小時供查看。

### 15. 列表與搜尋

- 公開搜尋只顯示 `RECRUITING`／`ACTIVE` 的公開隊伍。
- 未指定類型時，搜尋涵蓋所有種類（含快速隊伍），供跨類型以名稱搜尋。
- 狀態篩選不分大小寫、忽略前後空白。
- 「現在」範圍只列真正進行中的活動：即時隊伍未關閉者；預約隊伍已過開始時間且未過有效期限者。
- 目標篩選以顯示名稱比對。
- 「我的隊伍」列出：自己參與且未關閉的隊伍（含隱藏中），以及 72 小時內關閉的隊伍。
- 剛建立或更新的隊伍，必須在搜尋與「我的隊伍」立刻看得到（新系統見 design/08 C17）。

### 16. 參與歷史

- 個人參與歷史以帳號為單位：同一帳號多個角色參加同一隊伍只算一筆；只要曾是隊長，就記為隊長。
- 只顯示最近 30 天內仍有參與的隊伍；依加入時間新到舊排列。離隊或被踢後紀錄保留，之後別人在該隊的活動不會延長已離隊者的顯示期間。
- 內容：隊伍名稱、類型、日期、角色（隊長／成員）、當時人數；不含密碼與訪客身分。
- 隊伍、申請、角色被刪除後歷史仍在；帳號刪除才移除。帳號合併時歷史一起合併（保留最早加入時間、最新摘要、隊長身分）。

### 17. 隊伍聊天

- 只有成員能讀、能發（快速隊伍見 §10）；隊伍關閉後不能再聊天。
- 歷史保留最近 100 則、最長 24 小時。其他聊天規則見 [通知、聊天與即時更新業務規則](05-realtime-notification-chat.md#附錄通知聊天與即時更新業務規則)。

### 18. 已移除或未提供的功能

- 舊 `raid` 功能已移除；Boss 清單仍作為 `BOSS`／`GROUP` 的目標選項。
- 封鎖名單、準備確認（ready-check）雖有程式但從未開放，不屬於現行功能。
- 隊伍攻略小工具（成員共享的計數器等狀態）的規則見 [攻略業務規則](06-supporting-modules.md#附錄攻略業務規則)。
