# 框架 03 — 模組內部結構與相依規則

每個業務模組（identity、catalog、party、guild、guide、messaging、moderation、stats）都**完全相同**的結構。以 party 為例（實際可照抄的參考實作是 `internal/catalog/`，見 [14 參照索引](14-reference-index.md)）：

```text
internal/party/
├── api.go            # package party：對外契約（interface + DTO），可 import 的範圍見 §1 表格「根套件」列
├── module/           # package module：組裝本模組、實作 party.API、提供 HTTP handler／排程工作／房間授權／鉤子
│   ├── module.go
│   └── api_impl.go
├── domain/           # package domain：純業務規則（聚合、值物件、policy、狀態機、錯誤、領域事件）
├── app/              # package app：用例；一個用例一個檔案
│   └── ports/        # package ports：app 需要的資料存取介面（Store）與讀取模型；store 實作它
├── store/            # package store：資料存取；把 sqlcgen 的列轉成 domain 物件或 ports 的讀取模型
│   └── sqlcgen/      # sqlc 產物（禁止手改）
├── httpapi/          # package httpapi：Gin handler、request／response struct、Routes() 路由清單
└── jobs/             # package jobs：本模組的排程工作（沒有工作的模組不建這個目錄）
```

## 1. 相依方向（CI 會檢查，違反即失敗）

檢查的是**直接 import**（每個套件自己的 import 清單），不是遞移相依；例如 httpapi 經由 app 間接用到 store 是正常的。

```text
httpapi ──► app ──────► app/ports ──► domain
   │         │  ╲            ▲
   │         │   ╲──► domain │（store 實作 ports.Store）
   │         ▼               │
   │   其他模組根套件     store ──► domain
   │  （只有介面）
   ▼
Gin、platform/httpx、platform/principal

module 負責組裝：建立 store，以 ports.Store 注入 app
```

app 與 store 互不 import：app 只認得 `app/ports` 的介面，store 實作它，由 `module` 注入（依賴反轉）。

| 套件 | 可以 import | 不可以 import |
|---|---|---|
| `domain` | 標準庫、`github.com/google/uuid`、`kernel/*`、`platform/apperr`、本模組 `domain/*` 子套件 | `net/http`、Gin、pgx、redis、`events`、`platform/db`、任何其他模組、本模組其他子套件 |
| `app/ports` | 本模組 `domain`、`platform/db`、`kernel/*`、標準庫、`github.com/google/uuid` | `app`、`store`、`httpapi`、其他模組的子套件 |
| `store` | 本模組 `domain`、本模組 `app/ports`、本模組 `store/sqlcgen`、`platform/db`、`platform/apperr` | `app`、`httpapi`、`events`、`platform/httpx`、其他模組 |
| `app` | 本模組 `domain`、`app/ports`；`platform/*`（`platform/httpx` 除外）；`kernel/*`；`events`；**其他模組的根套件** | **本模組 `store`**、其他模組的任何子套件、`net/http`、Gin、`platform/httpx` |
| `httpapi` | 本模組 `app`；Gin；`platform/httpx`、`platform/principal`、`platform/apperr`；`kernel/*` | `store`、`domain`、`platform/db`、其他模組（錯誤已是 `apperr`，handler 不需要認識 domain） |
| `jobs` | 本模組 `app`；`platform/scheduler` | `store`、`httpapi` |
| `module` | 本模組全部子套件；`platform/*`；其他模組根套件 | 其他模組的子套件 |
| 根套件（`api.go`） | 標準庫、`github.com/google/uuid`、`kernel/*`、`platform/db`、`platform/principal`、`platform/apperr` | 本模組任何子套件（否則會造成 import 循環） |
| `platform/*` | 標準庫、允許的第三方函式庫、其他 `platform/*`、`kernel/*` | **任何業務模組**。需要業務能力時在 platform 定義介面（如 `principal.Resolver`、`realtime.RoomAuthorizer`、`realtime.PresenceTracker`、`realtime.ClientOpHandler`），由模組實作、組裝根注入 |
| `kernel/*` | 標準庫、`github.com/google/uuid` | 其他一切 |
| `events`（即時事件 payload，手寫） | 標準庫、`github.com/google/uuid`、`kernel/*` | 其他一切（payload 只是資料） |

Gin 只有 `httpapi`、`platform/httpx`、組裝根 `internal/app`（與 testkit、scripts）可以 import。

## 2. 各層的責任與標準寫法

### 2.1 根套件：跨模組契約

```go
// internal/party/api.go
package party

// API 是 party 模組對其他模組公開的全部能力。新增方法 = 新增跨模組契約，需在 design/03 §5 登記。
type API interface {
    // 在呼叫者的交易內執行的方法，第二個參數一律是 db.Tx。
    CreateGuildParties(ctx context.Context, tx db.Tx, guildID uuid.UUID, plans []GuildPartyPlan) ([]uuid.UUID, error)
    // 只讀方法接受 db.Querier（pool 或 tx 皆可）。
    GetMemberCapabilities(ctx context.Context, q db.Querier, partyID uuid.UUID, p principal.Principal) (Capabilities, error)
    // 「可能不存在」用 Find…，回傳 (值, found, err)；不存在不是錯誤，由呼叫方決定要回哪個錯誤碼。
    FindPartySummary(ctx context.Context, q db.Querier, partyID uuid.UUID) (PartySummary, bool, error)
}

type GuildPartyPlan struct { /* 只含資料欄位，不含方法 */ }
```

規則：
- DTO 只有資料欄位，不得暴露 domain 型別。
- 會寫入或**會上鎖**的方法，第二個參數必為 `db.Tx`；會上鎖的讀取方法名稱以 `Lock` 開頭（例如 `LockCharacterForAction`、`LockMemberRole`）。
- 不上鎖的只讀方法第二個參數為 `db.Querier`（pool 或 tx 皆可），名稱用 `Get`／`Find`／`List`／`Count`／`Has`。
  - `Get…`：資源必須存在；不存在或不能用時回 `apperr`，呼叫方原樣往上傳。
  - `Find…`：可能不存在；回傳 `(值, found, err)`，`err` 只代表非預期的失敗。
  - 參照：`internal/catalog/api.go`。完整命名表見 [13 §3](13-conventions.md#3-方法命名)。
- 跨模組呼叫**不得**自行開新交易（在別人的交易內呼叫 `TxRunner.Run` 會回 `db.ErrNestedTx`）。

### 2.2 domain：純業務規則

```go
// internal/party/domain/party.go
type Party struct {
    id       uuid.UUID
    kind     Kind
    // …欄位全部不匯出，只能透過方法改變
    events   []Event
}

func NewParty(in NewPartyParams, now time.Time) (*Party, error)  // 建立時驗證所有不變量
func Rehydrate(s Snapshot) *Party                                  // 只給 store 用：從資料列重建
func (p *Party) Snapshot() Snapshot                                // 只給 store 用：輸出要存的資料
func (p *Party) AcceptApplication(a *Application, c Candidate, now time.Time) error
func (p *Party) PullEvents() []Event                               // 取出並清空領域事件
```

規則：
- 欄位不匯出；狀態只能透過方法改變，方法內維持所有不變量。
- 時間由參數 `now` 傳入，domain 不讀時鐘。
- 需要的外部事實（角色資料、公會職務）由 app 讀好後以參數傳入（例如 `Candidate`、`Actor`）。
- 授權寫成 policy 函式：`func CanManage(a Actor, p *Party) error`，回傳 `apperr.Forbidden`。
- 錯誤一律在 `domain/errors.go` 定義，使用 `apperr`（見 [05 §5](05-api-conventions.md#5-錯誤格式)）。
- 每次狀態改變都附加一個領域事件（`MemberJoined`、`PartyClosed`…）。

### 2.3 store：資料存取

```go
// internal/party/store/store.go
type Store struct{}   // 無狀態，零值即可用

func (Store) GetPartyForUpdate(ctx context.Context, tx db.Tx, id uuid.UUID) (*domain.Party, error)
func (Store) FindParty(ctx context.Context, q db.Querier, id uuid.UUID) (*domain.Party, bool, error)
func (Store) SaveParty(ctx context.Context, tx db.Tx, p *domain.Party) error
func (Store) ListPublicParties(ctx context.Context, q db.Querier, f ports.ListFilter) ([]ports.PartyRow, string, error) // 讀取模型

var _ ports.Store = Store{} // 編譯期確認實作了 app 需要的介面
```

規則：
- 每個方法第一個參數 `ctx`；第二個參數：只讀用 `q db.Querier`（由呼叫者決定是 pool 還是 tx），上鎖或寫入用 `tx db.Tx`（型別上保證在交易內）。Store 本身不持有連線、不開交易。
- 非預期錯誤包上方法名：`fmt.Errorf("party.store.SaveParty: %w", err)`。可預期的約束違反用 `db.IsUniqueViolation(err, "<約束名>")` 等函式判斷，轉成 domain 錯誤。
- 只做「資料列 ↔ domain 物件／讀取模型」轉換，不含業務判斷。讀取模型與查詢條件型別定義在 `app/ports`，不定義在 store。
- 找不到資料時回 domain 定義的 NotFound 錯誤（例如 `domain.ErrPartyNotFound`），不回 `pgx.ErrNoRows`。
- 寫入整個聚合：`SaveParty` 以 `revision` 條件更新根列，並同步席位與成員（聚合很小：最多 6 格）。

### 2.4 app：用例

每個用例一個檔案，固定步驟：

```go
// internal/party/app/review_application.go
func (s *Service) ReviewApplication(ctx context.Context, p principal.Principal, in ReviewApplicationInput) (ApplicationView, error) {
    // 0. 解析與驗證輸入（in 只有基本型別，呼叫 domain.Parse… 轉成 domain 值）
    var out ApplicationView
    err := s.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {   // callback 內一律用這個 ctx
        // 1. 無鎖讀取，找出要鎖的鍵
        // 2. 依全域鎖順序上鎖（framework/04 §5）
        // 3. 重新讀取，驗證前提沒變
        // 4. 讀取授權需要的事實（公會職務等），呼叫 domain policy
        // 5. 呼叫 domain 方法
        // 6. store.Save…
        // 7. s.publish(ctx, tx, party.PullEvents())  → 通知 + outbox
        // 8. 組出回傳的 View，最後一步才賦值給 out（callback 遇到序列化衝突會重跑）
        return nil
    })
    return out, err
}
```

app 只透過 `app/ports` 定義的介面使用資料存取，不 import store；單元測試換成 fake（見 [08 §2](08-testing-and-quality.md#2-什麼可以用-fake什麼不行)）：

```go
// internal/party/app/ports/ports.go
package ports

type Store interface {
    GetPartyForUpdate(ctx context.Context, q db.Querier, id uuid.UUID) (*domain.Party, error)
    SaveParty(ctx context.Context, q db.Querier, p *domain.Party) error
    ListPublicParties(ctx context.Context, q db.Querier, f ListFilter) ([]PartyRow, string, error)
    // … 只列 app 用到的方法
}

type ListFilter struct { /* 查詢條件 */ }
type PartyRow struct { /* 讀取模型：列表／詳情要顯示的欄位 */ }

// internal/party/app/service.go
type Service struct {
    tx    db.TxRunner
    store ports.Store // 由 module 注入 store.Store{}
    // …
}
```

規則：
- 寫入用例：**整個用例恰好一個** `s.tx.Run`；不得巢狀（會回 `db.ErrNestedTx`）、不得在 callback 外再寫資料。可照抄的現成範例：`internal/catalog/app/seed_catalog.go`；八步驟的完整範例由 roadmap 項目 1.3 提供。
- 查詢用例：直接用 pool 呼叫 store 讀取方法；需要多個查詢看到同一快照時用 `s.tx.RunReadOnly`。
- 輸入型別 `XxxInput`、輸出型別 `XxxView`，定義在同一檔案；不得使用 httpapi 的 request／response 型別。Input 只用基本型別與 `opt.Optional`，由 app 呼叫 domain 的 `Parse…` 轉換（httpapi 不 import domain）。
- `Service` 在 `app/service.go`，以 `NewService(...)` 建立，依賴全部必填。
- 授權在 app 的交易內做（讀事實 → domain policy），**不在 httpapi 做**。
- `app/events.go` 是本模組唯一把領域事件翻成「通知 + 即時事件」的地方。

### 2.5 httpapi：HTTP 轉接

```go
// internal/party/httpapi/handler.go
type Handler struct{ svc *app.Service }

func NewHandler(svc *app.Service) *Handler { return &Handler{svc: svc} }

// Routes 是本模組全部的 operation；組裝根掛在 /api/v3 下。
func (h *Handler) Routes() []httpx.Route {
    return []httpx.Route{
        {Method: http.MethodPatch, Path: "/parties/:partyId/applications/:applicationId", Access: httpx.AccessSession, Handler: h.ReviewApplication},
    }
}

func (h *Handler) ReviewApplication(c *gin.Context) error {
    var uri reviewApplicationURI
    if err := httpx.BindURI(c, &uri); err != nil {
        return err
    }
    var req reviewApplicationRequest
    if err := httpx.BindJSON(c, &req); err != nil {
        return err
    }
    // principal.From 沒有登入時回匿名 Principal；需要登入的路由已由 Access 擋下
    ctx := c.Request.Context()
    out, err := h.svc.ReviewApplication(ctx, principal.From(ctx), reviewApplicationInput(uri, req))
    if err != nil {
        return err // httpx 統一轉成 problem+json
    }
    c.JSON(http.StatusOK, toApplication(out))
    return nil
}
```

規則：只做「綁定並驗證請求、取 principal、轉換型別、呼叫 app、寫回應」。不得有 `if` 業務判斷、不得碰資料庫。request／response struct 與轉換函式放同一個 operation 的檔案或 `mapping.go`。寫法細節見 [05 §1.1](05-api-conventions.md#11-handler-寫法)。

### 2.6 module：組裝本模組

```go
// internal/party/module/module.go
// New 內建立 store.Store{}，以 ports.Store 注入 app.Service；app 不知道實作是誰。
type Deps struct {        // 只放 platform 元件
    Pool   *db.Pool
    Tx     db.TxRunner
    Logger *slog.Logger    // New 內加上 slog.String("module", "party") 再交給 app
    Outbox outbox.Writer
    Clock  clock.Clock
    Crypto crypto.Keyring
}
type Peers struct {       // 其他模組的介面，第二階段注入
    Identity  identity.API
    Catalog   catalog.API
    Guild     guild.API
    Messaging messaging.API
}

func New(d Deps) *Module
func (m *Module) Wire(p Peers)                        // 組裝根在所有模組 New 完後呼叫
func (m *Module) API() party.API
func (m *Module) Routes() []httpx.Route                 // = httpapi.Handler.Routes()
func (m *Module) Jobs() []scheduler.Job
func (m *Module) Rooms() []realtime.RoomAuthorizer
func (m *Module) MergeParticipant() identity.MergeParticipant   // 需要時才提供
func (m *Module) GuestHook() identity.GuestLifecycleHook         // 需要時才提供
```

組裝根（`internal/app/wiring.go`）的順序：建立 platform → 所有模組 `New` → 所有模組 `Wire` → 檢查沒有 nil 依賴 → 組 HTTP server（`Container.APIRoutes()` 串起各模組 `Routes()`，由 `httpx.Mount` 掛到 Gin；整合測試 `TestRoutesMatchAPIDoc` 比對路由清單與 `api/openapi.yaml`，漏掛或多掛都會失敗）→ 註冊工作、房間、鉤子。

### 2.7 jobs

工作定義一律放在 `jobs/` 套件，`module` 只負責回傳：

```go
// internal/party/jobs/jobs.go
func All(svc *app.Service) []scheduler.Job {
    return []scheduler.Job{
        {Name: "party.lifecycle-sweep", Every: time.Minute, Run: svc.SweepLifecycle},
    }
}

// internal/party/module/module.go
func (m *Module) Jobs() []scheduler.Job { return jobs.All(m.svc) }
```

工作本體只呼叫 app 的方法；規則見 [06 §4](06-events-and-jobs.md#4-排程工作platformscheduler)。

## 3. 新增功能的固定流程

1. 查對應 design 文件的「附錄：業務規則」與 [design/08 刻意變更](../design/08-intentional-changes-and-migration.md)，確認行為。
2. 改 `api/openapi.yaml`（路徑、schema、錯誤碼、`x-access`），這是給前端的文件。
3. 需要新表／欄位：新增 goose migration；需要新查詢：在 `db/queries/<模組>/` 加 SQL → `make generate`。
4. domain：加方法或 policy＋單元測試。
5. app：加用例檔案＋單元測試（fake）＋整合測試。
6. httpapi：手寫 handler、request／response struct（`binding` 規則與文件一致），加進 `Routes()`；HTTP 測試用 `testkit.RequireMatchesContract` 檢查回應。
7. 有即時影響：payload struct 加進 `internal/events` 並登記 `events.All`、同步寫進 `api/events.yaml`（含 `x-event`）→ 在 `app/events.go` 加對應。
8. 更新本模組 design 文件（若改了公開介面、表、事件）。

## 4. 新增模組的條件

只有出現新的業務能力、且無法歸入既有模組時才新增，需要 ADR。新模組必須：有自己的 PostgreSQL schema、遵守本文件結構、在 [design/01 模組地圖](../design/01-system-architecture.md#3-模組地圖)與相依表登記。
