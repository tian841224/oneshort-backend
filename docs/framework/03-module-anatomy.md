# 框架 03 — 模組內部結構與相依規則

每個業務模組（`identity`、`catalog`、`party`、`guild`、`guide`、`messaging`、`moderation`、`stats`）採用 **Go 扁平套件結構**（[ADR-DRAFT-14](../adr/ADR-DRAFT-14-flat-go-modules.md)）：**預設 1 個模組 = 1 個 Go package（加上 `sqlcgen/` 子套件）**，利用 Go 原本的匯出／不匯出（exported／unexported）規則控制封裝，依模組實際複雜度決定檔案切分，不強制所有模組套用同一套多層子套件。

**簡單／唯讀模組**（以 `catalog` 為例）：

```text
internal/catalog/
├── catalog.go        # package catalog：Module struct、建構函式、資料型別、對外查詢方法
├── http.go           # Routes()、Gin handler、請求／回應 struct
├── seed.go           # Seed 驗證與單一交易 upsert
├── errors.go         # 本模組全部錯誤（apperr）
└── sqlcgen/          # sqlc 產物（禁止手改；其他模組禁止 import）
```

**複雜／有聚合與狀態機的模組**（以 `party` 為例）：

```text
internal/party/
├── party.go          # package party：Module struct、建構函式、跨模組消費端小介面、對外方法與型別
├── domain/           # 聚合、不變量、狀態機、領域事件、policy 與領域錯誤
├── errors.go         # 用例與模組協調錯誤（有需要才建立）
├── store.go          # 封裝 sqlcgen（unexported，負責資料列 ↔ 聚合重建）
├── application.go    # 寫入用例依功能群組分檔（不強制一函式一檔）
├── membership.go     # 寫入用例（加入、離隊、踢人等）
├── query.go          # 唯讀查詢（列表／詳情直接轉回應結構，不繞聚合）
├── events.go         # 領域事件 → 通知與 outbox 即時事件（唯一翻譯處）
├── http.go           # Routes()、Gin handler、請求／回應 struct
├── jobs.go           # 本模組的排程工作（沒有工作的模組不建）
└── sqlcgen/          # sqlc 產物（禁止手改；其他模組禁止 import）
```

## 1. 相依方向

下表規範直接 import。套件內呼叫另依 §1.1 檢查。

```text
組裝根（internal/app）──► 各業務模組（internal/<模組>）──► kernel/*、platform/*、events
                                 │
                                 ├──► 本模組 sqlcgen/（其他模組嚴禁 import）
                                 ├──► 本模組 domain/（按需拆出時；domain 不反向 import）
                                 └──► 單向依賴的其他業務模組（雙向依賴改由消費端定義小介面）
```

| 套件 | 可以 import | 不可以 import |
|---|---|---|
| 業務模組主套件（`internal/<模組>`） | 標準庫、允許的第三方套件（含 Gin，限用於 HTTP 檔案）、`kernel/*`、`platform/*`、`events`、本模組 `sqlcgen` 與 `domain`（若有）、無循環的其他業務模組主套件 | **其他模組的 `sqlcgen` 或其他內部子套件**、`internal/app`、`internal/testkit` |
| 業務模組 `domain/`（按需建立時） | 標準庫、`github.com/google/uuid`、`kernel/*`、`platform/apperr` | `net/http`、Gin、pgx、redis、`events`、`platform/db`、任何其他模組、本模組主套件與 `sqlcgen` |
| `platform/*` | 標準庫、允許的第三方函式庫、其他 `platform/*`、`kernel/*` | **任何業務模組**、`internal/app`、`internal/events`。需要業務能力時在 platform 定義介面（如 `principal.Resolver`、`realtime.RoomAuthorizer`），由模組實作、組裝根注入 |
| `kernel/*` | 標準庫、`github.com/google/uuid` | 其他一切 |
| `events`（即時事件 payload，手寫） | 標準庫、`github.com/google/uuid`、`kernel/*` | 其他一切（payload 只是資料） |
| `internal/testkit` | 任何套件（限測試工具用途） | 非 `*_test.go` 程式碼禁止 import `testkit` |

### 1.1 同套件的職責與檢查方式

依函式的實際行為判斷，包含間接呼叫。以下檔名是範例。簡單模組可合併檔案，不建立空殼或只轉傳參數的層。

| 職責 | 可以做 | 禁止 |
|---|---|---|
| 組裝（模組入口、New、Wire） | 建構、注入、檢查依賴 | 執行業務決策或 SQL |
| HTTP、Jobs | 解析輸入、呼叫用例或查詢、轉換輸出 | 直接操作 store、sqlcgen、交易或替代 policy |
| 寫入用例 | 協調交易、鎖、重讀、授權、聚合、儲存與事件 | 依賴 Gin、內嵌 SQL、在交易內呼叫外部服務 |
| 查詢 | 依讀取權限取得資料，可直接使用 sqlcgen | 修改業務資料。上鎖讀取歸寫入流程並沿用交易 |
| Domain、Policy | 以傳入的時間與事實判斷規則、執行狀態轉換 | I/O、讀取全域狀態、依賴傳輸或儲存型別 |
| Store | 執行 SQL、還原聚合、轉換資料庫錯誤 | 自行開交易、決定業務資格 |
| Events | 依 framework/06 將已發生的變更轉為通知與事件 | 重新決定業務結果 |

**拆分條件**：唯讀資料及簡單純規則可留在主套件。遇到複雜狀態機或多個用例共用規則時，檢查哪些操作必須受到限制。若直接修改欄位會繞過必須強制維護的不變量，必須拆出純淨的 `domain/`。同套件內的小寫欄位仍可任意寫入。聚合只公開必要方法，還原資料時也要維持不變量，避免透過可變參照繞過限制。

**如何執行**

1. **Go 編譯器**限制跨套件存取與循環 import。要求 `db.Tx` 的參數不能直接傳入 Pool。`db.Querier` 仍可執行寫入 SQL，編譯器無法確認每次操作都使用呼叫端的交易。
2. **靜態檢查**聚焦可重現、條件明確的規則。檢查範圍見 [framework/08 §5](08-testing-and-quality.md)。不自製跨函式型別分析器。
3. **人工審查與測試**：同套件內的間接呼叫、交易擁有者、授權時點、資料可見性與業務決策位置，由整合測試與 code review 核對（操作步驟與範例見 [module-boundaries](../../.claude/skills/module-boundaries/SKILL.md)）。

### 1.2 合併、分檔與拆套件原則

判斷是否過度拆分或職責混雜時，用「多顯示一個欄位」與「改一條操作資格」兩條實際路徑推演：
- 移除中間層後若只需改呼叫名稱、未失去契約保護或錯誤轉換 → 合併純轉傳。
- 同一功能分散在多個總是一起修改的小檔案 → 同套件內按功能群組合併。
- 變更原因不同（例如 HTTP 格式 vs 業務規則）→ 分檔保留各自邊界。
- 同套件可直接賦值而繞過必須強制維護的聚合不變量 → 拆出純淨的 `domain/` 子套件。

詳細判斷表、重構範例（`catalog`、`party`）與驗證清單見 [module-boundaries](../../.claude/skills/module-boundaries/SKILL.md)。

### 1.3 選擇方法的接收者（receiver）

| 行為需要什麼 | 放置方式 |
|---|---|
| 協調交易、查詢或已注入的依賴 | Module 方法 |
| 讀取或改變某個領域物件的狀態 | 該物件的方法，由物件維護不變量 |
| 純驗證、計算、資料轉換 | 普通函式，或在語意屬於某值型別時使用該型別的方法 |
| 一組操作長期只用獨立的一小組依賴 | 若能縮小依賴或隔離變更，抽出具體型別 |

例如 `validatePartyName(name)` 若不需要模組狀態，預設用普通函式。實作必要介面時可保留接收者。不要只因方法數量增加就建立 Service。

## 2. 模組內的責任劃分與標準寫法

### 2.1 對外契約與跨模組溝通

Go 的匯出規則決定可見性。呼叫者另依用途限制，不強制建立轉接層。

| 用途 | 呼叫者與限制 |
|---|---|
| 組裝能力（New、Wire、Routes、Jobs、Rooms） | 由組裝根使用，其他業務模組不得呼叫 |
| 跨模組業務能力（FindMap、LockMemberRole） | 只開放 design 公開介面表登記的操作，遵守交易契約 |
| 模組內部用例、handler、helper | 預設不匯出。因實作介面或跨子套件而匯出的符號仍限原用途 |

預設使用具體型別。需要縮小消費端依賴、控制相依方向、隔離外部服務或替換不可控行為時，由消費端定義最小介面，不以實作數量為門檻。優先維持單向依賴。

- **單向依賴**（例如 `party` 查詢 `catalog`）：可直接呼叫對方模組的匯出方法，或由消費端在自己套件內定義只包含所需方法的小介面，由組裝根注入。
- **雙向依賴**（例如 `party` ↔ `guild`）：一律由消費端各自在自己套件內定義小介面，由組裝根以兩階段接線（`New` → `Wire`）注入，接線前須核對方法簽章與型別歸屬。Wire 只處理建立順序；若命名型別不同或會形成循環，由組裝根提供轉接。

```go
// internal/party/party.go
package party

// partyGuild 是 party 需要的最小公會能力，由組裝根注入 *guild.Module。
type partyGuild interface {
    LockMemberRole(context.Context, db.Tx, uuid.UUID, ...uuid.UUID) (map[uuid.UUID]string, error)
    RemoveMatchRunPartyLinks(context.Context, db.Tx, []uuid.UUID) error
}
```

例如 `party.GuildRole` 與 `guild.Role` 若分別宣告為命名型別，即使底層同為 string，回傳這兩種型別的方法簽章仍不同。單向時可沿用提供者型別。會形成循環時，由組裝根轉換並明確處理未知值。只有語意及演進責任都共用時才考慮中立型別。核對替換前後的找不到資料、錯誤、交易及副作用語意。

跨模組方法命名與參數規則：
- 會寫入或**會上鎖**的方法，第二個參數必為 `db.Tx`；會上鎖的讀取方法名稱以 `Lock` 開頭（例如 `LockCharacterForAction`、`LockMemberRole`）。
- 不上鎖的只讀方法第二個參數為 `db.Querier`（pool 或 tx 皆可），名稱用 `Get`／`Find`／`List`／`Count`／`Has`。
  - `Get…`：資源必須存在；不存在或不能用時回 `apperr`，呼叫方原樣往上傳。
  - `Find…`：可能不存在；回傳 `(值, found, err)`，`err` 只代表非預期的失敗。
- 跨模組呼叫**不得**自行開新交易（在別人的交易內呼叫 `TxRunner.Run` 會回 `db.ErrNestedTx`）。
- 新增跨模組業務方法仍須登記在該模組 design 文件的「對其他模組的公開介面」表。

只有同一操作同時需要獨立入口和共用交易時，才用 `InTx` 區分。例如 `CreateParty(ctx, in)` 負責開交易，委派給 `createPartyInTx(ctx, tx, in)`。其他模組確有需要時才匯出 `CreatePartyInTx` 並登記。只有交易內版本的 `LockMemberRole` 不必加後綴。交易內結果須等最外層提交成功才能對外使用。

### 2.2 領域規則（主套件 `domain.go` 或獨立 `domain/` 子套件）

簡單規則與唯讀資料留在主套件（`domain.go`、`policy.go`，內部輔助可用不匯出函式如 `canManage`）；需要強制封裝聚合不變量時拆出 `domain/` 子套件並匯出合法操作與 policy（如 `CanManage`）：

```go
// internal/party/domain/party.go
package domain

type Party struct {
    id     uuid.UUID
    kind   Kind
    // …欄位不匯出，只能透過方法改變
    events []Event
}

func NewParty(in NewPartyParams, now time.Time) (*Party, error) // 建立時驗證所有不變量
func (p *Party) AcceptApplication(a *Application, c Candidate, now time.Time) error
func (p *Party) PullEvents() []Event                            // 取出並清空領域事件
```

規則：
- 有不變量要保護的聚合，欄位不匯出；狀態只能透過方法改變，且資料還原時也要維持不變量。
- 時間由參數 `now` 傳入，領域方法不直接讀時鐘。
- 需要的外部事實（角色資料、公會職務）由用例讀好後以參數傳入。
- 授權寫成純函式 policy（主套件 `can<動作>`、`domain/` 子套件 `Can<動作>`），回傳已宣告的業務錯誤，例如 Forbidden 或 NotFound 類別。
- 每個業務套件至多一份 `errors.go`。拆出領域套件時，聚合與 policy 的錯誤放 `domain/errors.go`，用例協調錯誤（例如重讀發現集合改變）放主套件。未拆分時共用主套件檔案。相同語意沿用原宣告，模組內不得重複宣告同一錯誤碼。
- 領域可使用 `apperr` 表達業務原因。HTTP 狀態碼、header 與 JSON 錯誤格式由 `httpx` 處理。領域不依賴 Gin 或傳輸格式，也不另建一套等價錯誤。
- 每次狀態改變都附加一個領域事件，由 `events.go` 統一翻譯成通知與 outbox。

### 2.3 資料存取（`store.go` 與 `sqlcgen/`）

- 查詢 SQL 放 `db/queries/<模組>/*.sql`，`make generate` 產生到 `internal/<模組>/sqlcgen/`。
- `store.go`（unexported helper 或 struct）負責封裝需要重用的資料庫讀寫與聚合重建（`sqlcgen` ↔ 聚合），並把資料庫約束違反（`db.IsUniqueViolation` 等）對應到既有業務錯誤。
- 每個讀取方法接 `q db.Querier`，上鎖或寫入方法接 `tx db.Tx`，實際 SQL 必須使用傳入的交易。
- **不為資料存取建立假介面（`app/ports.Store`）**；用例的資料存取直接透過真實 PostgreSQL 整合測試驗證（見 [08 §1](08-testing-and-quality.md#1-測試金字塔)）。

### 2.4 寫入用例與查詢（輕量讀寫分離）

**寫入用例（Command）**——固定八步驟，整個用例恰好一個 `m.tx.Run`：

```go
// internal/party/application.go
func (m *Module) ReviewApplication(ctx context.Context, p principal.Principal, in ReviewApplicationInput) (ApplicationResult, error) {
    // 0. 驗證領域值有效（.Valid()）與其他前置檢查（外部字串在 HTTP 邊界已由 Parse* 轉型）
    var out ApplicationResult
    err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error { // callback 內一律用這個 ctx
        // 1. 無鎖讀取，找出要鎖的鍵
        // 2. 依全域鎖順序上鎖（framework/04 §5）
        // 3. 重新讀取，驗證前提沒變
        // 4. 讀取授權需要的事實（公會職務等），呼叫 policy
        // 5. 呼叫聚合方法
        // 6. 存檔
        // 7. m.publish(ctx, tx, agg.PullEvents()) → 通知 + outbox
        // 8. 組出回傳結果，最後一步才賦值給 out（callback 遇到衝突可能重跑）
        return nil
    })
    if err != nil {
        return ApplicationResult{}, err
    }
    return out, nil
}
```

- callback 成功後仍可能提交失敗。每次重試以當次資料重新建立結果與事件；只有 Run 成功才回傳結果，失敗回傳零值與錯誤。
- 寫入用例不得巢狀開交易（會回 `db.ErrNestedTx`），callback 內不得呼叫 Redis、HTTP 或任何外部服務。
- 授權必在寫入交易內、以最新資料、透過 policy 判斷，**不在 HTTP handler 做**。
- `events.go` 是本模組唯一把領域事件翻譯成「通知 + 即時事件」的地方。

**查詢路徑（Query）**：
- 唯讀列表與詳情查詢直接使用 `m.pool`（需要同一快照時用 `m.tx.RunReadOnly`）透過 `sqlcgen` 讀出並直接轉成回應結構，不需重建聚合、不重複定義多層 View／DTO。
- 跨模組唯讀查詢（如 `catalog.FindMap`）直接呼叫 `sqlcgen` 並回傳模組對外型別。

**何時保留 DTO**。逐一比較欄位語意、可見性、空值及演進責任。以 catalog 為例，列表的 `domain.Map → app.MapView → HTTP item` 若只逐欄複製，可由查詢直接建立輸出。另查跨模組 `FindMap` 的消費者，避免連帶改動獨立契約。HTTP 有欄位白名單或不同序列化需求時保留明確轉換。sqlc 產生型別留在模組內部。

### 2.5 HTTP 轉接（`http.go`）

```go
// internal/party/http.go
func (m *Module) Routes() []httpx.Route {
    return []httpx.Route{
        {
            Method: http.MethodPatch, Path: "/parties/:partyId/applications/:applicationId", Access: httpx.AccessSession, Handler: m.handleReviewApplication,
            URI: reviewApplicationURI{}, Request: reviewApplicationRequest{}, Response: applicationResponse{},
        },
    }
}

func (m *Module) handleReviewApplication(c *gin.Context) error {
    var uri reviewApplicationURI
    if err := httpx.BindURI(c, &uri); err != nil {
        return err
    }
    var req reviewApplicationRequest
    if err := httpx.BindJSON(c, &req); err != nil {
        return err
    }
    ctx := c.Request.Context()
    out, err := m.ReviewApplication(ctx, principal.From(ctx), toReviewInput(uri, req))
    if err != nil {
        return err // httpx 統一轉成 problem+json
    }
    c.JSON(http.StatusOK, toApplicationResponse(out))
    return nil
}
```

規則：
- HTTP handler 只做「綁定與格式驗證、將外部字串透過 `Parse*` 轉成領域型別、取 `principal.From(ctx)`、呼叫用例／查詢、寫回應」，不得包含業務規則判斷或直接寫入資料庫。
- 路由超過約 300 行時可依資源拆成 `http_<資源>.go`。
- **驗證單一來源**：`binding` tag 只驗證傳輸格式（必填、UUID、長度上限、基本型別）；業務列舉在 `http.go` 邊界呼叫領域型別的 `Parse*` 轉成強型別（不在 `binding:"oneof=..."` 重複寫死列舉值），模組方法一律收領域型別並在入口以 `.Valid()` 防禦。

### 2.6 組裝與排程工作（`New`／`Wire`／`jobs.go`）

```go
// internal/party/party.go
type Deps struct { // platform 元件
    Pool   *db.Pool
    Tx     db.TxRunner
    Logger *slog.Logger // New 內加上 slog.String("module", "party")
    Outbox outbox.Writer
    Clock  clock.Clock
    Crypto crypto.Keyring
}

func New(d Deps) *Module
func (m *Module) Wire(guild partyGuild)               // 有雙向依賴時由組裝根在第二階段呼叫
func (m *Module) Routes() []httpx.Route
func (m *Module) Jobs() []scheduler.Job               // 定義在 jobs.go；沒有工作的模組不建
func (m *Module) Rooms() []realtime.RoomAuthorizer    // 需要時才提供
```

組裝根（`internal/app/wiring.go`）的順序：建立 platform → 所有模組 `New` → 有雙向依賴的模組 `Wire` → 檢查沒有 nil 依賴（含 `principal.Resolver`：`httpx.Mount` 在沒有解析器時回傳錯誤，`Container.HTTPHandler` 因此啟動失敗）→ 組 HTTP server（`Container.APIRoutes()` 掛到 Gin）→ 註冊工作、房間、鉤子。

現有參照中，`identity.Validate()` 在 `Wire` 後檢查完整服務的必要依賴與接線。CLI 示範資料由同 package 的具體 `identity.Seeder` 處理，接收交易、時鐘、日誌與 PIN pepper。CLI 組裝根另注入 `DemoGuildSeeder`、`DemoPartySeeder` 和 `DemoAnnouncementSeeder`，只建立身分的測試可省略這些依賴。完整服務不能因測試或 CLI 只使用部分能力，就靜默略過必要事件或資料搬移。

## 3. 新增功能的固定流程

1. 查對應 design 文件的「附錄：業務規則」與 [design/08 刻意變更](../design/08-confirmed-decisions.md)，確認行為。
2. 若路徑清單有變動，更新 `docs/design/07-api-surface.md`。
3. 需要新表／欄位：新增 goose migration；需要新查詢：在 `db/queries/<模組>/` 加 SQL → `make generate`。
4. 領域規則與錯誤：依 §1.1 在主套件或 `domain/` 實作並補純函式單元測試。
5. 用例與查詢：寫入用例走單一交易八步驟；補真資料庫整合測試（成功、授權失敗、驗證失敗、並發）。
6. HTTP：在 `http.go` 加 handler、request／response struct，加進 `Routes()` 並填寫 `Access` 與型別宣告（`Request`／`Query`／`URI`／`Response`，必要時 `Status`／`Statuses`／`Errors`，見 [05 §1.1](05-api-conventions.md#11-handler-寫法)）；HTTP 整合測試驗證狀態碼、header、回應 JSON 與錯誤碼。
7. 有即時影響：payload struct 加進 `internal/events` 並登記 `events.All` → 在 `events.go` 加對應。
8. 第 6、7 步或新增錯誤碼之後執行 `make contract`，連同 `api/openapi.json` 一起提交。
9. 更新本模組 design 文件（若改了公開介面、表、事件）。

## 4. 新增模組的條件

只有出現新的業務能力、且無法歸入既有模組時才新增，需要 ADR。新模組必須：有自己的 PostgreSQL schema、遵守本文件結構、在 [design/01 模組地圖](../design/01-system-architecture.md#3-模組地圖)與相依表登記。
