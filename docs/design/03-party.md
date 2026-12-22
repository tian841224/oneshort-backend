---
description: 隊伍成員、席位、申請、活動排他、公會配對建隊與行事曆、訪客離隊及示範隊伍規則
covers:
  - internal/party/
  - db/queries/party/
  - db/migrations/20261215133656_admin_lists_and_ban_reason.sql
  - internal/app/admin_parties_integration_test.go
  - internal/identity/guest_lifecycle.go
  - db/queries/identity/cleanup.sql
  - db/migrations/20261210090000_party.sql
  - db/migrations/20261212165043_party_settings_changed.sql
  - db/migrations/20261213093930_party_quick_member_password.sql
  - db/migrations/20261213140802_party_leave_count.sql
  - db/migrations/20261213140921_party_chat_access.sql
  - db/migrations/20261213160235_party_lifecycle.sql
  - db/migrations/20261214014600_party_guest_activity.sql
  - db/migrations/20261214015000_demo_parties.sql
  - db/migrations/party_chat_integration_test.go
  - db/migrations/guest_activity_integration_test.go
  - db/migrations/demo_parties_integration_test.go
  - db/migrations/20261214061929_guild_party_indexes.sql
  - db/migrations/20261215072858_guild_match_runs.sql
  - db/migrations/20261217090000_party_visitor_chat.sql
  - db/migrations/20261217133000_party_join_mode_exclusive.sql
  - db/migrations/20261217145000_party_slot_is_open.sql
  - db/migrations/20261220130000_history_retention_indexes.sql
  - internal/app/party_guild_read_integration_test.go
  - internal/app/party_guild_write_integration_test.go
  - internal/app/party_guild_lifecycle_integration_test.go
---

# 03 — 隊伍（party 模組）

業務規則基準：本文[附錄](#附錄隊伍業務規則)、[design/01 附錄的欄位範圍](01-system-architecture.md#附錄跨模組欄位範圍)。

## 1. 一種隊伍，屬性組合

| 屬性 | 值 | 說明 |
|---|---|---|
| `kind` | `STANDARD`／`QUICK` | QUICK = 快速隊伍：席位只有開關與佔用，沒有職業／等級條件 |
| `scope` | `PUBLIC`／`GUILD` | GUILD 必須有 `guild_id`，只有公會成員可見 |
| `timing` | `IMMEDIATE`／`SCHEDULED` | SCHEDULED 必須有 `scheduled_at` |
| `type` | `BOSS`／`GROUP`／`TRAINING` | 決定目標參照 |
| `requires_password`、`requires_approval`、`allow_unlinked` | bool | 加入規則；密碼與審核不可同時為 true（C157） |

### 1.1 PartyPolicy（`internal/party/domain/policy.go`，純函式）

所有「因種類而異」的規則都只能寫在這裡，用例與 handler 不得自行判斷 `kind`／`scope`／`timing`。依 [framework/03 §1.1](../framework/03-module-anatomy.md) 將隊伍聚合與 PartyPolicy 放在 `internal/party/domain/`。聚合欄位不匯出，只能透過 `domain.New` 與聚合方法改變。狀態由席位佔用推導，手動建隊時隊長佔第一格，公會配對建隊則保留核定席位。即時隊伍的成員佔用活動排他。

| 規則 | 推導 |
|---|---|
| 是否允許訪客參與 | `scope=PUBLIC && timing=IMMEDIATE` |
| 訪客能否建立 | 同上，且 `guild_id` 為空 |
| 席位可否設職業／等級條件 | `kind=STANDARD`（一般房不採用 `is_required`，公會配對另見附錄 §4.2，C158） |
| 可否依配對名單建隊 | `kind=STANDARD && scope=GUILD && timing=SCHEDULED`，限指定 catalog BOSS，無密碼、免審核 |
| 加入是否佔用活動排他 | `timing=IMMEDIATE`：一般與快速隊伍都算，同帳號只能佔用一支即時隊伍，同隊可多角色（C71）。預約隊伍一律不佔用、也不受限制 |
| 是否能進房看房（visitor） | `scope=PUBLIC`，含一般與快速隊伍。看房者須另符合 §14.3 才能收發隊聊 |
| 被踢次數上限 | 所有種類：同一帳號在同一隊被踢滿 3 次後，不能再申請或加入這一隊；公開隊伍也不能再進房（已確認 Q13）。這條規則不因種類而異，列在這裡是為了集中管理 |
| 玩家主動加入既有隊伍 | 免審核的開放房與密碼房（含 STANDARD 與 QUICK）皆可經 `POST /parties/{id}/members` 直接加入並選填 `slot_id`（C158）；審核房走 `POST /parties/{id}/applications`（對審核房呼叫直接加入回 409 `PARTY_JOIN_METHOD_INVALID`）。STANDARD 免審核時仍保留 `POST /parties/{id}/applications` 同交易自動接受 |
| 誰能管理（審核、踢人、改設定、關閉） | 隊長；`scope=GUILD` 時加上公會 LEADER／OFFICER；管理員只能強制關閉 |
| 誰能確認仍在（liveness） | STANDARD：任何成員；QUICK：只有隊長 |
| 頻道（`channel`）對誰可見 | 詳情依 C66，公開卡片及篩選結果依 §15（C159） |
| 可否改即時／預約 | IMMEDIATE → SCHEDULED 不行；SCHEDULED → IMMEDIATE 可以，等於「改成現在開始」（已確認 Q23），規則見 §3 |

### 1.2 隊伍分類

| 隊伍 | 分類 |
|---|---|
| 一般公開即時隊伍 | `STANDARD / PUBLIC / IMMEDIATE` |
| 一般公開預約隊伍 | `STANDARD / PUBLIC / SCHEDULED` |
| 手動建立公會隊伍 | `STANDARD / GUILD / SCHEDULED 或 IMMEDIATE` |
| 公會配對建隊 | `STANDARD / GUILD / SCHEDULED`，`type=BOSS` |
| 快速隊伍 | `QUICK / PUBLIC / IMMEDIATE` |
| 訪客建立的隊伍 | 以上兩種之一，隊長是訪客帳號的角色 |

### 1.3 PartyPolicy 規則矩陣

欄位是 §1.2 的分類；「—」表示不適用。`PartyPolicy` 的表格測試以這張表為預期值。

| 規則 | 一般公開即時 | 一般公開預約 | 公會（即時或預約） | 快速 |
|---|---|---|---|---|
| 開放訪客參與、訪客可建立 | 是（訪客建立時 `guild_id` 為空） | 否 | 否 | 是 |
| 席位可設職業、等級 | 是（不採用 `is_required`，C158） | 是（不採用 `is_required`，C158） | 是（配對建隊另保留必要職業） | 否（建立與修改時清除） |
| 加入佔用活動排他（`exclusive`） | 是 | 否 | 是（即時）／否（預約） | 是 |
| 入隊方式 | 免審核可直接加入或申請自動接受；需審核走申請 | 同左 | 同左 | 免審核直接加入；需審核走申請 |
| 有 visitor | 是 | 是 | 否 | 是 |
| 被踢次數上限 3 | 是（同時禁止進房） | 同左 | 是 | 是（同時禁止進房） |
| 誰能管理（審核、踢人、改設定、關閉） | 隊長 | 隊長 | 隊長、公會會長與幹部 | 隊長（房主） |
| 誰能確認仍在 | 任何成員 | 任何成員 | 任何成員 | 只有隊長 |
| 閒置提醒對象 | 隊長、成員、隊伍房間 | 同左 | 同左 | 只有隊長 |
| 頻道（`channel`）可見 | 詳情限成員與管理者。開放房卡片依 §15 | 同左 | 限成員與管理者 | 成員與管理者。開放房詳情公開，卡片依 §15 |
| 預約改即時 | — | 可（§3） | 可（§3） | — |
| 即時改預約 | 否 | — | 否 | 否 |
| 出現在公開列表 | 是 | 是 | 否（只出現在公會列表） | 是 |

手動建立公會隊伍可選即時或預約。配對建隊一律預約，建隊時直接依名單入席，後續加入空席依上表走申請。訪客不能參與任何 `scope=GUILD` 或 `timing=SCHEDULED` 的隊伍。

## 2. 資料表（schema `party`）

| 表 | 主要欄位 | 約束與說明 |
|---|---|---|
| `parties` | `id`, `kind`, `scope`, `guild_id`, `generated_by_match_run_id`, `timing`, `scheduled_at`, `type`, `target_raid_id`, `target_map_id`, `target_custom_name`, `title`, `note`, `channel`, `requires_password`, `password_ciphertext`, `requires_approval`, `allow_unlinked`, `show_channel_on_card`, `status`, `hidden_reason`, `idle_stage`, `last_activity_at`, `active_until`, `close_reason`, `closed_at`, `revision`, `created_at`, `updated_at` | CHECK 檢查種類組合、目標欄位與 `type` 一致（三擇一）、`password_ciphertext` 與 `requires_password` 一致、狀態與 `hidden_reason`／`idle_stage`／`close_reason` 一致。`parties_match_scope_ck` 限制只有 `scope=GUILD` 可以記錄配對來源。手動建隊的來源為 NULL。保留舊欄位 `show_channel_on_card`，新增資料寫入 false，查詢及設定不使用其值。不設 `recruit_until`（已確認 Q10，C35） |
| `party_slots` | `id`, `party_id`, `slot_order`, `job_class_ids smallint[]`（職業 OR 條件，空陣列代表不限）, `min_level`, `max_level`, `is_required`, `is_open`, `note` | `UNIQUE(party_id, slot_order) DEFERRABLE INITIALLY DEFERRED`；`slot_order` 1–6（每隊最多 6 格）；`is_open` 控制未佔用席位的招募開關（C158）；`UNIQUE(id, party_id)` 讓成員與申請的複合外鍵保證席位屬於同一支隊伍 |
| `party_members` | `id`, `party_id`, `slot_id`（歷史成員可為 NULL）, `character_id`（NULL = 手動佔位）, `role`（`LEADER`／`MEMBER`）, `exclusive`, `quick_password_verified`（只有在隊角色可以保留有效的入隊密碼驗證）, `placeholder_label`（1–20 字元，只有手動佔位有）, `joined_at`, `chat_after_id`, `left_at`, `leave_reason`, `member_count_at_leave`, `left_revision`（見 §7） | 見下方索引；**不刪除，只結束**（整隊關閉滿 7 天後隨隊刪除，C174）；手動佔位不佔用活動排他、隊長必須是真實角色、在隊的成員一定有席位 |
| `party_applications` | `id`, `party_id`, `character_id`, `preferred_slot_id`, `status`, `cancel_reason`, `created_at`, `decided_at`, `decided_by`（審核者的 `character_id`，系統自動接受或取消時為 NULL；外鍵 `ON DELETE SET NULL`） | `UNIQUE(party_id, character_id) WHERE status='PENDING'`；沒有申請訊息欄位（文件未定義申請訊息的規則）；`cancel_reason`：`APPLICANT`、`ACCEPTED_ELSEWHERE`、`NO_COMPATIBLE_SLOT`、`PARTY_CLOSED`、`REMOVED_BY_EDIT`、`GUILD_LEFT`、`GUEST_EXPIRED`、`SETTINGS_CHANGED`，只有 `CANCELLED` 才有 |
| `party_visitors` | `party_id`, `character_id`, `password_verified`, `entered_at`, `chat_after_id` | 公開隊伍的看房者；`chat_after_id` 為隊聊起點，空值代表沒有隊聊資格（§14.3）；`PRIMARY KEY(party_id, character_id)` |
| `party_password_grants` | `party_id`, `account_id`, `granted_at`, `expires_at` | 密碼驗證成功後的短效檢視授權（見 §9）；`PRIMARY KEY(party_id, account_id)`；`account_id` → `identity.accounts(id)` `ON DELETE CASCADE` |
| `demo_parties` | `sample`, `party_id` | `sample` 為主鍵，限 `QUICK`、`SCHEDULED`。`party_id` 唯一，參照 `parties(id) ON DELETE CASCADE`。依記錄辨識示範隊伍，改名或隱藏仍保留 |

`party.guest_activity_v` 從 `identity.character_profiles_v` 篩選 `account_kind='GUEST'`，以 `UNION ALL` 彙整未結束的成員、待審申請、看房紀錄和密碼檢視授權。同一帳號與隊伍可能重複出現。公開欄位與清除條件見 §5。

`party.member_periods_v` 是隊伍模組內部的唯讀檢視。詳情、我的隊伍、公會列表和個人歷史共用同一份參與期間。已結束的席位保留實際離隊時間與原因。關團後仍未結束的舊席位，若在關團時已加入，讀取時以 `closed_at` 為離隊時間、`PARTY_CLOSED` 為原因。晚於關團才加入的未結束席位不列入。此檢視不改寫成員資料。

關鍵索引與約束：

| 名稱 | 定義 | 目的 |
|---|---|---|
| 席位佔用唯一 | `EXCLUDE (slot_id WITH =) WHERE (left_at IS NULL) DEFERRABLE INITIALLY DEFERRED` | 一格一人；可延遲到 commit，整包編輯的換格／交換不需要暫存順序 |
| 同隊角色唯一 | `UNIQUE(party_id, character_id) WHERE left_at IS NULL AND character_id IS NOT NULL` | 同一角色不能佔兩格 |
| **活動排他** | `UNIQUE(character_id) WHERE left_at IS NULL AND exclusive` | 這個索引限制單一角色。跨角色另以帳號鎖及成員查詢保證同隊，見 [ADR-DRAFT-19](../adr/ADR-DRAFT-19-account-party-exclusivity.md) |
| 每隊一位隊長 | `UNIQUE(party_id) WHERE role='LEADER' AND left_at IS NULL` | |
| 公開列表 | `ListPublicParties` 使用 `parties_public_list_idx (created_at DESC, id DESC)`，限 `scope='PUBLIC'` 且為`RECRUITING` 或 `ACTIVE` | 依 `(created_at, id)` 游標分頁，固定條件可使用部分索引。`ListPublicPartySlots` 批次讀取這一頁的席位和在隊角色，依隊伍及席位順序排列 |
| 個人與公會列表 | `ListMemberParties` 分別從角色的在隊紀錄、指定公會選出候選隊伍，共用卡片與篩選。公會列表有 `(guild_id, created_at DESC, id DESC)` 與 `(guild_id, status, created_at DESC, id DESC)` 部分索引 | `guild_id` 非空才納入索引。公會卡片另用 `ListGuildPartySlots` 一次批次取得這一頁的席位 |
| 公會配對與行事曆 | `parties_guild_boss_schedule_idx (guild_id, scheduled_at, id)` | 只索引 `GUILD`、`SCHEDULED`、`BOSS` 且狀態為 `RECRUITING` 或 `ACTIVE` 的隊伍，依公會與開打時間範圍查詢 |
| 關團清理 | `parties_closed_at_idx (closed_at, id) WHERE status = 'CLOSED'` | 每日 `party.closed-retention` 依關團時間分批找出滿 7 天的隊伍（C174） |
| 配對來源 | `parties_match_run_id_uq UNIQUE (generated_by_match_run_id, id)` | 供公會的隊伍對照表參照。批次 ID 放在索引首欄，亦支援按來源批次檢查哪些隊伍仍在引用 |
| 閒置掃描 | `parties_lifecycle_idx (status, last_activity_at, id)`，涵蓋公開、公會的`RECRUITING`、`ACTIVE`與閒置隱藏隊伍 | 依狀態、活動時間與 ID 分批讀取，排除手動隱藏及已關閉隊伍 |
| 角色外鍵 | `party_members(character_id)`、`party_applications(character_id)`、`party_visitors(character_id)`、`party_password_grants(account_id)`、`party_applications(decided_by) WHERE decided_by IS NOT NULL` | `ON DELETE CASCADE`／`SET NULL` 外鍵與參與歷史查詢（framework/04 §3） |
| 席位唯一 | `UNIQUE(party_id, slot_order)` 為可延遲約束；`EXCLUDE USING btree (slot_id WITH =)` | 一格一人的排除約束必須指定 `USING btree`，因為不使用 GiST 擴充 |

外鍵與刪除行為：
- `party_members.character_id`、`party_applications.character_id`、`party_visitors.character_id` → `identity.characters(id)` `ON DELETE CASCADE`（只有訪客清除會真的刪角色；會員角色是軟刪除）。
- `target_raid_id` → `catalog.raid_targets(id)`、`target_map_id` → `catalog.maps(id)`。
- `guild_id` → `guild.guilds(id)`，`ON DELETE RESTRICT`（公會只軟刪除）。
- `parties_generated_by_match_run_id_fk` 將 `(guild_id, generated_by_match_run_id)` 對應到 `guild.guild_match_runs(guild_id, id)`，`ON DELETE RESTRICT`。手動隊伍的來源批次為 NULL。配對建隊只能引用同公會的批次。
- `guild_match_run_parties_party_id_fk` 將 `guild.guild_match_run_parties(party_id, run_id)` 對應到 `party.parties(id, generated_by_match_run_id)`，`ON DELETE RESTRICT`。生成紀錄只能列入該批次實際建立的隊伍，排除手動隊伍和其他批次的隊伍。這兩項跨模組複合外鍵為 ADR-DRAFT-25 核定的例外。

## 3. 聚合與狀態機

聚合根 `domain.Party` 包含：隊伍欄位、`Slots`、目前成員（`left_at IS NULL`）。公開隊伍的看房資格和申請另外查詢（審核、申請及可能改變資格的操作需要）。

```text
 建立 ── 有開放空位 ──► RECRUITING
 建立 ── 無開放空位 ──► ACTIVE
 RECRUITING ⇄ ACTIVE ── 隨開放空位增減切換
 RECRUITING/ACTIVE ── 管理者手動隱藏 ──► HIDDEN(hidden_reason=MANUAL)
 RECRUITING/ACTIVE ── 閒置 1 小時 ───► HIDDEN(hidden_reason=IDLE, idle_stage=WARNED)
 HIDDEN(IDLE) ── 有活動或有權者確認仍在（見 §1.1）──► RECRUITING/ACTIVE
 HIDDEN(MANUAL) ── 管理者取消隱藏 ────► RECRUITING/ACTIVE
 HIDDEN(IDLE, WARNED) ── 總閒置達 115 分鐘 ─► idle_stage=FINAL_WARNED（最後提醒）
 HIDDEN(IDLE, FINAL_WARNED) ── 總閒置達 120 分鐘且最後提醒至少 5 分鐘 ─► CLOSED(IDLE_TIMEOUT)
 任何非 CLOSED ── 隊伍管理者解散／管理員／公會解散／隊長失去參與資格且無人接任 ─► CLOSED
 CLOSED：唯讀，不可恢復
```

- 活動後由 `domain.AfterActivity` 依是否還有開放空位重算狀態。若因閒置隱藏，名單、席位、隊長或設定變動都會恢復公開並重新計時。手動隱藏須由隊長或該公會的會長、幹部明確取消。關團後維持唯讀（C77、C78、C90）。
- `close_reason` 支援 `LEADER_CLOSED`、`IDLE_TIMEOUT`、`LEADER_EXPIRED`（訪客隊長結束身分且無人接任，或快速隊伍閒置時找不到房主）、`ADMIN`、`GUILD_DISBANDED`、`EMPTY`（公會隊伍移出隊長後無人接任）。
- `leave_reason` 使用 `LEFT`、`KICKED`、`GUEST_EXPIRED`、`GUILD_LEFT`、`PARTY_CLOSED`、`REMOVED_BY_EDIT`。資料庫保留 `MERGE_CONFLICT` 供讀取歷史紀錄，不再寫入。
- 隊伍關閉時，仍在的角色和手動佔位一起寫入 `left_at` 與 `leave_reason=PARTY_CLOSED`，保留 `slot_id` 供唯讀查詢。真實角色另記離隊版本與含手動佔位的關團人數。清除密碼驗證、看房紀錄與隊聊，解除活動排他。待審申請改為 `CANCELLED`，原因為 `PARTY_CLOSED`。
- **`active_until`** 只用於列表的「進行中／即將開始」篩選，**不會**因到期而關閉隊伍。手動建隊預設為開始時間（即時隊伍為建立時間）加 24 小時，公會配對建隊為 `scheduled_at` 加 2 小時。兩者都能用 PATCH 調整（已確認 Q10、Q16）。
- **`timing` 只能從預約改成即時**（已確認 Q23）：PATCH 把 `scheduled_at` 改成「現在」或清空時，隊伍變成即時隊伍，開始時間 = 修改當下。客戶端送出的現在時間抵達時已稍微過去，因此伺服器收到的 `scheduled_at` 落在 [修改當下 − 1 分鐘, 修改當下] 都視為「現在」；更早的時間回 400。即時改預約一律拒絕（要改就另建預約隊伍）。
  - 變成即時後，所有現任成員開始佔用活動排他（`exclusive=true`）。任一成員的帳號已有角色在其他即時隊伍時，整次修改回 409 `PARTY_ACTIVITY_CONFLICT`，隊伍不變。
  - 成功時，比照「被接受進即時隊伍」：取消這些帳號所有角色在其他即時隊伍的待審申請並通知。本隊待審者中，已佔用其他即時隊伍的帳號也會被自動取消申請。
  - 公開隊伍變成即時後，依 §1.1 推導開放訪客參與；閒置計時從修改當下開始。
- **閒置計時**（已確認 Q9）：
  - 最後活動時間 = max(`last_activity_at`, 該隊最後一則聊天的時間)。
  - 計時起點：即時隊伍 = 最後活動時間；預約隊伍 = max(最後活動時間, `scheduled_at`)，開始時間還沒到不計時。
  - 會更新 `last_activity_at` 的操作：建立、改設定或席位（PATCH、PUT、席位增刪改）、申請、接受、加入、離隊、踢人、隊長交接、確認仍在。不更新：拒絕申請、申請人自行取消、visitor 進房。
  - **聊天也算活動，但發聊天時不寫隊伍資料**：`party.lifecycle-sweep` 判斷閒置時，從 `messaging.party_chat_activity_v` 讀該隊最後一則聊天的時間。發言鎖定目前角色及在隊或看房者的隊聊資格，公會隊伍在兩者之間先鎖定會員資格，不更新隊伍版本，也不取得隊伍列的鎖；掃描只對「依 `last_activity_at` 已到門檻」的候選隊伍多做一次索引查詢。掃描發現有較新的聊天時，把 `last_activity_at` 補成該訊息時間（每隊每個閒置週期最多寫一次），公開中的隊伍會等到下一次滿一小時才再查。已隱藏的隊伍每分鐘以索引檢查有無新訊息。
  - 所有隊員與有隊聊資格的看房者發言都算活動，含快速隊伍的非房主。掃描判斷前先等已取得發言資格的成員與看房者提交訊息。掃描發現閒置提醒後有新訊息時，清掉舊提醒並按最後發言時間重新計時。若掃描延誤到再次達到提醒時間，直接發出新一輪適用的提醒（C80）。
  - 手動隱藏暫停計時。取消隱藏視同確認仍在。只有公開中的隊伍能手動隱藏，閒置隱藏時須先恢復公開（C78）。
  - 閒置 60 分鐘時隱藏、第一次提醒，115 分鐘時最後提醒。延遲到 115 分鐘以上仍未提醒的隊伍直接進最後提醒，不補第一則。即使已超過 2 小時仍要先提醒（C79）。
  - 送出最後提醒的交易在通知寫入後取得時鐘，將 `updated_at` 作為 5 分鐘起點。`FINAL_WARNED` 期間若有活動就結束該階段，單純重掃不改時間。必須總閒置達 120 分鐘，且最後提醒已滿 5 分鐘，才能關團。

### 3.1 公開隊伍的看房與入隊（Q13、C156–C158）

| 動作 | 結果 |
|---|---|
| 主動進房（`EnterQuickParty`） | 一般與快速隊伍均可看房，密碼房須驗證。看房與隊聊資格見 §14 |
| 直接加入（不必先點進來） | 有密碼時要輸入；同帳號已在本房驗過密碼且仍有效時免輸 |
| 申請（需審核的隊伍） | 待審期間不取得看房或隊聊資格 |
| 被拒絕 | 「被拒」；再點進來回到 visitor，可以再申請 |
| 自己取消申請、自己離隊 | 符合 §14.4 時恢復看房。主動離隊後仍在可聊天的房間內就繼續隊聊，審核房看房者無隊聊資格。隊長不能離隊，要結束請解散 |
| 被踢 | 「被拒」，可以再點進來、再加入；同一帳號在這一隊被踢滿 3 次後，進房、申請、加入一律回 403 `PARTY_KICK_LIMIT_REACHED`（一般隊伍同樣有這個上限，見 §1.1） |
| 訪客登出、過期或登入既有會員 | 只清除該訪客的看房紀錄與密碼驗證。其餘帳號在未關閉的房間仍可沿用原驗證 |
| 關團 | 清除全房的看房紀錄與密碼驗證 |

- 「被拒」不另存狀態：由該角色在本隊最近一筆申請是 `REJECTED`、或最近一筆成員紀錄是 `leave_reason=KICKED` 推導。
- 被踢次數 = 該帳號所有角色在本隊 `leave_reason=KICKED` 的成員紀錄數（開著的隊伍不刪除成員紀錄，所以不需要新的欄位或表；整隊關閉滿 7 天後隨隊刪除，屆時不再需要踢出次數，C174）。訪客清除 cookie 換新身分可以繞過，這是拋棄式訪客的固有限制。
- 「關閉席位招募」= 將未佔用席位的 `is_open` 設為 `false`，保留席位順序與條件而不刪除席位（C158）；若要減少總席位數則另行刪除空席位。

### 3.2 離隊與關閉原因對照：事件與收件者

站內通知的收件規則（C160）見 [design/05 §3](05-realtime-notification-chat.md#3-通知)。影響列表時，在同一交易寫入 `parties.changed`，公開隊伍送 `parties:public`，公會隊伍只送 `guild:{id}`。進入或離開隱藏時更新列表，維持隱藏時不更新。隱藏轉關團只更新公會的關閉歷史列表。帳號失去最後一個角色的隊聊資格時撤銷隊聊訂閱，失去狀態檢視資格時也撤銷隊伍房間。各原因的收件者如下。

**`leave_reason`**

| 原因 | 事件（房間） | 個人通知 | 備註 |
|---|---|---|---|
| `LEFT` | `party.member_left`（隊伍房間） | 隊長：`party.member_left` | 公開隊伍主動離隊後依條件恢復看房，沿用仍有效的密碼驗證（§14） |
| `KICKED` | `party.member_left`（隊伍房間） | 隊長：`party.member_left`；被踢者：`party.member_kicked` | 被踢次數寫入成員紀錄，不另存 |
| `GUEST_EXPIRED` | `party.member_left`（隊伍房間） | 原隊長仍在隊時收到 `party.member_left`。訪客與接任者不另收通知 | 訪客隊長離開時由席位最前的其他玩家接任，略過手動佔位。無人可接時改走 `LEADER_EXPIRED` 關團（C85） |
| `GUILD_LEFT` | `party.member_left` 與更新或關團事件 | 仍在隊的原隊長收到 `party.member_left`。離會者由公會模組送 `guild.member_left` | 移除同帳號所有角色，原隊長離會時依席位順序交給其他玩家。接任只透過隊伍更新告知，無人接任用 `EMPTY` 關團（C92） |
| `PARTY_CLOSED` | 不送 `party.member_left`，只送 `party.closed` | 見下表 | 所有仍在的成員同交易寫入 |
| `REMOVED_BY_EDIT` | `party.member_left`（隊伍房間） | 隊長收到 `party.member_left`，被移出玩家必收 `party.member_removed` | 同帳號只通知一次。隊長移出自己的分身不通知自己，手動佔位不送離隊事件與通知，不計入被踢次數 |

**`close_reason`**（皆送 `party.closed`，`data.close_reason` 帶原因；同交易取消待審申請並對申請人送 `party.application_auto_cancelled`）

| 原因 | 事件（房間） | 個人通知收件者 | 備註 |
|---|---|---|---|
| `LEADER_CLOSED` | `party.closed`（隊伍房間） | 關團當下在隊的帳號，排除實際操作者 | 公會會長或幹部代為關團時也通知隊長 |
| `IDLE_TIMEOUT` | `party.closed`（隊伍房間） | 隊長與成員；QUICK 只有隊長 | 閒置提醒本身見 `party.idle_warning` |
| `LEADER_EXPIRED` | `party.closed`（隊伍房間） | 其餘成員，正在結束身分的訪客沒有通知 | 訪客隊長結束身分且無人接任，或快速隊伍閒置時找不到房主 |
| `ADMIN` | `party.closed`（隊伍房間） | 所有在隊帳號，含在隊的管理員 | 每帳號一則，操作者角色為 `null`（C133） |
| `GUILD_DISBANDED` | `party.closed`（隊伍房間） | 隊長與成員 | 公會模組同時送 `guild.disbanded` |
| `EMPTY` | `party.closed`（隊伍房間） | 其餘仍受影響的成員（若有）；沒有成員時不送 | 公會隊伍移出隊長後無人接任 |

`close_reason` 沒有 `EXPIRED`：`active_until` 只用於列表篩選，不會關閉隊伍（§3）。

## 4. 用例清單（`internal/party`，依功能群組分檔）

**上鎖順序（所有寫入用例共用）**，依 [01 §6](01-system-architecture.md#6-全域鎖順序防死鎖的唯一規則)：

1. 無鎖讀出隊伍的 `scope`、`guild_id`（建立後不會改變）與需要上鎖的角色、隊伍集合。
2. `identity.LockCharacterForAction`／`identity.LockCharacters`（角色，依 id 升序）。
3. `scope=GUILD` 時：`guild.LockMemberRole` 先對有效公會取 `FOR SHARE`，再共用鎖定成員列。對象是**操作者**（判斷會長／幹部或會員資格），以及需要「目前仍是公會成員」的**申請人或被加入者**（[附錄](#附錄隊伍業務規則) §9）；多個帳號時依帳號 ID 升序。公會已停用或不是成員 → 依 [framework/07 §1](../framework/07-security.md#1-授權的三層) 回 404。
   - 全站管理員強制關團時不要求公會會員資格。公會隊伍仍先透過 `guild.LockMemberRole` 取得有效公會的 `FOR SHARE` 鎖，不指定成員。如此一來，關團與幹部異動會依序執行，訂閱撤銷對象以關團時的幹部名單為準。
4. 鎖隊伍（集合時依 id 升序、單一語句）。
5. 重讀並驗證第 1 步的前提，再授權與執行。

下表只寫各用例特有的步驟；沒寫出來的鎖一律照上面順序插入。本文的 `identity.LockCharacterForAction`／`GetCharacterForAction` 是簡稱：3.2 實作為 `identity.LockOwnedCharacter(ctx, tx, principal, characterID)`——鎖帳號並重驗 session、鎖定名下指定的角色，回傳角色資料與**最新的**帳號身分（用最新身分授權）；別人的或不存在的角色回 `IDENTITY_CHARACTER_NOT_FOUND`，已停用的回 `IDENTITY_CHARACTER_UNAVAILABLE`。之後需要「操作者的角色」的用例沿用它。

| 用例 | 交易內步驟摘要 |
|---|---|
| `CreateParty` | 交易外：`domain.New` 驗證輸入並建聚合、檢查 catalog 參照（目標、職業）、加密密碼 → 交易內：`identity.LockOwnedCharacters`（只鎖一次帳號並重驗 session，將隊長與同行角色去重後，以單一 SQL 依角色 ID 升序 `FOR UPDATE`，檢查皆屬本人且未停用）→ 用最新身分授權（訪客只能建公開即時隊伍）→ 公會隊伍呼叫 `guild.LockMemberRole` → 即時隊伍先檢查帳號佔用，鎖住其他即時隊伍並取消本帳號的待審申請 → 存隊伍、席位、隊長與同行成員 → outbox（`parties.changed`）→ 在同一交易內以建立者最新身分組出詳情，提交成功才回傳 |
| `CreateGuildParties` | 沿用 `guild` 已鎖定名冊及驗證資格的交易 → `domain.New` 依配對名單驗證隊長、席位與成員 → 所有隊伍的配對來源、席位與初始成員各以一道語句批次寫入（新隊伍提交前無人看得到、也沒有聊天，不必鎖聊天發言者）→ 每隊一筆 `parties.changed` 合併成一次 outbox 寫入，只通知所屬公會房間，交易內資料庫來回次數不隨隊伍數成長。`guild` 在同一交易記錄生成結果及配對通知，任一步驟失敗一併回滾 |
| `UpdateParty`（PATCH） | （GUILD 時 `guild.LockMemberRole`）→ 鎖隊伍 → 授權 → domain 套用部分欄位（時間窗口規則同附錄）→ 存。**預約改即時**時，先無鎖確認管理資格、讀取本隊成員與待審者和成員帳號在其他即時隊伍的 PENDING → `identity.LockSessionWithAccounts` 鎖住所有相關帳號 → `identity.LockCharacters` 鎖住在隊角色 →（GUILD 時 `guild.LockMemberRole`，必須在角色之後）→ 單一語句依 id 升序鎖住本隊與那些即時隊伍 → 重讀確認角色與帳號歸屬、待審人和隊伍集合不變（變了回 409 `PARTY_CONCURRENT_CHANGE`）→ 設 `exclusive` → 取消其他即時隊伍的 PENDING（規則見 §3） |
| `ReplaceParty`（PUT，編輯隊伍） | 重驗 session、預查管理權 → 讀取在隊角色 ID，依序透過 `identity.LockCharacters` 鎖定 → 鎖隊伍並重驗管理權 → 比對版本與原名單 → domain 規劃席位、成員、手動佔位與離隊 → 寫入並依最終空位重判待審申請 → 刪格、更新版本、通知。詳見本文 §13 |
| `CloseParty` | 重驗 session → 公會隊伍先鎖公會及成員 → 鎖隊伍 → 確認隊長或公會管理權 → `closeLockedParty` 在同一交易變更狀態、清除看房、結束席位、呼叫 `messaging.DeletePartiesChat`、刪除檢視授權、取消申請、寫入通知與撤銷事件。閒置、找不到房主與無人接任也共用此流程；`closeLockedParty` 以單一元素呼叫 `closeLockedParties`，公會解散一次傳入所有隊伍，以 `party_id = ANY(...)` 完成上述步驟並把通知與事件合併成一次寫入 |
| `JoinParty`（OPEN／PASSWORD 直接加入，含 STANDARD 與 QUICK，支援選填 `slot_id`） | `identity.LockOwnedCharacter` → 依 id 鎖定受影響隊伍 → 驗被踢次數上限、密碼（或 `party_password_grants`／進房授權）、排他、目標或自動席位相容 → 指派席位 → 存 |
| `EnterQuickParty`（公開一般與快速隊伍） | `identity.LockOwnedCharacter` → 鎖隊伍 → 檢查被踢次數上限 → 依同帳號在本房的驗證決定是否驗密碼 → 寫入看房紀錄（§14） |
| `LeaveParty` | 鎖帳號、角色和隊伍 → 隊長不能離隊（409，要結束請解散）→ 公開隊伍依條件恢復看房資格並結束成員資格（§14）→ 存 |
| `KickMember` | 鎖 → 授權（不能踢隊長）→ 結束成員或結束手動佔位 → 存 |
| `Apply` | 交易外：無鎖讀隊伍、驗入隊方式、免審核且即時時算出受影響隊伍集合、產生申請與成員 ID、需要驗密碼時預扣限流額度 → 交易內：`identity.LockOwnedCharacter`（申請角色）→ 單一語句依 id 升序鎖住隊伍集合 → 重驗隊伍設定未變與資格（訪客、`allow_unlinked`） → 比對密碼 → 驗未在隊、至少一個相容空位 → 建 PENDING（即時隊伍的審核制申請如有帳號佔用衝突，直接改為 CANCELLED。申請與接受都檢查帳號的被踢次數）；免審核時在同一交易內接著執行下列 accept 步驟 |
| `ReviewApplication` | 無鎖讀申請，算出受影響隊伍集合（本隊，接受加入即時隊伍時另含申請人帳號有 PENDING 的其他即時隊伍）→ `identity.LockSessionWithAccounts`（接受時鎖審核者與申請人，拒絕只鎖審核者）→ `identity.LockCharacters`（共享鎖定申請角色，舊訪客角色已移除時仍繼續重讀申請）→ 公會隊伍用 `guild.LockMemberRole` 鎖定審核者職務，只有接受時才另鎖申請人並確認其仍為公會成員 → 單一語句依 id 升序鎖住整個集合 → 重驗管理權 → 重讀確認申請人與角色歸屬、PENDING 及隊伍集合（變大回 409 `PARTY_CONCURRENT_CHANGE`）→ 接受時檢查帳號活動衝突，無衝突則依附錄規則選最佳席位、建立成員、取消其他隊伍的 PENDING 並重新安排指向同一格的其他 PENDING。拒絕時改為 REJECTED |
| `CancelApplication` | `identity.LockSession` → `identity.LockCharacterShared` 鎖申請角色 → 鎖隊伍 → 驗申請屬於本隊且是申請人本人 → CANCELLED（`APPLICANT`），公開隊伍依 §14.4 恢復看房狀態 |
| `AddSlot`／`UpdateSlot`／`DeleteSlot` | 放入本人角色時先鎖定帳號、角色與受影響的隊伍集合，其他情況鎖定帳號與本隊 → 授權 → 驗證席位條件與佔用 → 存 → 重判待審申請 |
| `ConfirmLiveness` | 在交易內重驗 session、鎖隊伍，依帳號重驗成員與隊長身分。一般隊伍所有成員、快速隊伍房主可確認。清 `idle_stage`、恢復閒置隱藏、更新 `last_activity_at` 和版本。手動隱藏維持隱藏 |
| `VerifyPassword` | `identity.LockSession` 重驗帳號與 session → 公會隊伍先鎖會員資格 → 鎖隊伍 → 比對 → 成功時 upsert `party_password_grants`（同一帳號在該房的 24 小時有效授權可檢視詳情，直接加入時免再輸密碼。看房及隊聊仍須另行進房，見 §9、§14.2）。失敗計入 `party_password` 限流 |
| 查詢：`ListParties`、`GetParty`、`ListApplications`、`ListMyApplications`、`ListMyHistory`、`RecentActivity` | 透過 `identity.character_profiles_v` 與 catalog view 查詢。公會隊伍以 `guild.active_members_v` 核對現任會員，狀態與管理權由 `PartyPolicy` 判斷 |

**踢人、離隊、關閉時**：不再需要「先讀 Redis 再刪」或手動釋放活動鎖——結束成員資格時寫 `left_at`。帳號在本隊的最後一個角色離開後才解除該帳號的佔用。

## 5. 對其他模組的公開介面（`internal/party` 根套件）

| 方法 | 呼叫者 | 說明 |
|---|---|---|
| `Wire(guild)` | app | 接上公會模組的 `LockMemberRole` 與 `RemoveMatchRunPartyLinks` |
| `RevokeGuildManagement(ctx, tx, guildIDs, accountID)` | guild | 在公會交易內批次撤銷僅憑職務訂閱的隊伍狀態房間，保留本人在隊的房間 |
| `CreateGuildParties(ctx, tx, guildID, generatedAt, plans) ([]uuid.UUID, error)` | guild | 依 `[]GuildPartyPlan` 生成預約 BOSS 隊伍，按輸入順序回傳隊伍 ID。呼叫端負責鎖定帳號、角色、公會與會員，重驗權限、資格與既有佔席。整批沿用呼叫端檢查週期及場次時的生成時間 `generatedAt`。建隊條件見[附錄 §4.2](#42-公會配對建隊) |
| `EvictFromGuildParties(ctx, tx, guildID, accountID)` | guild | 離會／被踢：從該公會**所有未關閉**的隊伍移出該帳號所有角色（`leave_reason=GUILD_LEFT`），不論是否滿員、是否已開打（已確認 Q15）；他是隊長時由席位順序最前的其他成員接任（跳過手動佔位），沒有其他成員就關閉（`EMPTY`）；同時以 `GUILD_LEFT` 取消該帳號待審申請、清除密碼檢視授權，其他公會不受影響 |
| `CloseGuildParties(ctx, tx, guildID)` | guild | 停用公會前用 `GUILD_DISBANDED` 一次關閉所有未關閉的公會隊伍（隊伍依 ID 升序上鎖，各步驟批次執行），撤銷成員與公會管理者訂閱 |
| `ForceClose(ctx, tx, partyID, adminAccountID)` | moderation | 由同一交易中已重驗的全站管理員強制關閉任何未結束隊伍，含隱藏與公會隊。公會隊先鎖定有效公會，再鎖定隊伍並重驗歸屬。已關閉或查無回 404 |
| `CountActiveParties(ctx, q)` | moderation | 進行中隊伍只排除 `CLOSED`。公開、公會、手動隱藏與閒置隱藏隊伍都計入（C141） |
| `ListGuildBossAssignments(ctx, q, guildID, cycle) ([]uuid.UUID, error)` | guild | 查詢指定公會在 `[cycle.Start, cycle.End)` 已佔席的角色，按角色 ID 升序去重。配對只排除這些角色，既有隊伍不佔用本次配對的帳號同日名額（C104） |
| `ListAccountGuildSchedule(ctx, q, accountID, guildID, from, to) ([]GuildScheduleItem, error)` | guild | 查詢指定公會現任會員在 `[from, to)` 仍佔席的啟用角色，每隊每角色一筆，依開打時間、隊伍 ID、角色 ID 升序排列 |
| `OnGuestExpired(ctx, tx, accountID) (leftParty bool, cancelledApplications int, err error)` | identity | 呼叫端已鎖定訪客帳號。沿用同一交易結束隊伍身分，回傳是否實際離隊及這次取消的待審數（C84、C85） |
| `GetMemberCapabilities(ctx, q, partyID, principal)` | messaging、guide、realtime 房間授權 | 回傳 `{IsMember, IsManager, IsVisitor, HasPendingApplication}` |
| `GetChatAfterID(ctx, q, partyID, principal)` | messaging | 在讀取訊息的同一份快照中確認成員或看房者的隊聊資格，回傳不含在結果內的訊息編號下界。無資格時回 `PARTY_NOT_FOUND` |
| `LockChatSender(ctx, tx, partyID, accountID, characterID)` | messaging | 在發言交易中依序鎖定目前角色、公會資格（如適用）與成員或看房者的發言資格，已關團或不符資格回 `ACCESS_FORBIDDEN` |
| `Rooms()` | app、realtime | 提供 `party` 前綴的 `RoomAuthorizer`。狀態與隊聊共用 `GetMemberCapabilities`，隊聊另回傳訊息起點，詳見 §7、§14 |
| `ParseAdminFilter(status, guildID)` | moderation | 依隊伍狀態規則解析可選條件。`status` 是 `party.Status`（隊伍狀態的別名），讓管理端的查詢型別在契約中輸出狀態列舉 |
| `ListForAdmin(ctx, q, filter, req)` | moderation | 在管理員授權快照列出全部隊伍，可依狀態與公會篩選。`parties_admin_list_idx` 支援全狀態建立時間與 ID 倒序分頁。摘要排除成員、密碼與頻道 |
| `party.character_participation_v` | identity | 供訪客清除查詢角色參與過的隊伍。每筆有角色的成員紀錄提供 `character_id, closed_at`，包含已離隊者，尚未關團時 `closed_at` 為空 |
| `party.guest_activity_v(account_id, party_id)` | identity、party | 列出仍有訪客資格的隊伍。過期排程據此補處理已過期的舊資料，仍有資格時不得清除帳號 |
| `PrepareDemoParties(clk) (*DemoParties, error)` | app | 交易外準備公開快速房與隔天的預約團，交易重試沿用同一組 ID 和時間 |
| `(*DemoParties).SeedDemoParties(ctx, tx, owners) (int64, error)` | identity | 實作 `identity.DemoPartySeeder`，在示範帳號交易內依已鎖定的角色歸屬補建缺少的隊伍，回傳新增數。詳見 [framework/10 §2.3](../framework/10-deployment-environments.md#23-示範資料) |

`GuildPartyPlan` 帶入 `RunID`、`BossID`、`LeaderCharacterID`、`Title`、`ScheduledAt`、`AllowUnlinked`、`MinLevel` 與依席位順序排列的 `Slots []GuildPartySlot`。每格含 `CharacterID`、`JobClassIDs`、`Required`。`CharacterID=uuid.Nil` 代表空席，不能用於必要席位。隊長必須在名單中，且同隊不得重複指派同一角色。

佔席與行事曆查詢都按開打時間篩選，只計入`RECRUITING` 或 `ACTIVE`的公會預約 BOSS 隊伍，涵蓋配對與手動建隊，排除離隊紀錄與手動佔位。`GuildScheduleItem` 回傳 `party_id`、`character_id`、`boss_id`、`scheduled_at`（UTC）、`target_name`、`character_name`、`player_code`（可為 `null`）。手動自訂 BOSS 時 `boss_id` 為 `null`，`target_name` 顯示自訂名稱。

party 實作 `identity.PartyLifecycle`。`identity.GuestLifecycleHook.OnGuestExpired` 只處理結束身分的訪客帳號。訪客註冊新會員時原地升級，保留所有隊伍資格，不呼叫此方法。

`OnGuestExpired` 從 `party.guest_activity_v` 取出不重複的隊伍 ID，依 ID 升序一次鎖定隊伍。只取消仍待審的訪客申請，重讀在隊名單後由 `domain.Policy.PlanGuestDeparture` 決定離隊、交接或關團，最後清除訪客的看房及檢視授權。重跑不會重複通知。若沒有剩餘資格，回傳 `false, 0, nil`。詳見 [身分與工作階段 §5](02-identity-and-session.md#5-訪客生命週期) 與 [ADR-DRAFT-23](../adr/ADR-DRAFT-23-guest-lifecycle.md)。

## 6. 列表與詳情

- 列表採游標分頁。目標名稱 JOIN catalog view，角色資料 JOIN `identity.character_profiles_v`。公開與公會列表在同一唯讀快照讀取卡片和席位，確保人數、名單及空位符合相同的 `revision`。公會資格也在該快照檢查。
- 三種列表模式（互斥）：
  - 預設（公開）：`scope=PUBLIC` 且 `status IN (RECRUITING, ACTIVE)`；`status` 篩選只接受這兩個值，其他值回 400。
  - `guild_id=…` 限指定公會現任成員，與 `mine=true` 互斥。預設顯示 `RECRUITING`、`ACTIVE`，指定 `status=CLOSED` 查關團歷史摘要，不列 `HIDDEN`。歷史摘要不受詳情的 72 小時限制，關團滿 7 天的隊伍由每日清理刪除後才消失，沒有讀取期限（C174）。
  - `mine=true` 需 session，列出自己參與的`RECRUITING`、`ACTIVE`、`HIDDEN`及 72 小時內關團時仍在隊的隊伍。公會隊伍另需現任會員資格。
- 公開卡片含 `preview`，匿名與尚未通過密碼驗證者看到相同內容。依職業、等級篩選後仍顯示該隊的全部空位。以下陣列按席位順序排列，沒有資料時回傳 `[]`。
  - `vacancy_count` 是開放招募的空位數（不含 `is_open=false`）。`vacancies[]` 每個開放空位一筆，包含 `slot_order, job_class_ids, min_level, max_level, is_required`。同一格可選多種職業仍只計一席。快速隊伍的職業陣列為空，等級上下限為 `null`，`is_required=false`。
  - `members[]` 每位在隊角色一筆，只有 `slot_order, name, player_code, job_class_id, level, is_leader`。手動佔位計入卡片的 `member_count`，不列為空位或角色，也不顯示佔位文字。
- 公會隊伍詳情與摘要附 `guild_id`，公開隊伍省略。只有公會列表額外附 `note` 及 `slots[]`，每格有 `id, slot_order, job_class_ids, min_level, max_level, is_required, is_open, note, occupied`，不附佔位者名單。密碼只在未關閉的詳情提供給管理者，頻道依 Policy 遮罩。
- `GET /me/applications` 依 session 帳號列出所有角色（含停用）的待審申請。可用 `party_id` 篩選，依 `created_at DESC, id DESC` 排序，支援 `cursor`，`limit` 預設 20、最大 100。每筆有 `id, party_id, character_id, preferred_slot_id, status, created_at, decided_at` 與 `party` 卡片。隱藏房仍回自己的申請與摘要，遮住頻道，不開放詳情。公會隊伍在分頁前核對現任會員資格。
- `GET /activity/recent` 使用大廳的公開卡片（含 `preview`），依 `created_at DESC, id DESC` 取最新 5 支隊伍，回傳 `{items, next_cursor: null}`。編輯不改變次序，隱藏或關閉後自動由下一支遞補（C76）。
- **沒有列表快取**。上線後若量測到瓶頸，才對匿名公開列表加 2–5 秒程序內快取（需新 ADR）。

## 7. 參與歷史與隊伍聊天

`GET /me/party-history` 依 session 帳號查詢所有角色（含停用角色）的參與期間（`party.member_periods_v`）。公會隊伍先依目前會員資格過濾，再計算總數與分頁。同隊只列一次，仍在隊或最後一次離隊未滿 7 天才顯示。關團後保留，整隊關閉滿 7 天刪除時隨成員紀錄移除。依 `joined_at DESC, party_id DESC` 排序，使用 `cursor`，`limit` 預設 20、最大 100。回應含 `items, next_cursor, total`，總數不受游標影響（C75）。

- 每筆含 `party_id, title, kind, type, joined_at, role, member_count`。隊名與類型讀最新值，加入時間取首次加入，曾任隊長就顯示 `LEADER`。
- 還有角色在隊時顯示目前人數。帳號最後一個角色離開後顯示該批離隊前的佔位總數，包含離隊者與手動佔位。同筆編輯移出多人的人數一致。真實角色離隊時一併寫入 `member_count_at_leave`（1–6）與 `left_revision`（該次隊伍版本），依版本取最後一批，避免不同主機的時鐘誤差改變先後順序。兩欄都可空，但須同時存在或同時為空。
- 同帳號有角色留到關團時，保留期限從關團起算，優先採用關團紀錄。缺少人數快照時，從 `party.member_periods_v` 計數，包含手動佔位。關團人數只算 `PARTY_CLOSED` 席位。提前離隊者只算離隊時已加入且尚未離開的席位，留到關團的席位只需比對加入時間，避免主機時鐘誤差導致漏算。只有舊紀錄時依離隊時間取最後一批，多次異動時間重疊或成員資料已刪除時只能估算。
- 已關閉的隊伍在 `closed_at` 滿 7 天後由 `party.closed-retention` 每日整隊刪除（C174）。席位、成員、申請、看房紀錄、密碼授權與示範隊伍對照由外鍵連帶刪除；公會配對產生的隊伍先由 `guild.RemoveMatchRunPartyLinks` 在同一交易移除配對對照。每批 100 支、一批一個交易，先對隊伍列取 `FOR UPDATE SKIP LOCKED`，被其他交易鎖住的隊伍留待下次。開著的隊伍不刪，已離隊的成員列也保留，被踢次數上限依賴這些列。示範隊伍刪除後，下次 `oneshort seed` 依「缺少或已關團」補回。關團後 72 小時的唯讀詳情不變。

隊聊使用 `party:{id}:chat` 與 `GET /parties/{partyId}/messages`。在隊帳號能讀與訂閱，發言須用目前在隊的角色。公會隊伍還須保有會員資格，管理權本身不授予隊聊資格。公開隊伍另允許符合 §14.3 的看房者讀取、訂閱與發言（C156）。發言、限流與歷史格式見 [design/05 §4](05-realtime-notification-chat.md#4-聊天)。

- `chat_after_id` 是帳號本次連續可聊天期間的訊息起點，必須非負。建隊時的全體初始成員與手動佔位為 0。入隊先鎖隊伍與仍在隊的真實成員，再鎖有隊聊資格的看房紀錄，然後讀取該隊已提交的最新訊息編號。同帳號有角色在隊就沿用原起點，從看房轉為成員則沿用有效的看房起點（C156）。A 加入後 B 也加入，A 離開、B 留下時仍從 A 加入時起算。兩人都離隊後只要仍在房內且可聊天，起點不變。離房後重新進房或入隊才重算。
- 訪客結束身分後，原參與歷史和隊聊起點仍屬訪客。登入既有會員時，只依會員自己的隊聊資格和起點讀取。接任隊長的成員保留原起點（C74、C86）。
- HTTP 歷史與即時訂閱都只接受大於起點的編號。訪客發言保留原作者與時間，依原期限清除，關團時一併清除隊聊。詳見 [ADR-DRAFT-20](../adr/ADR-DRAFT-20-party-chat-visibility.md)。

## 8. 排程工作（`internal/party/jobs.go`）

| 工作 | 頻率 | 內容 |
|---|---|---|
| `party.lifecycle-sweep` | 每 1 分鐘 | 每批依索引取 200 支候選，每隊一個交易用 `FOR UPDATE SKIP LOCKED` 鎖定，公會隊伍在此之前先以共享鎖鎖住公會並在鎖隊後重驗所屬公會。依 ID 鎖定仍在隊的真實成員，再依角色 ID 鎖定有隊聊資格的看房紀錄，等發言提交後另查最新聊天時間，重驗 §3 的門檻。單隊失敗回滾該隊，繼續處理其他候選，最後回報部分失敗。下一輪重試 |
| `party.closed-retention` | 每日 04:45（台北時間），24 小時內可補跑 | 每批最多 100 支，每批一個交易：`FOR UPDATE SKIP LOCKED` 鎖住關團滿 7 天的隊伍，先呼叫 `guild.RemoveMatchRunPartyLinks` 刪配對對照，再整隊刪除（C174）。刪除數量與鎖定數量不符時整批回滾 |

STANDARD 按帳號通知所有成員並送隊伍房間。QUICK 只通知房主，找不到房主時以 `LEADER_EXPIRED` 關團。直接在提醒內提供確認按鈕，確認後不另發通知（C82）。

## 9. 密碼

隊長需要看到原文，所以用 AES-GCM 加密而非雜湊（`platform/crypto` 的 keyring，支援金鑰輪替）。

**驗證後的檢視授權**（2026-12-02 Tian 確認：驗證成功後記住一段時間）：

- `POST /parties/{id}/password-checks` 的 `password` 必填，限 1～20 字。超出範圍回 400 `REQUEST_VALIDATION_FAILED`，不進入密碼比對。驗證成功時，寫入一筆 `party_password_grants`（帳號 × 隊伍），有效 24 小時（程式常數，`internal/party/domain`）。
- 授權讓該帳號**檢視隊伍詳情**（附錄 §8）與免重輸密碼直接加入免審核密碼房（`POST /parties/{id}/members`，C158）；不代表成為成員，不能聊天，也看不到頻道與密碼本身。申請（`POST /applications`）仍照規則帶密碼（隊長本人免密碼）。
- 到期後授權失效。管理者修改、取消密碼或隊伍關閉時，同一交易刪除全隊授權。訪客結束身分時只刪除自己的授權，離會或被踢出公會時只刪除本人在該公會的授權。
- `GetParty` 判斷「非成員看有密碼的隊伍」時，以下任一成立即可看：是成員或管理者；對本隊有待審申請（附錄 §8 的例外）；有未到期的授權；公開隊伍的看房者有有效進房驗證。都不成立回 403（附錄要求）。
- 防暴力破解：所有會比對隊伍密碼的操作（`password-checks`、申請、直接加入與進房）共用兩個限流類別 `party_password`（同帳號對同一隊，subject 是 `帳號:隊伍`）與 `party_password_ip`（同一 IP）（[framework/07 §6](../framework/07-security.md#6-限流platformratelimit)），**只有比對出密碼錯誤才計次**。申請與直接加入先產生所需 ID，再用 `Limiter.Reserve` 預扣兩層額度，防止並行猜測。任一層超限就拒絕比對並退回另一層已扣額度。交易與重試結束後，除 `PARTY_PASSWORD_INCORRECT` 外，一律用 `Reservation.Refund` 退回原本預扣的額度，包含驗證成功、免驗、請求取消及交易失敗。預扣與退還都在交易外執行。請求取消後仍按 Redis 自身逾時限制嘗試退還，失敗只記錄警告。
- 過期授權由 `party.password-grant-retention` 每小時刪除。

## 10. 3.2 的 API 契約與決定

手動建立、列表、詳情與密碼驗證分別使用 `POST /parties`、`GET /parties`、`GET /parties/{id}`、`POST /parties/{id}/password-checks`。本節的建隊規則適用於 `POST /parties`，公會配對建隊另見附錄 §4.2。

| 項目 | 決定 |
|---|---|
| 公會隊伍 | 建立時傳 `kind=STANDARD`、`scope=GUILD` 和該公會的 `guild_id`。不合法組合回 400 `PARTY_INVALID`。訪客不能建立公會隊伍，非會員無法讀取、驗證密碼或操作該公會隊伍 |
| 隊長席位 | 建立時隊長佔第一格（`slot_order=1`），請求不指定席位，也不檢查隊長是否符合第一格的職業與等級條件（條件是隊長自己設定的）。隊長角色必須是呼叫者名下、未停用的角色，請求以 `leader_character_id` 指定 |
| 席位條件 | 一般隊伍：`job_class_ids`（OR 條件，只比對職業 ID 完全相同、不依轉職線；空陣列＝不限，排序並去除重複，職業必須存在於 catalog）、`min_level`／`max_level`（1–200，含邊界，`null` 代表該側不限，最低不高於最高；C161）、`is_open`（預設 `true`，已佔用席位不可關閉）、`note`；手動建隊與編輯不再採用 `is_required`（C158）。職業與等級條件只在一般成員申請、加入或換到其他席位時檢查，隊長席位與隊長放入自己的角色不受此限。快速隊伍：職業與等級一律清除，保留 `is_open` 與備註 |
| 預約時間 | `scheduled_at` 必須晚於現在；快速隊伍不能預約；沒有 `scheduled_at` 就是即時隊伍。`active_until` = 開始時間 + 24 小時 |
| 密碼 | `requires_password=true` 時 `password` 必填，1–20 字（design 原本沒定義長度）；沒開密碼卻給密碼回 400。密碼用 AES-GCM 加密，以隊伍 ID 當 AAD，只有隊長與公會管理者在未關團的詳情看得到明文 |
| 目標 | `BOSS`／`GROUP` 在 `target_raid_id`（必須存在、已啟用、`kind` 與隊伍 `type` 相同）與 `target_custom_name`（1–64 字）擇一；`TRAINING` 只能給 `target_map_id`。詳情與列表的顯示名稱一律由 catalog 的公開 view 讀出 |
| `allow_unlinked` | 未指定時預設 `true`（附錄 §4） |
| 檢視資格 | 隱藏的隊伍限目前在隊者及管理者查看；已關閉的隊伍只有「關閉時仍在隊中」的成員在 72 小時內看得到，公會隊伍仍須在會。舊資料若留下未結束的席位，僅承認關團前或關團時已在隊者，適用相同的唯讀期限，不恢復管理或隊聊資格。其餘人（含匿名）回 404。有密碼的隊伍另需通過 §9 的檢視條件，否則 403 `PARTY_PASSWORD_REQUIRED` |
| 頻道 | 詳情限成員與管理者，快速開放房的詳情例外公開（C66）。公開列表中一般與快速開放房的卡片均顯示頻道（§15） |
| 列表篩選 | `kind`、`type`、`status`（不分大小寫、忽略前後空白；公開模式只收 `RECRUITING`／`ACTIVE`，公會模式另收 `CLOSED`，`mine=true` 收四種狀態）、`time_scope=now`（即時隊伍未關閉，或預約隊伍已過開始時間且未過 `active_until`）、`target`（顯示名稱完全比對；去掉前後空白後最多 64 字，只有空白時視為沒有篩選目標）、`job_class_id` 與 `level`（至少有一格**開放空位**接受；兩者都給時要同一格同時符合；`level` 1–200，`job_class_id` 必須是存在的職業）。篩選值不合法一律回 400 `REQUEST_VALIDATION_FAILED`，不回空結果；快速加入使用相同規則（C162） |
| 我的隊伍 | 帳號底下任一角色目前在隊中的隊伍（含隱藏），加上 72 小時內關閉、且關閉時仍在隊中的隊伍。公會隊伍只列有效公會的現任會員紀錄 |
| 事件 | 建立時在同一交易寫入 `parties.changed { party_id, revision }` 到 `parties:public` 或 `guild:{id}`，兩者互斥（design/05 §5） |
| 回應 | 建立回 201 與詳情，但不含明文密碼（帶 `Idempotency-Key` 的回應會原文存進資料庫 24 小時，隊長用 `GET` 詳情查看密碼）；密碼驗證成功回 204。詳情的 `viewer` 是 `{is_member, is_manager, is_visitor, has_pending_application}`；席位的 `member` 為 `null` 表示空位，手動佔位只有 `placeholder_label` |

## 11. 3.3 的申請、審核與取消契約與決定

3.3 實作四個端點：`POST /parties/{id}/applications`（201）、`GET /parties/{id}/applications`（管理者的待審列表，keyset 分頁，依申請先後升序）、`PATCH /parties/{id}/applications/{applicationId}`（`{action: accept|reject}`，200）、`DELETE /parties/{id}/applications/{applicationId}`（204）。附錄與前文沒寫清楚、於 3.3 定下的決定（2026-12-12，Tian 確認）：

| 項目 | 決定 |
|---|---|
| 排他衝突 | 同帳號已在另一支即時隊伍時，審核制申請回 201，`status=CANCELLED`、`decided_at` 有值，通知本人，不通知隊長或延長活動時間。接受舊的衝突待審申請時回 200 與取消結果。已取消才送出審核則回 409 `PARTY_APPLICATION_NOT_PENDING`。免審核回 409 `PARTY_ACTIVITY_CONFLICT`，整筆失敗，不建立申請。見 C71 |
| 接受後重新判斷 | 接受後對本隊**所有**其他待審申請重新判斷：沒有任何相容空位的取消（`NO_COMPATIBLE_SLOT`，通知申請人）；偏好席位剛被佔走的改指向最適合的剩餘空位；沒有指定偏好的申請只在失去全部相容空位時才取消。接受時申請人自己找不到相容空位 → 409 `PARTY_NO_COMPATIBLE_SLOT`，申請維持待審 |
| 席位挑選 | 附錄 §6.2 的三個優先順序（明確職業、區間較窄、席位順序；C158 移除必要席位優先權），偏好席位**不**參與挑選，只是顯示用的紀錄；沒設等級下限或上限時以 1 與 200 計算區間寬度。純規則在 `domain.BestSlot` |
| 入隊方式 | 一般隊伍一律可申請；快速隊伍只有 `requires_approval=true` 才能申請，免審核回 409 `PARTY_JOIN_METHOD_INVALID`（改走直接加入，3.4）。快速隊伍沒有席位條件，看房狀態回復見 §14 |
| 可申請的隊伍 | 公開隊伍與本人所屬公會隊伍須為 `RECRUITING` 或 `ACTIVE`，申請時仍須有合格的開放空席。隱藏、已關閉或無公會資格時回 404 `PARTY_NOT_FOUND` |
| 申請資格 | 訪客只能申請公開即時隊伍（`PARTY_GUEST_NOT_ALLOWED`）；`allow_unlinked=false` 時訪客與沒綁 Discord 的會員回 403 `PARTY_UNLINKED_NOT_ALLOWED`；有密碼的隊伍要帶 `password`（隊長帳號免密碼），沒帶 403 `PARTY_PASSWORD_REQUIRED`、錯誤 403 `PARTY_PASSWORD_INCORRECT`，限流沿用 §9，只有密碼錯誤才計次 |
| 重複與已在隊 | 同角色已在隊上 409 `PARTY_ALREADY_MEMBER`；同角色已有待審申請 409 `PARTY_APPLICATION_EXISTS`；偏好席位不屬於本隊 400 `PARTY_INVALID`（欄位 `preferred_slot_id`） |
| 回應 | 申請回 201 與 `{id, party_id, character_id, preferred_slot_id, status, created_at, decided_at}`，免審核時 `status=ACCEPTED`；審核回 200 同結構；申請已處理過再審核或取消 409 `PARTY_APPLICATION_NOT_PENDING`；申請不存在、不屬於本隊、取消者不是申請人一律 404 `PARTY_APPLICATION_NOT_FOUND` |
| 授權 | 審核與待審列表只有 `PartyPolicy.CanManage` 的人（隊長或該公會的會長、幹部）。非公會成員、已關團、隱藏且未在隊也無管理權都回 404。已在隊但無管理權者即使隊伍隱藏仍回 403，其他可見隊伍的無管理權登入者也回 403 `ACCESS_FORBIDDEN`。接受時申請角色已停用或被刪除 → 409 `PARTY_APPLICANT_UNAVAILABLE`，申請維持待審。訪客身分結束時取消本人待審申請，若重讀時已取消則回 409 `PARTY_APPLICATION_NOT_PENDING` |
| 版本與活動 | 有效待審申請建立更新 `last_activity_at`、不加 `revision`；拒絕與申請人取消都不更新；接受加 `revision`、更新 `last_activity_at` 並重算狀態（手動隱藏保持隱藏，閒置隱藏恢復公開） |
| 受影響集合 | 接受進即時隊伍時，一併鎖住該帳號任何角色有待審申請的其他即時隊伍並取消那些申請（`ACCEPTED_ELSEWHERE`）；上鎖後重查，集合變大回 409 `PARTY_CONCURRENT_CHANGE` 讓客戶端重送 |

事件與通知（收件者依 [design/05 §5.1](05-realtime-notification-chat.md#51-隊伍)）：

| 情境 | 即時事件（房間） | 個人通知 |
|---|---|---|
| 收到待審申請 | `party.application_created`（`party:{id}`，`{party_id, application_id}`） | 隊長：`party.application_created`（隊長就是申請人時不送） |
| 申請被接受 | `party.member_joined`（`party:{id}`，`{party_id, revision}`）、狀態變動時 `party.status_changed`（`{party_id, status, revision}`）、`parties.changed`（依所屬列表送 `parties:public` 或 `guild:{id}`） | 申請人：`party.application_accepted`（免審核自動接受時不送）；隊長：`party.member_joined`（隊長自己審核時不送） |
| 申請被拒絕 | 無 | 申請人：`party.application_rejected` |
| 申請被自動取消 | 無 | 申請人收到 `party.application_auto_cancelled`（`data.reason`）。`GUEST_EXPIRED` 不發通知 |
| 申請人取消 | `party.application_cancelled`（`party:{id}`，`{party_id, application_id}`） | 無 |

開放空位歸零及重新出現開放空位只送即時事件，不留存 `party.status_changed` 個人通知。

**具體例子**：隊伍三格（隊長、限職業 100 的第二格、不限的第三格），需要審核。職業 100 的 60 級玩家 A 申請後被接受，分到第二格（明確職業優先），隊伍變 `RECRUITING`、`revision` 加一；原本偏好第二格的玩家 B 的申請改指向第三格；若第三格也被佔走，B 的申請取消並通知（`NO_COMPATIBLE_SLOT`）。A 同時申請了另一支即時隊伍時，A 被接受的同一交易取消那筆申請（`ACCEPTED_ELSEWHERE`）。

---

## 12. 成員、席位與部分更新（3.4）

設定與席位由隊長修改，公會隊伍另允許該公會會長與幹部。隱藏時仍可依 ID 管理，無管理權者即使在隊，編輯設定、席位或關團仍回 404。待審列表與審核依 §11。只有隊長可免檢查直接放入自己的角色。寫入時在交易內以最新身分授權。詳情以同一個 REPEATABLE READ 快照讀取隊伍、檢視資格與席位。每次成功變動更新活動時間、重算狀態並使 `revision` 加一。人數變動會恢復閒置隱藏，但手動隱藏期間仍不公開。已關閉隊伍不接受寫入。

整隊編輯、設定修改、新增與修改席位的成功回應可能包含名冊、頻道或席位內容。以同一冪等鍵重送時，先以最新的隊長身分與所屬公會職務重驗管理權。失去權限、離會或隊伍已關閉時，不回傳原回應，也不重新執行修改。

自行離隊與被踢都由 `removeMembers` 處理。最後一個在隊角色離開時，若帳號仍可在房內隊聊，保留狀態與聊天訂閱。失去資格時，`m.outbox.Enqueue` 在同一筆交易對該帳號寫入 `subscription.revoked`，撤銷 `party:{id}` 與 `party:{id}:chat`。仍有公會管理權時只撤銷隊聊。組裝根以 `outbox.WithDirectPublisher` 設定共用的 `outbox.Writer`，其 `Enqueue` 透過 `db.AfterCommit` 登記快速通道，提交後即呼叫一次 `PublishDirect`，回滾時不發布。隊伍用例不再自行發布，以免重送。背景派送器仍會依 outbox 紀錄派送，詳見 [framework/06 §2.5](../framework/06-events-and-jobs.md#25-commit-後的直接發布realtimepublisherpublishdirect)。

| 操作（以 `/parties/{partyId}` 為基底） | 請求與結果 |
|---|---|
| `POST /members` | `{character_id, slot_id?, password?}`，免審核的開放房與密碼房（含一般與快速房）直接加入，回 204（C158）。指定 `slot_id` 時僅驗證並入該席，位置已佔用回 409 `PARTY_SLOT_OCCUPIED`、已關閉回 409 `PARTY_SLOT_CLOSED`、條件不符回 409 `PARTY_NO_COMPATIBLE_SLOT`、不屬本隊回 404 `PARTY_SLOT_NOT_FOUND`，絕不私自改配其他席位。未指定 `slot_id` 時由系統自動挑選最適開放空席。已通過 `POST /password-checks`（24 小時授權）或進房驗證的帳號可直接入隊而不必重輸密碼。已是成員且未指定不同席位時重送成功且不增加版本、不重送事件；若指定了與目前所在席位不同的 `slot_id`，回 409 `PARTY_ALREADY_MEMBER`，不變動席位與版本。審核房回 409 `PARTY_JOIN_METHOD_INVALID`。驗證本人角色、Discord、密碼與排他，沿用 §11 的受影響隊伍鎖定與申請清理，不建立申請。 |
| `DELETE /members/me` | `?character_id=角色ID` 或 `?all=true` 二選一，回 204。全部離隊保留隊長角色。指定隊長或只有隊長可離開時回 409 `PARTY_LEADER_CANNOT_LEAVE`。指定他人或不在隊角色回 404 `PARTY_MEMBER_NOT_FOUND`。 |
| `DELETE /members/{memberId}` | 隊長或公會管理者踢其他帳號的成員或移除手動佔位，回 204。同帳號的分身走自行離隊。手動佔位以 `REMOVED_BY_EDIT` 結束，不計入被踢次數，也不發個人通知。 |
| `POST /slots`、`PATCH /slots/{slotId}` | 新增在末尾，回 201；部分更新回 200。均回傳席位（含 `is_open`）。欄位為 `job_class_ids`、`min_level`、`max_level`、`is_open`、`note`，另可填 `placeholder_label`（1–20 字，null 清除）或 `character_id`。一般房不再採用 `is_required`（C158）。隊長可切換未佔用席位的 `is_open`，公會隊伍也允許該公會的會長與幹部操作。切換時保留順序與條件，全關不解散。已佔用席位只要傳入 `is_open` 就回 409 `PARTY_SLOT_OCCUPIED`。不得覆蓋角色。超過六格回 409 `PARTY_SLOT_LIMIT`。 |
| `DELETE /slots/{slotId}` | 限空位，後方席位依序前移，回 204。席位不屬本隊回 404 `PARTY_SLOT_NOT_FOUND`，已佔用回 409 `PARTY_SLOT_OCCUPIED`。 |
| `PATCH` | 回 200 與不含密碼明文的詳情。可改 `title`、`note`、`type`、三個目標欄位、`channel`、`requires_password`、`password`、`requires_approval`、`allow_unlinked`、`scheduled_at`、`active_until`、`hidden`。不改種類、範圍、公會或隊長。`hidden` 不接受 null。從公開改為隱藏傳 true，取消手動或閒置隱藏傳 false，重複操作或從閒置直接改手動隱藏回 409 `PARTY_VISIBILITY_CONFLICT`。 |

- 隊長直接放入自己的角色時，免職業、等級、密碼、審核、Discord 和被踢次數檢查。本隊若有該角色待審申請則一併接受。已在其他即時隊伍的角色不可再放入即時隊伍，回 409 `PARTY_ACTIVITY_CONFLICT`，整筆回滾。
- 新增、修改、刪除或佔用席位後重判待審申請。沒有相容空位就取消並通知；原偏好失效則改指向可用席位。新條件不移出既有成員。
- 同帳號在同一隊累積被踢三次，申請、審核接受、直接加入都回 403 `PARTY_KICK_LIMIT_REACHED`。換角色不重設。公開隊伍也禁止進房，離隊或取消申請不恢復看房資格。
- 新增或更換密碼、關閉審核時，以 `SETTINGS_CHANGED` 取消全部待審並通知。密碼變更或移除均撤銷檢視授權。關閉 `allow_unlinked` 只取消未綁 Discord 的申請。設定變動不移出現任成員。
- 變更預約時間或清空 `scheduled_at` 改為即時時，未指定的 `active_until` 重設為新開始時間加 24 小時。建立和修改時，開始與結束時間換算成 UTC 後須可序列化為 RFC 3339，超出範圍回 400。轉即時若有人已佔用其他即時隊伍，整筆回滾，詳見 §3。

## 13. 編輯隊伍（3.5）

隊長或公會管理者用 `PUT /parties/{partyId}` 一次儲存完整的席位與現有名單。編輯房間使用 §12 的 `PATCH`，可調整標題、目標、頻道、密碼、審核與預約等設定。兩者分開儲存，共用 `revision`。PUT 成功回 200 與更新後的詳情，省略密碼明文。

角色分為隊長（`LEADER`）、隊長的其他角色及隊員（後兩者都是 `MEMBER`）。手動佔位只預留席位，`character_id` 為空，名稱只用來顯示，沒有綁定玩家。清除預留與換入現有隊員可同時儲存。

| PUT 欄位 | 填寫方式 |
|---|---|
| `revision` | 開始編輯時取得的正整數版本號 |
| `base_slots` | 按原順序列出每格 `{id, member_id}`。使用詳情的席位 `id` 與 `member.member_id`，空格也必須填 `member_id: null` |
| `slots` | 最終順序的 1–6 格。沿用席位須填原 `id`，新增格省略 `id`，刪格就不列該格。§12 的條件與備註只傳要改的欄位，沒傳就沿用。快速隊伍照常清除條件 |
| `slots[].member_id` | 省略即保留原佔用者，填本隊現任成員 ID 可換位或互換，填 `null` 清空原格。不得使用 `character_id` 或放入新角色 |
| `slots[].placeholder_label` | 新增或改名用 1–20 字，改名時可以一併移動原手動佔位。填 `null` 可清除原格的手動佔位。新增時該格須是空位，或同筆明確清空 |
| `removed_member_ids` | 可省略。要刪除或覆蓋有人佔用的格子且原成員沒有換到別格時，須列出該成員 ID，或在保留的原格明確清空。已指定移出的成員不能同時排入名單 |

例如從六格縮成五格，若第六格的 A 要換到空的第二格，在第二格填 A 的 `member_id`，省略第六格即可。若要移出 A，則將 A 的成員 ID 列在 `removed_member_ids`。只省略第六格會整筆拒絕。

- 移動到不同席位 ID 時，只有隊長角色免驗條件。其他角色（含隊長分身）須符合目標席位儲存後的職業與等級。沿用原席位 ID 只改條件或排序，不追溯檢查現有成員。手動佔位不驗職業與等級。
- 修改職業條件時，先在交易外一次讀取公開職業清單。取得角色與隊伍鎖後，用最新角色資料檢查換格資格，以同一份清單驗證各格的職業代碼。
- 原名單或版本有差異時不寫入。若正在調整或刪除的席位出現新佔用者，回 409 `PARTY_SLOT_CONFLICT`，須由編輯者重新確認。其餘差異回 409 `PARTY_REVISION_CONFLICT`，包含原成員自行離開。前端重讀後確認編輯內容未受影響，才可自動重送一次。
- 放入新角色回 409 `PARTY_REPLACE_NEW_MEMBER`，移出隊長回 409 `PARTY_LEADER_CANNOT_LEAVE`。重複席位或成員、換格不符合條件、漏交代成員去向等輸入錯誤回 400。任何失敗均不保留部分結果。
- 交換位置沿用原成員 ID、角色、入隊時間與活動佔用。明確移出時記 `REMOVED_BY_EDIT`，釋放活動佔用並以同一原因取消該角色在本隊的待審申請。依最終空位重判其餘申請，先調整偏好再刪格。通知見 §3.2，帳號最後一個角色離開才依 §12 撤銷訂閱。
- 一次儲存只重算一次隊伍狀態、增加一次 `revision`。席位順序與佔用唯一性由延遲約束在交易提交時確認。

## 14. 公開隊伍進房與看房資格（3.6）

看房者（visitor）代表已進入公開隊伍（一般與快速）房間、尚未入隊的角色。會員與訪客帳號都能看房。看房不佔席位，不受額滿、活動排他或未綁 Discord 限制，也不更新隊伍版本或活動時間。申請與加入仍依 §11、§12 檢查。

一般與快速隊伍都只有開放房、密碼房和審核房三種加入方式。**密碼與審核互斥（C157）**。建立或編輯房間後若 `requires_password` 和 `requires_approval` 會同時為 true，回 400 `PARTY_INVALID`（欄位 `requires_approval`），不變更既有密碼、申請或看房資格。從密碼切到審核須在同一個 `PATCH` 明確關閉密碼，從審核切到密碼須同時關閉審核，不出現無保護的中間狀態。資料庫以 `parties_join_mode_ck` 約束保證。隱藏維持獨立的可見性設定，不等於密碼。

### 14.1 進房與詳情

- `PUT /parties/{partyId}/visitors/me` 適用於一般與快速隊伍，契約沿用 `partyEnterQuickParty` 這個 operationId。需要 session，帶 `{character_id, password?}`，成功回 204。角色必須是帳號本人名下的有效角色。重送保留第一次進房時間，指定已在隊角色不改身分，同帳號仍有待審申請時也不建立額外的看房資格。
- 只開放 `RECRUITING` 與 `ACTIVE` 的公開隊伍。隱藏、關閉或不存在回 404 `PARTY_NOT_FOUND`。公會範圍的隊伍回 409 `PARTY_JOIN_METHOD_INVALID`。同帳號在本隊累計被踢三次回 403 `PARTY_KICK_LIMIT_REACHED`。
- `DELETE /parties/{partyId}/visitors/me` 離房，需要 session，回 204。移除帳號在本房的看房紀錄並撤銷狀態與隊聊訂閱，沒有看房紀錄也回 204。在隊帳號不受影響。
- 進房本身不改變遊戲頻道的可見性。詳情與公開卡片分別依 §10、§15 判斷。
- 詳情的 `viewer.is_visitor` 與狀態訂閱依同一份帳號資格判斷。成員優先，其次是待審申請，再來才是看房者。看房者可訂閱 `party:{id}`；`is_visitor=true` 不保證能聊天，須另有有效的隊聊起點（§14.3）。只有待審資格時不得訂閱任一房間。
- 手動或閒置隱藏時，按帳號撤銷非成員的 `party:{id}` 訂閱，保留看房紀錄與原本的密碼驗證（C81）。重新公開後可重新訂閱，期間若改密碼仍依 §14.2 重新驗證。

### 14.2 同帳號共用進房驗證

- 驗證範圍是同一帳號、同一隊伍。角色 A 驗證進房或直接用密碼加入後，角色 B 可免密碼進房或直接加入。§9 的 `password-checks` 授權可看詳情與直接加入，不代替進房驗證。要看房聊天可直接在進房請求帶密碼，無須先呼叫 `password-checks`。進房缺密碼或密碼錯誤分別回 403 `PARTY_PASSWORD_REQUIRED`、`PARTY_PASSWORD_INCORRECT`，比對前共用 §9 的限流。
- 看房期間由 `party_visitors.password_verified` 保存驗證結果。入隊時移除該角色的看房紀錄，直接加入者與以密碼申請並由免審核自動入隊者，將有效驗證記在 `party_members.quick_password_verified`。隊長免驗不產生驗證紀錄。資料庫約束 `party_members_quick_password_ck` 禁止已離隊成員與手動佔位保留驗證。
- 隊長新增或更換密碼時，同交易移除舊看房紀錄、清除在隊角色的驗證，按帳號撤銷失去資格者的狀態訂閱。在隊成員仍保留席位，之後主動離隊須重新驗證才能看房或再加入。取消密碼只清除驗證，保留看房紀錄。

### 14.3 看房者隊聊（C156）

- 資格：公開隊伍（一般與快速）的開放房，以及已用進房（`PUT /visitors/me`）通過密碼驗證的房間。單純 `password-checks`、送出申請都不產生隊聊資格。審核房與公會隊伍只給在隊者。匿名者先建立角色。
- 起點：進房時記下當下最新訊息編號為 `party_visitors.chat_after_id`，之前的訊息不讀、不顯示。重送進房不重算。空值代表沒有隊聊資格。發言只能用目前選取且有看房紀錄的角色，同帳號多個角色看房時讀取以最早的起點為準。
- 收回：離房、撤銷或清除看房紀錄（登出、過期、換密碼、關團）、改成需審核、隱藏都收回資格並撤銷隊聊訂閱。改成需審核時保留狀態訂閱，隱藏時另撤銷狀態訂閱。兩者都保留看房紀錄、清除聊天起點，恢復開放後需重新進房才可聊天。主動離隊後仍在可聊天的房間內看房時，帳號的隊聊資格與起點延續。最後一個角色離房後不能再讀取、訂閱或發言。重新進房重算起點，離開期間的訊息不補發。
- 轉為成員：直接加入或申請獲接受時，成員起點沿用同帳號的看房起點（同帳號已有成員時仍沿用原成員起點），並清除帳號在本房的看房紀錄。不補發看房前的訊息，也不重複訂閱。

### 14.4 身分轉換

- 審核房沒有密碼，申請和審核接受都不產生密碼驗證。自行取消最後一筆申請，或審核通過後主動離隊時，依當下房間設定恢復看房。密碼房走直接加入，驗證依 §14.2 處理。若隊長改成密碼房，待審申請依 §12 由系統取消，原成員離隊後須依新密碼重新驗證。
- 申請需等待審核時，移除同帳號在本房的看房紀錄，若帳號只有看房資格就撤銷狀態訂閱。免審核而自動接受時，入隊流程直接承接有效的隊聊起點與訂閱。自行取消最後一筆待審申請回到看房狀態，遭拒或系統自動取消則不自動恢復。隊長將自己的角色放進席位時也一併移除該角色的看房紀錄。
- 自行離隊時，先鎖帳號再依序取得角色共享鎖，鎖定隊伍後重新核對名單。在同一交易把仍有效的驗證帶回看房紀錄並清除成員的驗證。離隊後只要同帳號仍有角色在隊或具看房隊聊資格，就沿用原本的聊天起點與訂閱。只有一個角色且主動離隊後自動恢復看房時也適用。失去資格時依 §12 撤銷。
- 被踢或因編輯移出不恢復看房資格，最後一個在隊角色被移出時清除同帳號在本房的看房紀錄。被踢累計達三次也會清除看房紀錄，即使還有其他角色在隊，之後自行離隊或取消申請也不恢復看房資格。
- 訪客登出、過期或登入既有會員時不恢復看房。清除該訪客的看房紀錄、成員密碼驗證與 §9 的檢視授權，撤銷其狀態訂閱與原有的隊聊訂閱。只有關團才會因此清除全房資格（C85）。

## 15. 開放房頻道與跨房快速加入

**跨房快速加入（B-008／OS-32，C159）** 使用 `POST /parties/quick-join`，須有工作階段。JSON 物件可帶 `status`、`kind`、`type`、`time_scope`、`target`、`job_class_id`、`level`，語意同公開列表。無篩選傳 `{}`。不接受角色、指定房間、分頁、公會或其他欄位。

成功回 200 與 `{party_id, slot_id}`。沒有合格房間回 409 `PARTY_NO_COMPATIBLE_SLOT`，同帳號已有即時隊伍回 409 `PARTY_ACTIVITY_CONFLICT`，沒有目前角色回 409 `IDENTITY_CURRENT_CHARACTER_REQUIRED`。指定隊伍仍使用 `POST /parties/{partyId}/members`。

- **頻道顯示**。一般與快速隊伍只要在公開列表可見且免密碼、免審核，卡片和篩選結果就顯示遊戲頻道。移除 `show_channel_on_card` 開關。此規則不授予詳情、進房或隊聊資格。預約房可以顯示頻道，但不得參加跨房快速加入。
- **候選房間**。以工作階段目前角色與大廳當前的篩選條件取交集，涵蓋所有分頁。只選公開、可見、即時的開放房。即使 `time_scope=now` 包含已開始的預約，也須排除。公會、隱藏、已結束、密碼、審核、滿員和沒有合格開放空席的隊伍都不入選。角色須符合原入隊資格及至少一格開放空席的職業與等級條件。帳號已被踢達三次的隊伍不列入候選。
- **選房與入席**。先比在隊人數多，再比剩餘開放空位少，最後比建立時間早，時間相同依隊伍 ID 升序。空位只計尚未佔用且開放招募的席位。查詢不保留席位。後端在寫入交易內重驗目前角色、排他、房間與席位，依 C158 自動分配。若被搶先佔位而無法加入該房，依序改試下一間合格房，最多嘗試排序最前的 10 間（C172）。指定房間與席位的直接加入仍不得改配。
- **結果**。成功回傳實際房間與入席位置，連點或重送不得重複佔位。帳號已有即時隊伍時拒絕快速加入，保留原隊伍，不自動離隊或換角色。沒有合格房間時不入隊、不建立申請，使用者留在大廳並收到提示。

**交易與重驗**。先鎖帳號，重讀工作階段與目前角色，再鎖角色。依帳號檢查即時隊伍排他後，選出符合條件的房間。每次只鎖候選房及須連動的待審房間，按 ID 升序取得。鎖後重驗原篩選、加入方式、被踢次數與席位。當房已不適用時，回到隊伍上鎖前的儲存點再試下一間。成功時沿用直接入席、取消其他即時申請及通知事件流程。

**驗收例**。篩選指定目標後，甲、乙各有 4 人，丙有 5 人但目標不同。甲剩兩個開放空位，乙剩一個，先試乙。若乙的空位被搶走，改試甲，不能放寬篩選加入丙。若甲、乙原本都只剩一個開放空位，則先試較早建立的房間。

## 附錄：隊伍業務規則

> 本附錄定義隊伍的業務規則、狀態、限制與權限；已確認的補充決策見 [design/08](08-confirmed-decisions.md)。本附錄內的「§N」指本附錄的第 N 節。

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
- 持有效訪客 session 的玩家可以參與部分隊伍（見 §11）。

### 3. 狀態

| 狀態 | 意義 | 公開隊伍在公開搜尋可見 |
|---|---|---|
| `RECRUITING` | 招募中，至少有一個開放空位 | 是 |
| `ACTIVE` | 無開放空位，可能已滿員或剩餘空席都已關閉 | 是 |
| `HIDDEN` | 暫時隱藏（隊伍管理者手動，或系統因閒置自動隱藏） | 否 |
| `CLOSED` | 已關閉，唯讀 | 否 |

```
RECRUITING ⇄ ACTIVE        依是否仍有開放空位自動切換
RECRUITING / ACTIVE → HIDDEN   隊伍管理者手動隱藏，或閒置 1 小時自動隱藏
HIDDEN → RECRUITING / ACTIVE   手動隱藏由隊伍管理者重新顯示，閒置隱藏可因活動或有權成員確認而公開
任何未關閉狀態 → CLOSED        隊長解散，或閒置流程最終關閉
CLOSED                       唯讀，不能修改、不能重新顯示
```

- 席位增減會恢復閒置隱藏，手動隱藏則維持原狀，已關閉的隊伍不能修改。
- 建立時有開放空位為 `RECRUITING`，其餘為 `ACTIVE`，與是否預約無關。只剩兩個空席且都關閉時，隊伍仍保留，缺額為 0。重新開放其中一席後恢復招募（C158）。

### 4. 建立隊伍

手動建隊（`POST /parties`）依下列規則處理。

1. 必須指定建立者名下仍啟用的角色當隊長，佔第一格。
2. 隊伍類型與目標必須相符（§1.1）。
3. 席位：至少 1 格、最多 6 格；人數上限永遠等於席位數。
4. 隊長可把自己的其他角色放進空席位。同一角色不能同時佔兩格。建立時用 `slots[i].character_id` 指定（C155）：第一席固定是隊長，不能指定；角色必須是建立者名下仍啟用的角色，不能是隊長本人、不能重複；免職業與等級條件，其他限制（同帳號即時隊伍排他、六席上限）照常。建房、席位與初始成員在同一個交易完成，第一次讀取與首次發布的列表失效事件就是完整名單，不發入隊事件與個人通知。任何一項不合法就整筆失敗，不留下隊伍、成員或招募通知；公會配對建隊不使用這個欄位。
5. 設定「加入需要密碼」時必須提供密碼；關閉時清除密碼。密碼與審核不可同時開啟（C157）。
6. 「允許未綁 Discord 的參與者」（`allow_unlinked`）未指定時預設為允許。

#### 4.1 時間欄位

| 欄位 | 預設 |
|---|---|
| `scheduled_at` | 空值代表即時隊伍 |
| `active_until` | 手動建隊為現在（預約隊伍為 `scheduled_at`）加 24 小時，公會配對建隊為 `scheduled_at` 加 2 小時 |

- 不設 `recruit_until` 欄位；隊伍閒置一小時後自動隱藏（已確認 Q10，C35）。
- 即時公開隊伍不能改成預約隊伍（要改就另建預約隊伍）；預約隊伍可改成「現在」開始（已確認 Q23，規則見本文 §3）。

#### 4.2 公會配對建隊

- 每週排程或會長、幹部確認草案時，依名單直接建立公會預約 BOSS 隊伍。以 BOSS 名稱作隊名，無密碼、免審核，`allow_unlinked` 取公會最新 `require_discord` 的反值。公會預設不要求綁定，會長與幹部可在 BOSS 設定修改（C103、C111、C114）。
- 會長與幹部可在確認時換隊長、替換整隊席位人選。手動指派可以納入未填偏好、已撤回參加、未選該 BOSS 或時段的角色。同帳號多角色可同日、同隊，同一角色可跨隊，但在同隊只能佔一格。隊長保留核定席位，可以在第一格以外。
- 手動覆寫保留草案的 BOSS、時段、等級門檻、人數與職業範本。送出的名單須包含隊長、達到最低人數並填滿必要席位。本週只補配或確認尚未開打的場次（C109、C112）。
- 確認前只查一次既有佔席。已在同公會、同週期的`RECRUITING` 或 `ACTIVE` 預約 BOSS 隊伍佔席的角色，從名單剔除。確認時重驗 BOSS 啟用狀態及留隊者的會員資格、角色啟用狀態、等級、職業與最新 Discord 要求。資格不符就整筆拒絕並保留草案，供換人或重算（C104、C109）。
- 若剔除隊長，由調位前席位順序最前的留隊者接任。可在隊內調位補足必要職業，仍缺必要職業或未達最低人數就移除整隊。沒有隊伍留下時取消草案（C110）。
- 建隊後滿員為 `ACTIVE`，有空席為 `RECRUITING`（C41）。公會收到 `guild.match.completed`，每個入選帳號每隊收到一則 `guild.match.assigned`，只列該帳號在該隊的角色。未生成任何隊伍時不列入生成歷史，也不發配對通知（C113、C114）。

### 5. 席位

- 每格可設職業（`job_class`）、等級區間（`min_level`～`max_level`，範圍見 [跨模組欄位範圍](01-system-architecture.md#附錄跨模組欄位範圍)）、招募開關（`is_open`）、備註；一般房不再採用必要位置（`is_required`，C158）。
- 隊伍目前人數 = 已佔用的席位數。
- 隊長必須留在隊內，可以換格。要結束隊伍就解散。
- 單格刪除只允許空位。整隊編輯可在同一次儲存中先換位或明確移出原成員，再刪格。
- 單格編輯不能清空或替換已有角色或訪客的席位。踢人、離隊或整隊編輯會一併處理該角色的活動佔用與申請。手動佔位可直接編輯或由管理者移除。
- 隊長可直接將自己的有效角色放進空席位，仍須遵守活動排他、六格上限及同隊角色唯一。其他玩家依加入方式申請或直接入席，換格與交換走整包編輯。
- 新增、修改、刪除席位、整隊編輯與切換未佔用席位的招募開關遵循相同權限。一般與快速隊伍限隊長操作，公會隊伍另允許該公會的會長與幹部（C158）。只有隊長能直接放入自己的角色。
- 已關閉的隊伍不能新增、修改、刪除席位或踢人。
- 隊伍詳情的席位會顯示佔用者的名稱、玩家代碼、職業、等級。
- 隊伍、席位、成員任何變動都會讓隊伍版本號（`revision`）加一。

### 6. 申請與加入

#### 6.1 申請

1. 必須指定自己名下、啟用中的角色。
2. 隊伍設定要求綁定 Discord 時，訪客與未綁定的會員都不能申請。
3. 有密碼的隊伍需提供正確密碼；隊長帳號本人免密碼。
4. 可指定偏好席位，但只是偏好，不保證分到該格；指定的席位必須屬於此隊伍。
5. 角色必須至少符合一個目前**開放招募且空著**的席位（職業、等級全部符合）。不會因為還有容量就自動多開席位。
6. 需要審核時建立待審申請，有活動衝突則立即取消。不需要審核時同交易接受，有活動衝突則整筆失敗。

「我的待審申請」列表列出目前帳號所有待審中的申請，每筆附隊伍摘要。

#### 6.2 審核

- 隊長可以審核；公會隊伍另允許會長／幹部。已關閉的隊伍不能審核。
- 接受前重新確認申請角色仍存在、屬於原申請人、仍為啟用。不符合就不能接受，申請維持待審（隊長仍可拒絕、申請人仍可取消；角色重新啟用後可再接受）。
- 接受時從「所有開放招募且空著並符合條件」的席位挑最合適的一格，優先順序（C158 移除一般房必要席位優先權）：
  1. 有明確職業要求且符合者，優先於不限職業者
  2. 等級區間較窄者
  3. 席位順序較前者
- 其他原本指向同一格的待審申請，依申請先後重新判斷：還有其他符合的空位就保留待審並改指向該格；沒有就自動取消並通知申請人。
- 拒絕：申請改為已拒絕，不延長招募時間。

#### 6.3 活動排他

- 同帳號可用多個角色加入同一支即時隊伍，同時只能在一支即時隊伍佔位。隱藏、角色停用與切換目前角色都不釋放佔用。
- 加入未來才開始的預約隊伍不佔用，可以同時排多個預約隊伍。
- 快速隊伍也算即時隊伍，加入多個即時隊伍互相排他（C37）。
- 建立、加入或開始即時隊伍時，取消同帳號所有角色在其他即時隊伍的待審申請（`ACCEPTED_ELSEWHERE`），逐筆通知。仍可申請同一隊伍的其他空位。
- 帳號的最後一個角色離隊、被移出或隊伍關閉時才釋放佔用。
- 例如 A 申請甲隊、分身 B 申請乙隊和預約隊丙。甲先接受 A，乙的申請自動取消，丙的申請保留。B 再申請另一支需審核的即時隊伍，申請直接回已取消。兩隊並發審核也只有先入隊的一方能保留席位（C71）。
- 訪客的隊伍佔用保留至離隊、被移出、隊伍關閉或訪客身分結束。註冊新會員時保留佔用（C46、C84）。

### 7. 離隊與踢人

- 隊長可以踢其他成員；成員可以自己離開。公會隊伍另允許會長／幹部踢人。
- 隊長不能踢自己或主動離隊，要結束隊伍只能解散。訪客隊長結束身分時依 §11 自動交接。
- 移出後重算人數與狀態。可見或閒置隱藏的隊伍有開放空位就回到 `RECRUITING`，手動隱藏的保持隱藏。
- 通知：成員離開時隊伍房間即時更新，另通知隊長（不通知自己）；被踢時也通知被踢者本人。

### 8. 檢視、密碼與遊戲頻道

- 未關團時，能管理該隊伍的人（隊長、公會隊伍的會長／幹部）看得到隊伍密碼；其他人看不到。
- 密碼房依本文 §9 核對檢視權。`password-checks` 成功後可看詳情、直接入席，仍須主動進房並通過進房驗證才有看房者隊聊資格。
- 遊戲頻道（`channel`，1～4 位數字）的詳情權限見本文 §10。公開房間卡與篩選結果依本文 §15 顯示開放房頻道（C159）。

### 9. 公會限定隊伍

- 手動建隊限該公會現任成員。公會配對可由每週排程或會長、幹部確認草案後建隊（§4.2）。
- 讀取、修改、刪除、驗證密碼、申請、審核、席位操作、在待審申請列表中出現、收到即時更新，都需要目前仍是該公會成員。公會資訊缺漏或矛盾時一律拒絕。
- 隊長、該公會會長與幹部可以管理公會隊伍，包含依 ID 編輯隱藏隊伍。關團後即使有管理職務也只能依關團當時的在隊資格讀取，不能編輯。一般成員可查看及申請可見的隊伍。
- 公開搜尋及近期活動不列公會隊伍。公會列表與個人列表規則見本文 §6。離會、被踢或公會解散後，保留紀錄但不顯示該公會的隊伍、申請、詳情及參與歷史（C90、C91）。
- 公會隊伍不開放訪客。
- 離會或被踢時，從該公會所有未關閉的隊伍移出該帳號的全部角色並重算人數。隊長離會時依席位順序交給第一位其他帳號的玩家，跳過手動佔位，只透過隊伍更新告知。無人接任以 `EMPTY` 關團。若整個公會解散，包含最後一人離開，一律用 `GUILD_DISBANDED`，既有關閉紀錄不變（C40、C92）。
- 公會列表、配對與行事曆見 [公會業務規則](04-guild.md#附錄公會業務規則)。

### 10. 快速隊伍

- 席位只代表空位開／關與是否佔用，**沒有**職業、等級、必要等加入條件；修改快速隊伍設定時這些條件會被清除。人數上限 = 保留的席位數。
- 建立者是房主（HOST），負責審核、踢人、修改設定、關閉。
- 加入方式：開放、密碼、審核三種。審核制下申請建立待審；接受時同樣重新確認申請角色仍有效（§6.2）。
- 已入隊的角色重送加入請求不重複入席，指定不同席位時回 409 `PARTY_ALREADY_MEMBER`（本文 §12）。
- 快速隊伍也受活動排他限制（C37）。
- 公開一般與快速隊伍都允許看房。開放房與進房驗證成功的密碼房可從進房起收發隊聊，審核房只允許在隊者聊天（本文 §14.3，C156）。
- 快速開放房的詳情公開遊戲頻道。密碼房與審核房僅成員及管理者可見。
- 訪客佔位者若同時提供職業與等級，席位顯示比照一般隊伍；只提供其一則只顯示暱稱。這只影響顯示，不影響誰能加入。
- 閒置提醒只發給房主，確認仍在也由房主進行；找不到房主時不提醒，直接以 `LEADER_EXPIRED` 關閉。
- 在隊的帳號可持續訂閱聊天房，前端在房外顯示提示。每則訊息只發布一次（C34）。

### 11. 訪客帳號（設計決策見 design/08 C3～C7、C24、C84～C86）

- 可以參與公開即時隊伍（一般與快速）。預約隊伍與公會隊伍不開放，詳見 design/02 §5。
- 訪客以暱稱（最多 20 字）、職業、等級作為顯示資料；訪客 session 採滑動 24 小時（C4），過期後重新建立會得到新身分。
- 訪客可以：建立隊伍並擔任隊長、申請或加入隊伍（訪客與登入者互相申請對方的隊伍都可以）、以隊長身分做所有管理（審核、踢人、關閉、確認仍在、修改不涉及排程的設定）、在參與的隊伍聊天。
- 訪客同樣受活動排他限制；審核制隊伍的待審申請不佔用，接受時才佔用。
- 訪客的通知與會員一樣存 PostgreSQL（見 [design/05 §3](05-realtime-notification-chat.md#3-通知)），隨訪客帳號清除一起刪除。
- **註冊新會員**時，原帳號直接升級。角色、隊伍、申請、看房資格及歷史都保留。
- **登出、過期或登入既有會員**時，訪客身分結束。登出會員本身不會離隊。再次登入該會員時，沿用會員自己的席位、申請與歷史，不接收訪客資料。
  - 取消訪客全部待審申請（`GUEST_EXPIRED`），不發取消通知。清除訪客本人的看房紀錄與密碼驗證，其他帳號不必重新驗證。
  - 訪客隊員以 `GUEST_EXPIRED` 離隊，不計入被踢次數，隊長收到離隊通知。若離開的是訪客隊長，按席位順序交給第一位其他玩家，跳過手動佔位。交接成功時沿用 `GUEST_EXPIRED`，接任者只看到隊伍更新。
  - 舊版曾在訪客登入既有會員時刪除原隊長席位。若處理訪客離隊時發現隊伍已缺少隊長，就按同一規則補交接，排除正在離隊的人。手動隱藏的隊伍交接後維持隱藏，不發送給舊隊長或接任者的個人通知。
  - 無人接任才以 `LEADER_EXPIRED` 關團。此時所有在隊紀錄都記為 `PARTY_CLOSED`，清除全房看房資格與隊聊，依關團規則通知其他待審申請人。事件與通知見本文 §3.2。
  - 訪客發言保留原角色與時間，依原期限清除。登入既有會員時，前端用登入回應 `guest_ended` 的 `left_party` 和 `cancelled_applications` 提示一次，不留個人通知。未結束訪客身分時欄位為 `null`。
  - 結束身分、取消申請、離隊、交接或關團都在身分交易內完成。任一步驟失敗時一併回滾。

### 12. 整隊編輯與衝突

整隊編輯送出最終席位與現有名單、編輯開始時的版本號，以及每格原本的佔用狀態。房間設定由 PATCH 另外儲存，欄位與操作範例見本文 §13。

- 版本號不同但沒有撞到下列硬衝突：回「版本衝突」，前端可以刷新後（若使用者編輯的內容不受影響）自動重送一次。
- 硬衝突（不能自動覆蓋或重送，需隊長看過最新內容再確認）：
  - 正在修改的席位，期間被新成員佔用
  - 正在修改的席位，期間佔用者換人
  - 打算刪除的席位，期間被新成員佔用
- 有人離開造成席位變空，不算硬衝突。
- 省略某格的佔用者即保留原成員，明確清空或指定移出才會清空。不能只靠刪格或覆蓋席位移出成員。
- 成員可以換格或互換，只有隊長角色免驗目標席位的職業與等級。隊長必須留在隊伍中，換格不轉移隊長身分。
- 同一席位 ID 或成員 ID 不能出現兩次。可新增、改名、移動及移除手動佔位，加入新角色仍走原有入隊流程。
- 明確移出的角色視為離隊，取消他在本隊的申請、釋放活動佔用並通知本人，不累計被踢次數。仍留在隊伍中的角色，原本的加入時間與狀態不變。

### 13. 閒置與自動關閉

| 階段 | 條件 | 結果 |
|---|---|---|
| 第一次提醒 | 公開中的隊伍閒置滿 60 分鐘但未滿 115 分鐘，預約隊伍從開始及最後活動較晚者起算 | 隱藏並提醒，快速隊伍只提醒房主 |
| 最後提醒 | 閒置滿 115 分鐘，且尚未發最後提醒 | 隱藏並發最後提醒，保留至少 5 分鐘 |
| 關閉 | 閒置滿 120 分鐘，最後提醒也已滿 5 分鐘，期間沒有新活動 | 關閉並通知 |

- 系統每分鐘檢查一次，延遲時依 §3 補發最後提醒。
- 一般隊伍任一在隊帳號、快速隊伍房主可由提醒呼叫 `POST /parties/{partyId}/liveness`，成功回 204。自動隱藏時恢復公開並重新計時。手動隱藏仍不公開且暫停計時。快速隊伍的其他成員按確認回 403 `ACCESS_FORBIDDEN`，發言則算活動。
- 關閉前要以當下狀態再確認一次，不能關掉剛確認仍在的隊伍。
- 重新顯示只能用在隱藏中的隊伍，不能讓已關閉的隊伍復活。
- 隊伍已不存在、已關閉或已離隊時，按提醒回 404 `PARTY_IDLE_ACTION_EXPIRED`，前端靜默處理。

### 14. 解散與關閉

- 隊長可以解散；公會隊伍另允許會長／幹部；管理員可強制關閉任何未結束隊伍，原因為 `ADMIN`。包含已在隊的操作者在內，所有在隊帳號都收到通知，通知不顯示操作者。查無或已關閉回 404（C133）。
- 關閉後：釋放所有成員的活動佔用、取消待審申請、通知隊伍與成員。
- 隊長或公會管理者呼叫 `DELETE /parties/{partyId}` 成功回 204。關團時仍在隊的帳號可在 72 小時內查看，公會隊伍限現任會員。唯讀詳情依 `party.member_periods_v` 的 `PARTY_CLOSED` 還原最後席位，「我的隊伍」和公會歷史摘要以相同名單顯示隊長、人數與可用空位。手動佔位計入，較早離隊者不列入。角色資料仍讀取最新檔案，檢視不恢復管理、訂閱或聊天資格（C83）。
- 關團、成員離隊和取消待審共用時間，取目前時間、在隊席位最晚加入時間及待審申請最晚建立時間三者的最大值。因離會無人接任而以 `EMPTY` 關閉時，另以離會者的離隊時間作為下限，避免主機時鐘誤差造成時間倒置。訪客清除遵守 [身分與工作階段 §5.5](02-identity-and-session.md#55-清除) 的保留期限。
- 隊伍訂閱被撤銷時，先清除本機隊伍與聊天狀態，再以 `GET /parties/{partyId}` 重讀。若回 `CLOSED` 就顯示原因和唯讀名單。不得等待房間事件才更新畫面，見 [即時事件](05-realtime-notification-chat.md)。

### 15. 列表與搜尋

- 公開搜尋只顯示 `RECRUITING`／`ACTIVE` 的公開隊伍。
- 公開卡片可直接預覽開放空位的招募條件與在隊角色（本文 §6），密碼房也適用。預覽不公開備註、密碼、受限頻道或聊天內容。不授予詳情、進房或訂閱資格，也不建立看房紀錄或申請。
- 跨房快速加入沿用大廳篩選條件，但只考慮目前角色能入席的公開即時開放房。排序與搶位處理見[本文 §15](#15-開放房頻道與跨房快速加入)（C159）。
- 未指定類型時，搜尋涵蓋所有種類（含快速隊伍），供跨類型以名稱搜尋。
- 狀態篩選不分大小寫、忽略前後空白。
- 「現在」範圍只列真正進行中的活動：即時隊伍未關閉者；預約隊伍已過開始時間且未過有效期限者。
- 目標篩選以顯示名稱比對。
- 「我的隊伍」列出自己參與且未關閉的隊伍（含隱藏），以及 72 小時內關團當下仍在隊的隊伍。公會隊伍另須符合 §9。
- 剛建立或更新的隊伍，必須在搜尋與「我的隊伍」立刻看得到（design/08 C17）。

### 16. 參與歷史

- 個人參與歷史以帳號為單位：同一帳號多個角色參加同一隊伍只算一筆；只要曾是隊長，就記為隊長。 公會隊伍只顯示目前仍是該公會成員的紀錄。
- 只顯示最近 7 天內仍有參與的隊伍；依加入時間新到舊排列。離隊或被踢後紀錄保留，之後別人在該隊的活動不會延長已離隊者的顯示期間。
- 顯示隊名、類型、首次加入日期、角色（隊長／成員）、最後一次離隊當下的人數（仍在隊時顯示目前人數）。不含密碼與訪客身分。
- 關團、取消申請與停用角色不會移除參與歷史。整隊關閉滿 7 天刪除隊伍（C174）或永久刪除帳號時移除對應紀錄。訪客登入既有會員時，訪客歷史不轉入會員帳號。

### 17. 隊伍聊天

- 在隊帳號與符合[看房隊聊資格](#143-看房者隊聊c156)的帳號可以讀取。發言要以目前角色的資格判斷。隊伍關閉後不能再聊天。
- 只讀取本次入隊或進房起點之後的訊息，最近 100 則、最長 24 小時。看房轉成員、主動離隊轉為可聊天的看房者時，都沿用有效起點。其他聊天規則見 [通知、聊天與即時更新業務規則](05-realtime-notification-chat.md#附錄通知聊天與即時更新業務規則)。

### 18. 已移除或未提供的功能

- `raid` 不作為獨立資源；Boss 清單作為 `BOSS`／`GROUP` 的目標選項。
- 封鎖名單、準備確認（ready-check）雖有程式但從未開放，不屬於現行功能。
- 隊伍攻略小工具（成員共享的計數器等狀態）的規則見 [攻略業務規則](06-supporting-modules.md#附錄攻略業務規則)。
