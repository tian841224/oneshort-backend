# Guild 模組規格書

**路徑**：`internal/guild/`（公會限定隊伍的建立路由則掛在 `internal/party` 的 `/guilds/:id/parties`，見下方「與 party 模組的邊界」）
**功能**：公會、成員與角色、公告、聊天室、成員 BOSS/時段偏好、BOSS 自動配對（含手動配對草案）、公會行事曆

完整 endpoint 清單見 [features.md](../features.md)；短路徑相對 `/api/v2`。目前 runtime 的完整流程、migration `0049` 與驗證來源見 [guild-workflows.md](../guild-workflows.md)。

---

## 領域實體

### Guild

```go
type Guild struct {
    ID          uuid.UUID
    Name        string
    Slug        string     // 由目前名稱 + guildID 產生；更新公會資料時重新計算
    Description *string    // 經 HTML sanitize
    IconURL     *string
    JoinMode    string     // APPROVAL | PASSWORD | OPEN
    MemberLimit *int32     // nil 或 <=0 視為無上限
    MinLevel    *int16
    CreatedBy   uuid.UUID
    IsActive    bool       // 解散或人數歸零後設為 false
    MemberCount int32
    CurrentRole *string    // 查詢者目前在此公會的角色（非成員為 nil）
    Membership  *Member    // 查詢者的 membership 摘要
    Officers    []Member   // LEADER + OFFICER 名單
    CreatedAt   time.Time
    UpdatedAt   time.Time
}
```

### Member

```go
type Member struct {
    GuildID     uuid.UUID
    UserID      uuid.UUID   // 即 actor_id
    Role        string      // LEADER | OFFICER | MEMBER，一律以大寫儲存/比對
    DisplayName string      // 該 actor 目前 active 角色中，優先順序 is_primary DESC, level DESC, created_at ASC 取第一筆的 game_name
    JoinedAt    time.Time
    Characters  []CharacterProfile
}
```

### JoinRequest / Announcement / MemberPreference / BossConfig

- `JoinRequest`：`PENDING` / `APPROVED` / `REJECTED`；只有 `JoinMode = APPROVAL` 才會產生。
- `Announcement`：`title` + `body`（HTML sanitize 後儲存），支援置頂 `pinned`。
- `MemberPreference`：以角色（`character_id`）為單位儲存 BOSS 偏好順位與時段；`CharacterPreferences` 是新格式，`BossIDs` / `TimeSlots` / `CharacterIDs` 為舊版共同偏好格式的相容欄位（讀寫時互相展開，見下方「成員偏好」）。`AutoSchedule` 為 opt-out 語意：`nil` / `true` 代表參與自動配對，明確 `false` 時需該目標週期的 `confirmed_this_week=true` 才納入。Confirmation 存在 cycle-keyed table，不是永久寫入偏好 JSON。
- `BossConfig`：公會層級的 BOSS 預設設定（啟用狀態、`max_members`、`min_level`、`job_slots` 模板），供自動配對使用；`min_level` 合法範圍 `1`-`200`（binding `min=1,max=200`）。單一職業需求可用 `job_classes` 放多個職業條件，自動配對視為 OR（符合其中一個即可填入）；`count` 是最低需求人數，`max_count` 是該需求可收上限、必須介於 `count` 與 `max_members` 之間，未提供時沿用 `count`（維持舊設定的精確人數限制）；舊的 `job_class` 單職業欄位仍接受並正規化為單元素 `job_classes`。

### GuildParty / GuildPartySlot

`internal/party` 的 `Party` / `PartySlot` 加上 `visibility = 'GUILD'` 與 `guild_id` 後即為公會限定隊伍，另以 `generated_by_match` 布林欄位區分「自動配對生成」與「手動建立」；`guild` 模組透過 `ListGuildParties` 對 `parties` 表做唯讀查詢並附帶解析後的 leader 名稱/職業與 slot 明細，不擁有獨立的隊伍實體表。公開 `/parties` 列表查詢只回傳 `visibility = 'PUBLIC'`（或 NULL）的隊伍，guild-only party 不會出現在公開列表。

---

## 角色與權限（Role / Permission）

| 角色 | 說明 |
|------|------|
| `LEADER` | 每個公會恰好一人；可編輯公會設定、解散公會、轉讓會長、變更成員角色（`OFFICER`/`MEMBER` 互轉，不能直接指定 `LEADER`——轉讓走專屬的 `TransferLeadership`）、審核加入申請、管理公告與 BOSS 設定、執行自動配對 |
| `OFFICER` | 可審核加入申請、管理公告（僅能編輯/刪除自己發布的；`LEADER` 可管理任何人發布的）、管理 BOSS 設定與執行自動配對、查看 `ListBossMemberSettings`；不能踢除其他 `OFFICER` 或 `LEADER`、不能變更成員角色、不能解散/編輯公會 |
| `MEMBER` | 可查看成員列表、公告、聊天室、自己的偏好設定與行事曆、公會隊伍列表；不能管理性操作 |

**成員變更的交易內授權（check-then-act 防線）**：`KickMember`、`ChangeMemberRole`、`TransferLeadership`、`DisbandGuild` 的角色規則（`authorizeKick`／`authorizeRoleChange`／`authorizeLeadershipTransfer`／`authorizeDisband`，定義於 `internal/guild/member_authorization.go`，內含 `canKick` 矩陣）由 use case 擁有，以 `MemberMutationGuard` 傳給 repository。repository 在變更交易內依固定順序加鎖——先 `lockActiveGuildTx` 鎖公會列，再以單一 `SELECT ... ORDER BY user_id FOR UPDATE` 鎖住 actor 與 target 成員列——然後用鎖定後的列呼叫 guard；不符回既有 sentinel（`ErrInsufficientPermission`；actor 已不在公會亦同，target 不存在回 `ErrGuildMemberNotFound`），HTTP 對應不變。use case 仍在交易外以未鎖定讀取預檢（`requireMember`／`requireOfficer`／`requireRole`），但僅作快速拒絕（避免無權限者排隊搶公會鎖），**不是**授權依據；預檢通過後角色被並行交易改變（例如會長同時改角色與轉讓、幹部踢人時目標剛被轉讓為會長、被降級的會長仍嘗試解散）一律以交易內的結果為準。repository 對 guard 採 fail-closed：缺 guard、缺 actor、缺必要 target 都拒絕。

**其餘需要角色的寫入同樣在交易內授權**：審核加入申請（`ReviewJoinRequest`）、編輯公會設定（`UpdateGuild`）、公告建立／更新／刪除／置頂、BOSS 設定（`UpsertBossConfigs`）、成員偏好（`UpsertPreference`）、手動配對草案與確認（`CreateMatchDraft`、`CancelCurrentMatchDraft`、`GenerateMatchRun`）、以使用者身分產生配對（`PersistGeneratedMatchRun` 帶 actor）都走 `repository_authorization.go` 的 `withAuthorizedGuildTx`：同一交易內先 `lockActiveGuildTx` 鎖公會列，再以 `SELECT ... FOR SHARE` 讀取 actor 成員列，呼叫 use case 提供的 guard，通過後才執行寫入；缺 guard、actor id 為空或 actor 已不在公會一律拒絕（`ErrInsufficientPermission`，HTTP 對應不變）。規則定義於 `member_authorization.go`：`authorizeMember`（偏好）、`authorizeOfficer`（審核、公告建立／置頂、BOSS 設定、配對）、`authorizeLeader`（編輯公會設定）、`authorizeAnnouncementEdit`（公告更新／刪除）。

- **為何持有公會列鎖就足以固定 actor 角色**：所有寫入 `guild_members` 的交易（加入、離會、踢人、改角色、轉讓、解散、審核通過、`admin.ForceDisbandGuild`）都先取得公會列鎖，且本交易持有它直到 commit，所以這些交易不可能與本交易並行；公會列鎖等同每公會的成員列互斥鎖（見 `pkg/database/lock_order.go`）。額外對 actor 那一列加 `FOR SHARE` 是縱深防禦（一列、同鎖序），未來若有寫入者漏取公會列鎖也不會在此交易中改掉 actor 角色；因此不需要像踢人／改角色那樣以 `FOR UPDATE` 鎖成員列。
- **依角色決定的行為在交易內計算**：公告更新／刪除不再由 use case 預先算好 `allowAnyAuthor`；repository 鎖定公會、actor 與公告作者列後呼叫 `AnnouncementGuard(actor, author)`——幹部只能動自己的公告，`LEADER` 可動任何人的；公告不存在（含別的公會的公告 id）時 guard 先檢查 actor，非幹部拿到 `ErrInsufficientPermission` 而非 `ErrAnnouncementNotFound`，不可探測 id。
- **跨公會資源（IDOR）**：授權一律對路徑上的公會 id，且所有資源查詢與寫入的 `WHERE` 都同時限定 `guild_id`（公告、加入申請、配對 run、BOSS 設定、偏好皆然；偏好只以已驗證的 actor 為 `user_id`，角色須為 actor 自己的啟用角色），因此用 A 公會的身分帶 B 公會的資源 id 只會得到 not found（`ErrAnnouncementNotFound`／`ErrJoinRequestNotFound`／`ErrMatchDraftNotFound`），B 的資料不變。
- **審核加入申請的鎖序**：原本先鎖申請列再鎖公會列，與其他公會交易相反，可能與成員異動死鎖；現在先公會列、再 actor 成員列、再申請列（入會人數檢查在已持有的公會鎖下以唯讀方式進行，不再升級鎖）。
- **排程配對（cron）**：`PersistGeneratedMatchRun` 的 `actorID == nil` 只接受 `triggered_by = CRON`，仍先鎖公會列但沒有 actor 可授權；其他無 actor 的呼叫會被拒絕。此大型交易的其餘部分（存在性檢查、建隊、寫 run）未重構，只加入前置的鎖定與授權。
- **未涵蓋**：公會聊天室寫入（`PostChatMessage`）寫的是 Redis stream，無法與 DB 交易同原子；僅在 use case 以成員預檢，被踢後的極短窗口內仍可能多送一則訊息，WebSocket 私有房間訂閱另行以 primary 讀取檢查成員資格。`PersistMatchRun`／`CreateGeneratedParties` 是沒有 actor 的內部原語（無 production 呼叫端），不得從使用者可達的路徑呼叫。唯讀端點（`ListJoinRequests`、`GetCurrentMatchDraft`、`ListBossMemberSettings` 等）的幹部預檢仍是未鎖定讀取，不涉及寫入。

**會長唯一不變量**：任何會改角色或移除成員的交易（`UpdateMemberRole`、`SwapLeadership`、`RemoveMember`／`RemoveMemberAuthorized`）在寫入後、commit 前重數 `LEADER`；公會仍有成員卻不是恰好一位 `LEADER` 時回 `ErrGuildLeaderInvariant` 並 rollback（HTTP 走 500 並記錄，因為這代表程式缺陷而非呼叫端錯誤）。成員歸零（公會隨之停用）不受此限。交易開始前就已違反不變量的歷史壞資料公會不套用此檢查，以免成員無法離開，需另行修復資料；DB 層尚無「每公會至多一位 LEADER」的 partial unique index（需 migration，未在本次範圍）。鎖順序統一為「公會列 → 成員列（依 `user_id` 升冪）」，與離會、解散、偏好、配對寫入一致。

**與隊伍交易的鎖順序（避免 `40P01`）**：全域順序為 `guilds` → `guild_members` → `parties`（多隊依 `id` 升序、同一語句鎖定）→ `party_slots` → `party_applications` → `characters` → leaf 表，權威說明見 `pkg/database/lock_order.go`，隊伍側見 [party.md](party.md#sql-交易鎖順序與死鎖處理)。公會交易碰到隊伍列時一律先鎖隊伍再處理後續表：成員離開／被踢（`evictGuildMemberFromRecruitingPartySlotsTx`）先以 `ORDER BY p.id FOR UPDATE OF p` 鎖住該成員仍占席的招募中公會隊伍，再只對這些隊伍清除席位並重算人數；`DisbandGuild`、`admin.ForceDisbandGuild` 與生成隊伍過期（`expirePastGeneratedPartiesTx`、`ExpirePastGeneratedParties`）先 `SELECT id ... ORDER BY id FOR UPDATE` 再 `UPDATE ... WHERE id = ANY(已鎖定 id)`。`admin.ForceDisbandGuild` 與 `DisbandGuild` 一樣先鎖公會列（不帶 `is_active` 條件，所以不存在或已停用的公會維持原本「無錯誤、無變更」的行為）。離會、解散、`ForceDisbandGuild` 與過期這幾個 callback 都用 opt-in 的 `WithTxRetry` 作為第二道防線（交易內不寫 Redis；離會的 Redis 快取失效在交易外，callback 開頭重置 `LeaveOutcome` 與被清除的隊伍 id）。成員離開在清除席位（隊伍鎖）之後才晉升下一任會長（寫 `guild_members`）：所有成員列的鎖定者都先持有公會列，而此交易已擁有它，隊伍交易也不會等待成員列，所以不形成循環。

`踢人矩陣`（`canKick`）：`LEADER` 可踢 `OFFICER`/`MEMBER`；`OFFICER` 只能踢 `MEMBER`；任何角色都不能踢 `LEADER`，且不能踢自己（本人離開走 `LeaveGuild`；會長離開時會自動接班，也可先用 `TransferLeadership` 指定繼任者）。

**多公會成員身份**：同一 actor 可以同時加入多個公會；migration `0032` 已移除 `idx_guild_members_one_active_guild`。同一公會重複加入仍回 `ErrAlreadyGuildMember`。`GET /guilds/me` 回傳 `guilds`，並保留指向最近加入公會的 legacy `guild` / `membership` pair。

**會長離開/被清空的自動接班**：`LeaveGuild`／`RemoveMember` 若移除的是 `LEADER`，會依 `OFFICER` 優先、其次 `joined_at` 最早，自動指派下一位接班；若移除後成員數歸零，公會標記 `is_active = false`（視同解散，`GuildInactive = true`），不會留下 0 人但 `is_active = true` 的殭屍公會。

**加入模式（`join_mode`）**：
- `OPEN`：直接加入，通過人數上限檢查即成功。
- `PASSWORD`：需驗證公會密碼（bcrypt 比對），通過後直接加入。
- `APPROVAL`：建立 `JoinRequest`（`PENDING`），需幹部審核。

直接加入與 APPROVAL 審核通過時，都在 membership 寫入的 DB transaction 內先鎖住 active guild，再以獨立 SQL statement 讀取目前會員數並檢查 `member_limit`，超過上限回 `ErrGuildMemberLimitReached`。不能把 COUNT subquery 放在同一個 `SELECT ... FOR UPDATE`，因為 READ COMMITTED 的 statement snapshot 可能在等待前一個入會 transaction 前就已建立，仍會併發超收。公會 `min_level` 目前只是 profile metadata，入會不檢查角色等級；配對用 BOSS `min_level` 才是候選硬限制。

**授權與解散**：membership / role 授權讀 primary 並要求 active guild；一般顯示列表可用 reader，但不能讓 replica lag 重新授權已離會或降職的 actor。解散會停用公會、移除會員並關閉所有非 CLOSED 的 guild-visible 隊伍（含 EXPIRED），發出 guild / actor invalidation。

---

## 公會限定隊伍規則

- 建立公會隊伍走 `POST /api/v2/guilds/:id/parties`（**由 `internal/party` 模組註冊在同一個 `/guilds` router group 下**，不是 `guild` handler 自己的路由），呼叫時強制設定 `visibility = GUILD` 且帶入 `guild_id`；`party.UseCase.CreateParty` 內部透過 `guild.UseCase.IsActorInGuild` 驗證發起者是否為該公會成員，非成員回 `ErrGuildMembershipRequired`（403）。
- 幹部與會長可管理該公會底下所有 `visibility = GUILD` 的隊伍（含手動建立與自動配對生成的），一般成員可查看 / 申請，若自己是隊長則仍可管理自己的隊伍——此檢查同樣透過 `guild.UseCase.IsActorGuildOfficer` 跨模組呼叫完成。
- guild-only party 的讀取、更新、刪除、密碼驗證、申請、審核、slot 操作、`GET /applications/me` 摘要與 WebSocket party room 訂閱，都需通過公會成員檢查。HTTP 非成員操作回 403，WS 訂閱回 `NOTIFY_WS_UNAUTHORIZED_ROOM`。缺少 / 矛盾的 guild scope 一律 fail closed；所有公會隊伍始終 PostgreSQL-backed，不因 scheduled_at 為空變成 Redis-only。
- `ListGuildParties` 預設排除 `CLOSED` / `EXPIRED`（`include_history` 可帶出歷史紀錄），可用 `type` / `status` 過濾，回應附帶 slot 明細與隊伍備註 `note`（前端隊伍卡片需顯示備註），不需逐筆查詢隊伍詳情。回應項目含解析後的 target 名稱、`leader_name` / `leader_job_class` 與加入條件旗標；隊長為訪客身分或角色不可用時，leader 欄位省略。
- 公會成員被移除（`RemoveMember`／`KickMember`／`LeaveGuild`）時，會在同一個 transaction 內清空該 actor 在**所有 `RECRUITING` 狀態公會隊伍**中已填的 slot（`evictGuildMemberFromRecruitingPartySlotsTx`），重新計算隊伍人數與 leader（取剩餘 slot 中 `slot_order` 最小者），人數歸零則該隊伍狀態改為 `CLOSED`；並透過同一 transaction 的 outbox 對受影響隊伍與公會房間發出 `party.member_left` / `party.status_changed`（payload 帶 `guild_id` / `visibility=GUILD`，不可路由至公開列表），`ACTIVE`（已在進行中）的隊伍不受此清空邏輯影響。

---

## 公會建立的回應讀取

建立公會時，guild／初始 membership／outbox 仍在同一 transaction 提交；提交成功後，repository 以 primary-only context 讀取完整建立回應，避免新資料尚未出現在 replica 時被當作不存在。一般 GET 路由、成功 DTO 與其他 readback 錯誤傳播不變；這不是對實際 replication／精確 transaction snapshot 的測試或保證。

## 公會設定的 partial update

PUT 與 PATCH 都保留 omitted 欄位；明確清空與 omitted 不同：`description: null` / 空白 / 清洗後無文字會清空，`icon_url: null` / 空白會清空；`member_limit: null` / `0` 表示無上限，負值或低於目前人數不接受；`min_level: null` 重設為 `0`。離開 PASSWORD 模式清除 hash；切入 PASSWORD 需非空密碼，已在 PASSWORD 模式時省略 / 空白密碼保留原 hash。Presence bits 經 sanitize 後仍保留，詳見 `update_presence_test.go`。

設定更新成功後，回應資料從 primary 重新讀取，避免已提交的名稱／描述又被 lagging replica 的舊值覆蓋在成功回應中；保留原本的 `member_count`、`current_role` 與 `membership` enrichment。這只保證本次 readback 不使用 replica，不提供與後續並行更新隔離的 transaction snapshot；後續一般 GET 仍沿用既有短期 primary stickiness。取捨與合成回歸見 [readback 決策](../guild-update-readback-review-2026-10-17.md)。

## 成員偏好（Member Preferences）

- 新格式以角色為單位：`character_preferences[]`，每筆含 `character_id`、有序 `boss_ids`（index 0 為第一順位）、`time_slots`（`0`-`335`，代表以台灣時間週一 00:00 為起點的 336 個 30 分鐘格）、選填 `auto_schedule` 與 `confirmed_this_week`。
- 舊格式（共同偏好）：`boss_ids` / `time_slots` / `character_ids` 三個扁平陣列；寫入時會展開成每個角色一份相同的 `character_preferences`，讀取時新格式的偏好會回填聚合成這三個舊欄位以維持相容。歷史 migration 已把導入前的舊版共同偏好複製到原本勾選的角色。自動配對一律以展開後的每筆角色偏好獨立判斷資格。
- 寫入前與 transaction 內均驗證目前公會 membership，以及 active `character_id` 屬於呼叫者本人（`requireOwnedPreferenceCharacters`），否則回 `ErrCharacterNotOwned`；`time_slot` 超出 `0`-`335` 範圍回 `ErrInvalidTimeSlot`。
- `GET /guilds/:id/match/member-settings?boss_id=...`（幹部限定）讀取的是**原始儲存的偏好**，不套用配對展開時的「必須有 time slot 才算候選」過濾，因此已選 BOSS 但尚未選時段的角色仍會出現在名單中，方便幹部確認誰還沒填時段。

---

### 每週人工確認（migration `0049`）

- `PUT /guilds/:id/me/preferences` 是完整偏好 replacement。每角色 `confirmed_this_week=true` 新增 / 更新 server 選定 cycle 的確認；`false` 取消；omitted 保留原確認；replacement 移除角色時也移除其該 cycle 確認。
- 確認持久化於 `guild_weekly_participations` 的 `(guild_id, character_id, cycle_start)`，與偏好一起 commit。GET 從該表 hydrate boolean，並回 `cycle_start` / `cycle_end`；週期變更自然讀為 false，不依賴瀏覽器暫存或清除 worker。
- 雖名為 `confirmed_this_week`，實際指「下一個配對週期」，不是瀏覽器目前日曆週。必須使用 server 回傳邊界顯示。
- 自動模式 true / omitted，或 manual 模式 false 且該 cycle 已確認者，才可進入自動 planner；關閉自動模式本身不代表確認。角色仍須有有效 BOSS / 時段設定。
- 重複角色偏好合併：BOSS 順位保留第一次出現的順序，time slots 排序去重，最後一個明確 boolean 優先。離會刪除確認，重新入會不復活；偏好可以保留作為可重用預設，但非現任會員不能配對。

---

## BOSS 自動配對（Auto-Match）

### 週期（Cycle）

以 Asia/Taipei 下一個週一 00:00 作為週期起點（即使今天是週一，也指向下一週一；`currentCycle` 計算後轉成 UTC 儲存），`336`（`= 7 天 × 48 個 30 分鐘`）格 `time_slot` 涵蓋一整週。`time_slot` 為 Monday-first 索引：slot `0` 是週一 00:00、slot `13` 是週一 06:30；生成隊伍的 `scheduled_at = cycle_start + time_slot × 30 分鐘`，以 UTC 儲存。`cycle_end` 為該週日 23:59:59.999999999 台灣時間。

### 配對演算法（`BuildMatchPlan`，`match.go`）

Manual preview 與 cron 共用 `buildGuildMatchPlan`：只讀 active guild 的現任會員與有效 owned characters，hydrate 目標 cycle confirmation，再排除該公會 / cycle 已佔用 RECRUITING / ACTIVE 預約 BOSS 隊伍 filled slot 的角色。

```
for time_slot 0..335（依時段由早到晚）:
  for rank 0..偏好中最大的順位值:
    for 每個啟用中的 BOSS 設定（依 boss_id 字串排序，結果穩定可重現）:
      收集該時段、該順位候選人（已被排除的角色 / 同週期同角色已配對 / 同一天同 actor 已配對者不計入）
      只要候選人數 >= 該 BOSS 的最低成團人數：
        依 job_slots 需求（含 job_classes 的 OR 條件）挑選一組符合條件的隊伍
        寫入 GeneratedPartyPlan，標記已使用的角色與「同一天已配對的 actor」
      迴圈結束後仍有剩餘候選人 → 記入 Skipped（原因分 INSUFFICIENT_CANDIDATES / JOB_SLOT_UNFILLABLE）
```

- **同一角色**在同一週期只會被分配一個隊伍；**同一 actor** 在同一週期的同一天只會被分配一個隊伍（可以在不同日期以不同角色參與）；自動產生的同一隊伍也不會放同 actor 的多個角色。同一 BOSS 的候選中，把該 BOSS 排在更前面順位的角色優先入隊。
- 明確的 `job_classes` 職業需求是硬限制；只有任意職業格（未設定 `job_classes` 的格）或未使用的餘量可在低於上限成團時補成自由名額。
- 手動配對（`POST /guilds/:id/match`）的 `boss_ids` 只代表本次要納入的 BOSS 篩選集合；其順序不改變玩家偏好順位，輸出仍依玩家儲存的 preference rank 配對。
- 手動配對可用 `min_members` 設定最低成團人數，未指定時沿用 `max_members`；排程配對只使用已儲存的 BOSS 設定並維持滿員成團。草案人數可介於最低值與上限之間；確認草案時 `min_members` 屬於草案形狀，不允許客戶端降低最低人數。
- `dry_run=true`（`POST /guilds/:id/match`）只回傳試算，不寫 DB / outbox。非 dry-run 有隊伍時取代目前 `DRAFT`，舊草案改 `CANCELLED`；空 plan 取消目前草案並回 `run: null`。幹部透過 current-draft 讀取、以 generate 確認，必須附草案 `updated_at` 的 RFC3339 / RFC3339Nano `draft_revision`；obsolete revision 回 409。
- 排程配對（cron，`RunScheduledMatches` → `runScheduledMatchForGuild`）沒有幹部確認窗口，直接寫入 `GENERATED` 狀態；同週期已有非 dry-run 的 `DRAFT` / `GENERATED` run 時視為 no-op（冪等，`ErrMatchRunAlreadyExists` 被吞掉不視為錯誤），因此再執行時不會重複生成；這不代表 worker 自動提供 catch-up / retry。
- 同週期可手動為尚未被有效隊伍佔用的角色增量產生新草案；已有 generated parties 並非全週期禁止再操作。空的 GENERATED run 在建立新草案時會取消；已有 active 指派在 planner 與 generate 再次過濾，避免重複指派。

### 手動調整

幹部可覆寫 `GenerateMatchRunInput.Generated` 的 assignments / leader，但不可改變草案隊伍數量、順序、BOSS、時段、排程時間、容量、最低人數或 job-slot shape。角色資料由目前 roster 重查，client 的 user / name / class / level snapshot 不可信。

人工 override 刻意允許同 actor 多角色在同隊、同 actor 同日多隊、同角色出現在 submitted plan 的不同隊，與自動 planner 的 heuristic 不同。仍需驗證每隊沒有重複角色、leader 屬於 assignments、active ownership / membership、level 與 slot 需求。既有 active guild BOSS 指派會在確認時再次排除；過濾後不足最低人數或職業需求的隊伍移除，沒有剩餘隊伍則 run 變 `CANCELLED`。

寫入使用 guild-first transaction lock，與 leave / disband / preference mutation 序列化；建立前再次鎖定並讀取角色及 membership。生成 party、run 狀態與每位成員事件在同一 SQL transaction；party 為 `BOSS` / `GUILD` / `generated_by_match=true`，初始 `RECRUITING`，有效至 scheduled_at + 2 小時。事件帶明確 `guild_id` / `visibility=GUILD`，只送 guild / actor / party scoped rooms。

### Weekly worker 與限制

每週四 08:00 Asia/Taipei 執行，Redis lease 30 分鐘、每 10 分鐘續租。已有非 dry-run `DRAFT` / `GENERATED` 時跳過；否則直接生成。單一 guild 失敗記錄後繼續其他 guild。沒有開機 catch-up 或同週期保證重試佇列。

偏好改動不會自動重算草案或撤銷已生成隊伍。既有指派排除依目前 active slots，並非 durable 每角色完成 ledger；closed / expired 不再排除。`GET /guilds/:id/me/match-history` 需 membership，但回的是 guild-wide GENERATED runs，不能因 `/me/` 推論只含本人的隊伍。

---

## 公會行事曆（`GET /guilds/:id/me/calendar`）

以目前 actor 名下所有 active 角色，查詢從今天台灣時間 00:00 起、至少未來 7 天內（若目前週期尚未結束則延伸到週期結束）已指派 slot 的 `BOSS` 類型公會隊伍，回傳 `scheduled_at`、`target_name`、`character_name`、`character_code` 與 `party_id`，只涵蓋 `RECRUITING` / `ACTIVE` 狀態的隊伍。

---

## 內容過濾（Sanitize）

公會描述（`description`）、公告內容（`body`）、聊天訊息（`content`）皆先經過 `sanitizeGuildHTML` 清洗，清洗後若不含任何有效文字（`hasGuildHTMLText` 判定為 false）視為空值處理（描述會被存為 `nil`，公告/聊天則直接視為驗證失敗）。

公告建立與更新先確認 actor，再依既有順序 trim `title`、sanitize `body`；若標題為空或本文不含有效文字，在 membership / writer repository 呼叫前回 `ErrInvalidAnnouncementContent`。HTTP 以該 sentinel（含 wrapped error）映射為 400 / `GUILD_INVALID_ANNOUNCEMENT_CONTENT`，固定 `error` 為 `title and body are required`，不外洩包裝錯誤內容。這是對既有拒絕條件的分類釐清，不代表歷史上已保證該 400/code；接受條件、原始 required/max binding、成功 DTO、權限與未分類錯誤的 500 均不變。詳見 [決策與驗證](../guild-announcement-required-text-review-2026-10-15.md)。

---

## 錯誤碼

| HTTP 狀態 | 代碼 | 場景 |
|----------|------|------|
| 404 | `GUILD_NOT_FOUND` | 公會不存在 |
| 404 | `GUILD_MEMBER_NOT_FOUND` | 目標成員不存在（踢人/轉讓/改角色對象查無此人） |
| 404 | `GUILD_JOIN_REQUEST_NOT_FOUND` | 加入申請不存在或已審核 |
| 404 | `GUILD_ANNOUNCEMENT_NOT_FOUND` | 公告不存在 |
| 404 | `GUILD_MATCH_DRAFT_NOT_FOUND` | 目前週期沒有配對草案 |
| 409 | `ALREADY_GUILD_MEMBER` | 已是該公會成員 |
| 409 | `ALREADY_IN_GUILD` | Legacy error mapping 保留；migration 0032 後不能解讀為目前一人只能一公會 |
| 409 | `GUILD_MEMBER_LIMIT_REACHED` | 公會人數已達上限 |
| 409 | `GUILD_MATCH_RUN_ALREADY_EXISTS` | 該週期已有配對紀錄 |
| 409 | `GUILD_MATCH_DRAFT_REVISION_CONFLICT` | 草案已被其他操作變更（樂觀鎖衝突） |
| 400 | `GUILD_PASSWORD_REQUIRED` | `PASSWORD` 模式加入/設定公會未帶密碼 |
| 401 | `INVALID_GUILD_PASSWORD` | 加入密碼錯誤 |
| 403 | `INSUFFICIENT_PERMISSION` | 權限不足（角色矩陣以外的操作、對自己執行踢人/轉讓/改角色等） |
| 400 | `GUILD_INVALID_TIME_SLOT` | `time_slot` 超出 `0`-`335` |
| 400 | `GUILD_CHARACTER_NOT_OWNED` | 偏好設定填入非本人角色 |
| 400 | `GUILD_INVALID_MATCH_SLOT_TEMPLATE` | `job_slots` 人數總和超過上限或設定不合法 |
| 400 | `GUILD_INVALID_ANNOUNCEMENT_CONTENT` | 建立/更新公告：trim 後標題為空或 sanitize 後本文無有效文字；固定訊息 `title and body are required` |
| 400 | `GUILD_INVALID_CHAT_CONTENT` | 聊天內容為空或超過 10000 字 |
| 400 | `GUILD_INVALID_MEMBER_LIMIT` | `member_limit` 小於 0 |
| 400 | `GUILD_MEMBER_LIMIT_BELOW_CURRENT` | 新上限低於目前成員數 |
| 400 | `GUILD_INVALID_MATCH_DRAFT` | 手動配對草案未通過驗證（詳見錯誤訊息） |
| 400 | `GUILD_VALIDATION_FAILED` | 建立/更新公會請求格式錯誤 |
| 500 | 無固定 code；`error` 帶 fallback 訊息 | `writeGuildError` 未預期的內部錯誤 |

---

## 與 party 模組的邊界

`guild` 模組不持有隊伍實體，隊伍的建立/申請/席位/聊天等操作一律委派給 `internal/party`；`guild` 只透過 `UseCase.IsActorInGuild` / `IsActorGuildOfficer` / `IsCharacterInGuild` 三個介面方法供 `party` 模組做資格檢查（依賴方向：`party` → `guild` 介面，符合 [architecture.md](../architecture.md) 的跨 domain 依賴注入原則，`party` 不會直接依賴 `guild` 的具體實作）。公會限定隊伍的申請/席位規則細節見 [party.md](party.md)。

## 即時事件與房間

- 公會房間：`guild:{guild_id}`；幹部限定的加入申請通知走 `guild:{guild_id}:officers`。
- 事件類型：`guild.created` / `guild.updated` / `guild.disbanded` / `guild.member_joined` / `guild.member_left` / `guild.member_role_changed` / `guild.join_request.created` / `guild.join_request.reviewed` / `guild.chat` / `guild.announcement.created` / `guild.match.completed`。
- 離會 / 踢人、role change 與 disband 會對受影響 actor 個人房發 invalidation；join-request reviewed 對申請 actor，join-request created 對 officers room。並非每一種 guild 事件都會持久化成通知，事件 recipients / durability 以 [event_contract.md](../event_contract.md) 為準。
- 離會 / 降職 / 解散會撤銷失效的 guild / officer / 私密 party 訂閱並關閉受影響連線，避免已排隊 frames 洩露；重連以 primary 的現行資格重新授權。
- 客戶端整合要求：guild 頁面 shell 應在會員瀏覽任何公會頁時維持 `guild:{guild_id}` room 訂閱（不只依賴聊天室頁面）；幹部/會長瀏覽公會頁時額外訂閱 officers room；guild detail 的 query key 應帶 actor id，避免不同登入者共享 membership cache。


## 公會聊天與公告保留

- 公會 chat 使用 Redis stream `guild_chat:{guild_id}`，最多 100 筆、最長 30 天；支援 exclusive Redis message-ID `before` cursor，回傳 chronological order。歷史寫入與 ephemeral `guild.chat` publish 是分開的 Redis 操作，publish 失敗不表示歷史也回滾。
- 公告 PostgreSQL 持久化，列表最多 50 筆、置頂優先；新增時裁掉較舊非置頂內容以符合剩餘容量，但 pinned 沒有總數上限，超過 50 筆時單次列表不全顯示。
- Weekly confirmation 跨 cycle 自然失效，但目前没有周期 purge；membership / character 刪除會 cascade 清除。

來源：`internal/guild/domain.go`、`usecase.go`、`match.go`、`repository_member.go`、`repository_match.go`、`repository_preferences.go`、`repository_chat.go`、`pkg/worker/guild_weekly_match.go` 與 migrations `0032` / `0049`。完整 transaction / 回歸測試證據見 [guild-workflows.md](../guild-workflows.md)。
