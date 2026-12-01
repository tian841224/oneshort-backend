# 框架 04 — 資料庫、交易與鎖

## 1. Schema 與所有權

- 每個模組一個 PostgreSQL schema（`identity`、`catalog`、`party`、`guild`、`guide`、`messaging`、`moderation`、`stats`、`platform`）。
- 只有擁有者模組的 `db/queries/<模組>/*.sql` 可以寫自己的表。
- 跨模組讀取只能 JOIN 對方的 `*_v` view。CI 的 `scripts/archcheck` 會掃描 `db/queries/<模組>/` 中所有 `<schema>.<name>` 引用：schema 不是自己且名稱不以 `_v` 結尾就失敗。
- 跨模組外鍵允許，只能指向對方主鍵；`ON DELETE` 由引用方決定並寫進設計文件。

## 2. 欄位與型別慣例

| 項目 | 規則 |
|---|---|
| 主鍵 | 對外可見的實體：`uuid`，由應用程式 `uuid.NewV7()` 產生。只附加不對外的紀錄（outbox、聊天）：`bigint GENERATED ALWAYS AS IDENTITY` |
| 時間 | 一律 `timestamptz`；Go 內一律 UTC；「每日／每週」只能透過 `kernel/gamecalendar` 計算 |
| 列舉 | `text` + `CHECK (col IN (...))`；**不用** PostgreSQL ENUM 型別（新增值要改 type，migration 麻煩） |
| 文字 | `text` + `CHECK (char_length(col) <= N)`；N 是業務上限（字元數），因為原樣儲存所以不需要放大倍數 |
| 布林 | `boolean NOT NULL DEFAULT …` |
| JSON | `jsonb`，只用於結構由程式完整控制的資料（配對草案、widget 狀態、事件 payload） |
| 金額／數量 | `integer`／`smallint` + CHECK 範圍 |
| `created_at`／`updated_at` | 需要時才加；`updated_at` 由應用程式寫入，**不用 trigger** |
| Trigger | 禁止（業務邏輯一律在 Go）；唯一例外需 ADR |
| 軟刪除 | 只有角色（`deleted_at`）與公會（`is_active`）；其他資料用狀態欄位或真刪除 |

## 3. Migration（goose）

- 檔名：`NNNNN_<snake_case 描述>.sql`，五位數遞增；第一個是 `00001_baseline.sql`（整個初始 schema）。
- 每個檔案都要有 `-- +goose Up` 與 `-- +goose Down`；Down 必須能把 Up 完全還原（CI 會在空資料庫跑 up → down → up）。
- 一個 migration 只做一件事。資料回填與 schema 變更分開。
- 已合併進主幹的 migration 不得修改，只能新增。
- 大表加索引用 `CREATE INDEX CONCURRENTLY`（該檔加 `-- +goose NO TRANSACTION`）。
- 部署順序：`oneshort migrate up` → `oneshort seed-catalog` → 滾動更新 api／worker。新程式碼必須能在舊 schema 尚未移除欄位時運作（先加後刪，兩階段）。

## 4. 交易

### 4.1 介面（`internal/platform/db`）

```go
type Querier interface { /* pgx 的 Exec/Query/QueryRow，sqlc 產生碼使用 */ }
type Tx interface { Querier /* + 內部用的 commit 標記 */ }

type TxRunner interface {
    // 讀寫交易，READ COMMITTED。callback 回傳 error 時 rollback。
    // 遇到 40001（serialization）或 40P01（deadlock）自動重試最多 3 次。
    Run(ctx context.Context, fn func(tx Tx) error) error
    // 唯讀交易，REPEATABLE READ，用於需要一致快照的多查詢讀取。
    RunReadOnly(ctx context.Context, fn func(tx Tx) error) error
}
```

### 4.2 規則

1. **一個寫入用例恰好一個交易。** 不巢狀、不分段 commit。
2. **callback 必須可以安全重跑**：只做資料庫操作與純運算。禁止在 callback 內呼叫 Redis、HTTP、Discord、Telegram、S3、寄信，禁止修改 callback 外的變數狀態（回傳值在 callback 最後一步才賦值）。
3. 需要外部 I/O 的流程拆成：交易（寫業務資料 + outbox）→ commit 後由 worker 或背景工作執行外部呼叫。
4. 跨模組呼叫把同一個 `tx` 傳下去，被呼叫方不得開新交易。
5. 交易內需要「讀後寫」的資料一律上鎖（`FOR UPDATE`／`FOR SHARE`），不依賴樂觀重試猜測。
6. 長時間工作（排程掃描）分批，每批或每筆一個交易。**單一交易上限 5 秒**：`TxRunner.Run` 對 callback 套用 5 秒的 context 逾時（pgx 會在逾時時取消並 rollback），連線層另設 `statement_timeout` 與 `idle_in_transaction_session_timeout` 作為後備。唯一例外是 `migrate` 與 `import-legacy` 子指令，它們使用自己的連線與逾時設定。

## 5. 鎖

### 5.1 全域順序

`identity.accounts` → `identity.characters` → `guild.guilds` → `guild.guild_members` → `party.parties` → party 子表 → 其他葉節點。同一張表多列：主鍵升序、單一語句（`WHERE id = ANY($1) ORDER BY id FOR UPDATE`）。

（完整說明與理由見 [design/01 §6](../design/01-system-architecture.md#6-全域鎖順序防死鎖的唯一規則)。）

### 5.2 標準手法：先找鍵、再上鎖、再驗證

```text
1. 無鎖讀取，取得要鎖的鍵（例如申請 → 申請角色 ID、隊伍 ID）
2. 依全域順序上鎖
3. 重新讀取，確認第 1 步看到的前提仍成立（申請仍是 PENDING、仍屬於這個隊伍）
4. 前提不成立 → 回 409 或 404，不要繼續
```

### 5.3 聚合根鎖

- 修改隊伍的任何子資料（席位、成員、申請、visitor）前，必須先 `FOR UPDATE` 鎖住 `party.parties` 該列。子表不單獨上鎖。
- 公會同理：修改會員、申請、公告、配對前先鎖 `guild.guilds` 該列。

### 5.4 用約束取代程式檢查

能用資料庫約束表達的不變量，一定要用約束，程式檢查只是為了給更好的錯誤訊息：

| 不變量 | 約束 |
|---|---|
| 一個角色同時只在一個排他隊伍 | `party.party_members` 部分唯一索引 |
| 一格一人（允許交換） | `EXCLUDE ... DEFERRABLE INITIALLY DEFERRED` |
| 同隊一位隊長 | 部分唯一索引 |
| 同隊同角色只有一筆待審申請 | 部分唯一索引 |
| 角色代碼唯一 | 部分唯一索引 |

`platform/db` 提供 `db.IsUniqueViolation(err, "constraint_name")`，app 把它翻成對應的 `apperr`（例如 `PARTY_ACTIVITY_CONFLICT`）。約束名稱要明確命名（`party_members_exclusive_uq`），不要用自動產生的名稱。

## 6. sqlc 查詢

- 檔案：`db/queries/<模組>/<主題>.sql`，例如 `db/queries/party/members.sql`。
- 每個查詢都有 `-- name: GetPartyForUpdate :one` 這類註解；命名規則見 [02 §3](02-project-layout.md#3-命名規則)。
- 動態篩選用 `sqlc.narg()` + `($x::type IS NULL OR col = $x)` 寫法；**不要**在 Go 裡拼接 SQL 字串。
- 分頁一律 keyset（`WHERE (created_at, id) < ($cursor_time, $cursor_id) ORDER BY created_at DESC, id DESC LIMIT $n`）。
- 每個列表查詢必須有支撐它的索引，PR 中附 `EXPLAIN` 結果。

## 7. 連線池

| 設定 | 預設 | 說明 |
|---|---|---|
| `DB_MAX_CONNS` | 每程序 20 | 所有程序總和 ≤ PostgreSQL `max_connections` × 0.8 |
| `statement_timeout` | 5s | 連線層設定 |
| `idle_in_transaction_session_timeout` | 10s | |
| worker 的 advisory lock | 獨立的一條長連線 | 不佔用 pool |

不使用讀取副本。需要時先寫 ADR 並提供量測數據。
