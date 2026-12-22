# 框架 04 — 資料庫、交易與鎖

## 1. Schema 與所有權

- 每個模組一個 PostgreSQL schema（`identity`、`catalog`、`party`、`guild`、`guide`、`messaging`、`moderation`、`stats`、`platform`）。
- 只有擁有者模組的 `db/queries/<模組>/*.sql` 可以寫自己的表。
- 跨模組讀取只能 JOIN 對方的 `*_v` view。CI 的 `scripts/archcheck` 會掃描 `db/queries/<模組>/` 中所有 `<schema>.<name>` 引用：schema 不是自己且名稱不以 `_v` 結尾就失敗。
- 跨模組外鍵只指向對方主鍵。僅 [ADR-DRAFT-25](../adr/ADR-DRAFT-25-match-run-foreign-keys.md) 列出的 `parties_generated_by_match_run_id_fk`、`guild_match_run_parties_party_id_fk` 可在對方完整主鍵之外加上公會或批次 ID，以具名複合唯一約束保證歸屬。`ON DELETE` 由引用方決定並寫進設計文件。

## 2. 欄位與型別慣例

| 項目 | 規則 |
|---|---|
| 主鍵 | 對外可見的實體：`uuid`，由應用程式 `uuid.NewV7()` 產生。只附加不對外的紀錄（outbox、聊天）：`bigint GENERATED ALWAYS AS IDENTITY` |
| 時間 | 一律 `timestamptz`；Go 內一律 UTC；「每日／每週」只能透過 `kernel/gamecalendar` 計算 |
| 統計日期 | `stats.daily_stats.day` 為台北曆日，使用 `date` 作自然主鍵。實際峰值時間仍用 `timestamptz`，見 [ADR-DRAFT-31](../adr/ADR-DRAFT-31-daily-online-peak.md) |
| 列舉 | `text` + `CHECK (col IN (...))`；**不用** PostgreSQL ENUM 型別（新增值要改 type，migration 麻煩） |
| 文字 | `text` + `CHECK (char_length(col) <= N)`；N 是業務上限（字元數），因為原樣儲存所以不需要放大倍數 |
| 布林 | `boolean NOT NULL DEFAULT …` |
| JSON | `jsonb`，只用於結構由程式完整控制的資料（配對草案、widget 狀態、事件 payload） |
| 金額／數量 | `integer`／`smallint` + CHECK 範圍 |
| `created_at`／`updated_at` | 需要時才加；`updated_at` 由應用程式寫入，**不用 trigger** |
| Trigger | 禁止（業務邏輯一律在 Go）；唯一例外需 ADR |
| 軟刪除 | 只有角色（`deleted_at`）與公會（`is_active`）；其他資料用狀態欄位或真刪除 |

## 3. Migration（goose）

- 檔名：`<UTC 時間戳 YYYYMMDDHHMMSS>_<snake_case 描述>.sql`，用 goose CLI 產生（指令見 [01 §3](01-tech-stack.md#3-開發工具版本鎖在-toolsgomod-或-makefile)）。用時間戳而不是流水號，是為了避免平行分支撞號。第一個是 `20261202120000_platform_baseline.sql`（Phase 0 的 `platform` schema）；catalog（0.4）與之後每個 Phase 都用自己的 migration 新增 schema，不修改 baseline。
- 每個檔案都要有 `-- +goose Up` 與 `-- +goose Down`；Down 必須能把 Up 完全還原（整合測試 `TestMigrator_DownAndUpAgain` 會在空資料庫跑 up → down → up）。archcheck 檢查檔名格式與兩個區段都存在。
- 一個 migration 只做一件事。資料回填與 schema 變更分開。
- 已合併進主幹的 migration 不得修改，只能新增。
- 大表加索引用 `CREATE INDEX CONCURRENTLY`（該檔加 `-- +goose NO TRANSACTION`）。
- 凡是 `ON DELETE CASCADE` 外鍵欄位或作為定期清理／批次刪除條件的欄位，都必須建立對應索引，避免刪除父資料或排程清理時觸發全表掃描。
- 部署順序：`oneshort migrate up` → `oneshort seed-catalog` → 滾動更新 api／worker。新程式碼必須能在舊 schema 尚未移除欄位時運作（先加後刪，兩階段）。

## 4. 交易

### 4.1 介面（`internal/platform/db`）

```go
type Querier interface { /* pgx 的 Exec/Query/QueryRow，sqlc 產生碼使用 */ }
type Tx interface { Querier /* + 不匯出的標記方法：只有 TxRunner 產生得出 Tx */ }

// callback 可能被重跑；ctx 帶有「已在交易內」的標記，callback 內一律用這個 ctx。
type TxFunc func(ctx context.Context, tx Tx) error

type TxRunner interface {
    // 讀寫交易，READ COMMITTED，5 秒逾時。callback 回傳 error 時 rollback。
    // 遇到 40001（serialization）或 40P01（deadlock）自動重試，總共最多 3 次。
    Run(ctx context.Context, fn TxFunc) error
    // 唯讀交易，REPEATABLE READ，用於需要一致快照的多查詢讀取。
    RunReadOnly(ctx context.Context, fn TxFunc) error
}

// 每個讀寫交易開始時、callback 之前執行；用於必須共用同一交易的橫切工作（冪等登記，見 05 §8）。
type BeginHook func(ctx context.Context, tx Tx) error
type Hooks struct { Begin []BeginHook; OnRetry func(sqlstate string) }
func NewRunner(pool *pgxpool.Pool, hooks Hooks) *Runner

var ErrNestedTx = errors.New("db: nested transaction is not allowed") // 在交易內再呼叫 Run 時回傳
func InTx(ctx context.Context) bool
```

### 4.2 規則

1. **一個寫入用例恰好一個交易。** 不巢狀（`Run` 收到已在交易內的 ctx 會回 `db.ErrNestedTx`）、不分段 commit。
2. **callback 必須可以安全重跑**：只做資料庫操作與純運算。禁止在 callback 內呼叫 Redis、HTTP、Discord、Telegram、寄信，禁止修改 callback 外的變數狀態。唯一例外是暫存本次結果，須在 callback 最後一步整份覆寫，不能跨次累加。callback 成功後仍可能提交失敗。最外層寫入用例僅在 Run 成功後回傳有效結果，失敗時回傳結果零值與錯誤。
3. 需要外部 I/O 的流程拆成：交易（寫業務資料 + outbox）→ commit 後由 worker 或背景工作執行外部呼叫。
4. 交易內跨模組呼叫沿用同一個 `tx`，被呼叫方不得開新交易。寫入與上鎖方法要求 `db.Tx`，可擋下誤傳 Pool。`db.Querier` 包含 Exec，沒有唯讀保證。審查時追到 SQL，確認使用正確交易。
5. 交易內需要「讀後寫」的資料一律上鎖（`FOR UPDATE`／`FOR SHARE`，跨模組 session 驗證、發言與跨帳號登入的帳號鎖見 §5.3），不依賴樂觀重試猜測。
6. 長時間工作（排程掃描）分批，每批或每筆一個交易。**單一交易上限 5 秒**：`TxRunner.Run` 對 callback 套用 5 秒的 context 逾時（pgx 會在逾時時取消並 rollback），連線層另設 `statement_timeout` 與 `idle_in_transaction_session_timeout` 作為後備。`migrate` 子指令用 `db.OpenMigration` 建立專用連線池，不設 `statement_timeout`（`CREATE INDEX CONCURRENTLY` 等在大表上會超過 5 秒），等鎖以 `db.MigrationLockTimeout`（1 分鐘）為上限，一般 API 與 worker 的連線池不受影響。`oneshort seed` 在 CI 連遠端資料庫，往返延遲高，改用 `db.NewRunnerWithTimeout` 放寬到 60 秒（`statement_timeout` 不變）；一般請求與排程仍用 `NewRunner` 的 5 秒。

## 5. 鎖

### 5.1 全域順序

`identity.accounts` → `identity.characters` → `guild.guilds` → `guild.guild_members` → `party.parties` → party 子表 → `messaging.direct_rooms` → 其他葉節點。同一張表多列：主鍵升序、單一語句（`WHERE id = ANY($1) ORDER BY id FOR UPDATE`）。

新增 Discord 身分封禁時，帳號鎖之前先用獨立敘述取得 `pg_advisory_xact_lock(1869835589, hashtext(subject))`。Discord 登入與綁定對同一個鍵改取 `pg_advisory_xact_lock_shared`。鎖後另以新敘述按完整身分鍵核對綁定及封禁，切勿先持有帳號鎖再要求身分鎖。平台帳號封禁不取得 Discord 身分鎖，直接以單一語句依 ID 升序鎖定管理員及目標帳號（`FOR NO KEY UPDATE`），鎖後重驗操作者、目標會員及管理員保護。解除封禁只在管理員帳號之後鎖指定的 `identity.bans` 紀錄。見 [ADR-DRAFT-29](../adr/ADR-DRAFT-29-discord-ban-lock.md)。

系統公告與跑馬燈各自使用一把交易層級的集合鎖。依序取得帳號等必要的上游鎖後，用獨立 SQL 敘述取得 `pg_advisory_xact_lock(1869835588, 1)`（公告）或 `pg_advisory_xact_lock(1869835588, 2)`（跑馬燈）。接著在 `READ COMMITTED` 的下一個敘述讀取最新狀態。空集合的首次寫入、整批清空和示範公告也遵守此順序，見 [ADR-DRAFT-26](../adr/ADR-DRAFT-26-moderation-content.md)。

申領玩家代碼前，先取得帳號與需要修改的既有角色鎖。以獨立 SQL 敘述取得 `pg_advisory_xact_lock(1869835590, hashtext(player_code))`，在下一個敘述查詢完整代碼。示範資料在鎖定帳號後、插入角色前，依去重後的鎖鍵升序一次鎖齊所有候選代碼，再用 `ON CONFLICT DO NOTHING` 略過已占用者。見 [ADR-DRAFT-45](../adr/ADR-DRAFT-45-player-code-lock.md)。

申領註冊帳號（註冊、訪客升級、首次設定 PIN、示範資料）時，先鎖定呼叫者帳號，再以獨立敘述取得 `pg_advisory_xact_lock(1869835591, hashtext(account_name))`，在下一個敘述查詢是否已占用，之後才鎖角色與玩家代碼。同一交易申領多個註冊帳號只有示範資料一處，依固定順序逐一取得。見 [ADR-DRAFT-46](../adr/ADR-DRAFT-46-account-name-login.md)。

Telegram 指令先用 `identity.LockSystemAdmin` 以 `FOR UPDATE` 鎖定固定系統帳號，另一次查詢確認無登入、外部身分及角色，再登記 `moderation.telegram_updates`。公告及跑馬燈使用上述集合鎖，回報異動只鎖該筆回報。傳送在交易提交後進行。清理工作只鎖更新編號，依收件時間及編號排序，使用 `SKIP LOCKED` 略過操作中的資料。見 [ADR-DRAFT-30](../adr/ADR-DRAFT-30-telegram-webhook.md)。

歷史資料保留清理（C174）都是每批一個交易，鎖住目標列後以 `SKIP LOCKED` 略過操作中的資料，並在刪除語句再核對一次條件。刪除已關閉隊伍時先以 `FOR UPDATE SKIP LOCKED` 鎖住 `party.parties`，在同一交易呼叫 `guild.RemoveMatchRunPartyLinks` 刪除 `guild.guild_match_run_parties` 的對照，再整隊刪除。這是全域順序的明確例外：對照屬於較後面的層級，卻必須先於隊伍自己的子表（由 CASCADE 連動刪除）刪除，因為對照以 RESTRICT 外鍵指向隊伍。另一個寫入者是 `identity.guest-purge`：`DeleteExpiredGuestAccount` 刪除訪客帳號時，會經 `ON DELETE CASCADE` 在不鎖 `party.parties` 的情況下刪除其參與過、且已關閉超過 72 小時的隊伍的成員、申請、看房與密碼授權列，兩邊可能互相等待而死鎖；PostgreSQL 會中止其中一方，由排程器依既有規則重試，不會損壞資料。見 [ADR-DRAFT-39](../adr/ADR-DRAFT-39-history-retention-lock-order.md)。也不需要公會鎖，已關閉的隊伍不會再被配對寫入。配對紀錄、封禁與排程紀錄的清理只鎖要刪的列，且各自在獨立交易。刪除隊伍與刪除配對紀錄不在同一個交易。

（完整說明與理由見 [design/01 §6](../design/01-system-architecture.md#6-全域鎖順序防死鎖的唯一規則)。）

### 5.2 標準手法：先找鍵、再上鎖、再驗證

```text
1. 無鎖讀取，取得要鎖的鍵（例如申請 → 申請角色 ID、隊伍 ID）
2. 依全域順序上鎖
3. 重新讀取，確認第 1 步看到的前提仍成立（申請仍是 PENDING、仍屬於這個隊伍）
4. 前提不成立 → 回 409 或 404，不要繼續
```

### 5.3 聚合根鎖

- [大廳快速加入](../design/03-party.md#15-開放房頻道與跨房快速加入)在帳號及角色鎖之後建立交易儲存點。每次候選房連同受影響的隊伍依主鍵升序一次鎖定。若須換房，先 `ROLLBACK TO SAVEPOINT` 釋放本輪隊伍鎖，保留帳號與角色鎖。整個用例只提交一次。
- 修改隊伍的任何子資料（席位、成員、申請、visitor）前，必須先 `FOR UPDATE` 鎖住 `party.parties` 該列。修改子表時不得省略隊伍鎖。
- `identity.LockSession`、`LockSessionWithAccounts` 及 `LockOwnedCharacter` 在呼叫端交易中依 ID 升序對帳號取得 `FOR NO KEY UPDATE`，取得鎖後才核對 session。這能讓等待隊伍鎖的請求與閒置提醒、關團通知的收件帳號外鍵檢查並行。刪除帳號仍須另取 `FOR UPDATE`。見 [ADR-DRAFT-21](../adr/ADR-DRAFT-21-session-lock-and-party-notifications.md)。
- 審核入會先預讀申請人，與操作者一起鎖帳號，鎖住公會、核對權限後再確認待審單的申請人與預讀一致。
- 大廳與隊聊發言以 `FOR NO KEY UPDATE` 鎖住發言帳號。這能擋住同帳號的角色切換與登入異動，同時允許入隊通知外鍵取得帳號的 `KEY SHARE` 鎖。否則隊長發言可能等著讀取在隊資格，入隊交易卻同時等著寫入隊長通知。
- 跨帳號登入依 ID 升序對雙方帳號取得 `FOR NO KEY UPDATE`，再以 `FOR SHARE` 鎖住登入會員的角色。快速登入與 Discord 登入都依 ID 升序鎖住該會員的全部角色。訪客註冊新會員時以 `FOR NO KEY UPDATE` 鎖住自己的主角色，原地升級。
- [訪客登出、登入既有會員或過期](../design/02-identity-and-session.md#5-訪客生命週期)時，先以 `FOR NO KEY UPDATE` 鎖住訪客帳號，再依 `party.guest_activity_v` 找出受影響的隊伍。以單一語句按 ID 升序 `FOR UPDATE` 鎖住這些隊伍，再依最新名單與資格處理離隊、交接、取消申請及撤銷訂閱。
- 過期排程先以 `FOR NO KEY UPDATE SKIP LOCKED` 鎖訪客帳號，再按 ID 升序以 `FOR UPDATE` 鎖住尚未撤銷的 session，確認全數失效才結束訪客身分。清除排程另以 `FOR UPDATE SKIP LOCKED` 鎖帳號，重驗隊伍資格、關團名單與聊天保留期限後才能刪除。
- `oneshort seed` 在單一交易依序鎖住既有示範帳號（`FOR NO KEY UPDATE`）和示範角色（`FOR SHARE`），重驗角色歸屬與啟用狀態。兩個示範會員都符合時，依固定 ID 以 `FOR UPDATE` 查詢示範公會，僅在查無資料時建立公會與初始成員。已解散的公會仍保留原列。接著以 `FOR UPDATE` 鎖住現有示範隊伍，補快速房前也檢查即時席位及待審申請。最後，若 `ADMIN01` 仍符合示範管理員身分，取得公告交易鎖、檢查首次建立紀錄並視需要新增公告。略過建會或建隊不影響這項檢查。
- 私訊開聊及發言先鎖雙方帳號並重驗身分，再鎖房間。已讀與離開先鎖自己帳號。結束身分依房間 ID 升序批次鎖定。見 [ADR-DRAFT-34](../adr/ADR-DRAFT-34-direct-rooms.md)。
- 修改與停用角色時使用帳號 `FOR NO KEY UPDATE`，角色仍依 ID 升序 `FOR UPDATE`。等候私訊鎖期間允許其他交易的外鍵檢查取得帳號的 `KEY SHARE`。清除已結束訪客時仍採帳號 `FOR UPDATE`。
- 隊聊發言只寫 messaging。在帳號與角色鎖之後，以 `FOR SHARE` 讀取發言者的在隊成員列或有隊聊資格的看房紀錄直到提交，不鎖隊伍列。新增成員仍須先鎖隊伍，再按 ID 升序 `FOR UPDATE` 鎖住在隊的真實成員，接著按角色 ID 鎖住有隊聊資格的看房紀錄，等已取得資格的成員與看房者發言提交後，以下一條 SQL 讀取聊天起點。閒置掃描沿用相同鎖定方式，下一條 SQL 讀最後發言時間；公會隊伍的閒置掃描先以共享鎖鎖住公會，再鎖隊伍並重驗所屬公會未變。看房者取得隊聊起點時先鎖在隊成員，再按角色 ID 鎖住有隊聊資格的看房紀錄，等待先前的發言提交。關團清除看房紀錄與結束所有席位後才清除隊聊。見 [ADR-DRAFT-20](../adr/ADR-DRAFT-20-party-chat-visibility.md)。
- 公會同理：修改會員、申請、公告、配對前先鎖 `guild.guilds` 該列。
- 配對試算使用唯讀快照。建立或取代草案時先鎖操作者帳號、公會與操作者的會員列，重驗幹部權限。候選名冊到確認建隊時才上鎖。
- 確認草案與每週自動配對都先預讀名冊，再按順序鎖帳號（`FOR NO KEY UPDATE`）、角色（`FOR SHARE`）、公會（`FOR UPDATE`）。人工確認用 `identity.LockSessionWithAccounts` 一起鎖定操作者、原名單和換人涉及的帳號。排程用 `identity.LockAccounts` 鎖定有偏好的候選帳號，鎖公會時加上 `SKIP LOCKED`。仍有效但鎖不到的公會留待重試。
- 取得公會鎖後，排程先重查該週期是否已處理或已有草案、生成紀錄。需要建隊時，兩條流程都按帳號 ID 升序以 `FOR SHARE` 鎖定會員列，重驗角色歸屬、會員資格和公會設定。人工確認還須重驗幹部權限，以 `FOR UPDATE` 鎖定該公會的草案並核對版本。建立整批隊伍前只查一次該週期已佔席的角色，配對紀錄、`party.CreateGuildParties` 寫入的隊伍、隊伍對照與 outbox 一併提交。

### 5.4 用約束取代程式檢查

能用資料庫約束表達的不變量，一定要用約束，程式檢查只是為了給更好的錯誤訊息：

| 不變量 | 約束 |
|---|---|
| 同一角色同時只在一個即時隊伍 | `party.party_members` 部分唯一索引。同帳號跨角色限制還需跨表判斷，依 [ADR-DRAFT-19](../adr/ADR-DRAFT-19-account-party-exclusivity.md) 鎖定帳號後重讀成員 |
| 一格一人（允許交換） | `EXCLUDE ... DEFERRABLE INITIALLY DEFERRED` |
| 同隊一位隊長 | 部分唯一索引 |
| 同隊同角色只有一筆待審申請 | 部分唯一索引 |
| 註冊帳號唯一 | `accounts_account_name_uq` 涵蓋所有非空值，搭配交易鎖與占用查詢，做法與玩家代碼相同 |
| 玩家代碼唯一 | `characters_player_code_uq` 涵蓋所有非空值。交易鎖與占用查詢用來避免預期衝突進入資料庫錯誤日誌 |

`platform/db` 提供 `IsUniqueViolation`、`IsForeignKeyViolation`、`IsCheckViolation`、`IsExclusionViolation`（都是 `(err, "約束名")`），store 或 app 把它翻成對應的 `apperr`（例如 `PARTY_ACTIVITY_CONFLICT`）。

約束與索引一律明確命名，不要用自動產生的名稱；格式 `<表>_<欄位或用途>_<後綴>`，archcheck 會檢查：

| 後綴 | 用途 | 例 |
|---|---|---|
| `_pk` | 主鍵 | `party_members_pk` |
| `_fk` | 外鍵 | `party_members_party_id_fk` |
| `_uq` | 唯一約束或唯一索引 | `party_members_exclusive_uq` |
| `_ck` | CHECK | `parties_status_ck` |
| `_ex` | 排除約束 | `party_members_slot_ex` |
| `_idx` | 一般索引 | `parties_last_activity_at_idx` |

## 6. sqlc 查詢

- 檔案：`db/queries/<模組>/<主題>.sql`，例如 `db/queries/party/members.sql`。
- 每個查詢都有 `-- name: GetPartyForUpdate :one` 這類註解；命名規則見 [13 §3](13-conventions.md#3-方法命名)。
- 動態篩選用 `sqlc.narg(name)`：`(sqlc.narg(kind)::text IS NULL OR kind = sqlc.narg(kind))`；**不要**在 Go 裡拼接 SQL 字串。參照 `db/queries/catalog/read.sql`。
- 批次寫入：每個欄位一個陣列參數，`SELECT unnest(@ids::uuid[]), unnest(@names::text[]) …`（sqlc 不支援多參數的 `unnest`）。參照 `db/queries/catalog/seed.sql`。
- upsert 用 `ON CONFLICT ON CONSTRAINT <約束名>`，不用欄位清單。
- 分頁一律 keyset（`WHERE (created_at, id) < ($cursor_time, $cursor_id) ORDER BY created_at DESC, id DESC LIMIT $n`），查詢取 `limit + 1` 筆，交給 `platform/page.Build` 判斷有沒有下一頁並產生 cursor。
- 每個列表查詢必須有支撐它的索引，PR 中附 `EXPLAIN` 結果。

## 7. 連線池

| 設定 | 預設 | 說明 |
|---|---|---|
| 環境設定 `DB.MaxConns` | 每程序，local 20 | 所有程序總和（含下面兩條專用連線）≤ 資料庫可用連線上限 × 0.8。使用 Supabase session pooler 時，上限是專案的 **pool size**，不是 `max_connections`；各環境的預算見 [10 §3.4](10-deployment-environments.md#34-連線預算) |
| `statement_timeout` | 5s | 連線層設定 |
| `idle_in_transaction_session_timeout` | 10s | |
| worker 的 advisory lock | 獨立的一條長連線 | 不佔用 pool，但佔用資料庫連線上限 |
| outbox 派送者的 `LISTEN` | 獨立的一條長連線（只在 leader） | 同上 |

不使用讀取副本。需要時先寫 ADR 並提供量測數據。
