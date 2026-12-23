# 框架 05 — API 慣例

## 1. Gin 手寫 handler（Go 程式碼為唯一來源）

HTTP 層用 Gin 手寫，**不產生後端程式碼**（[ADR-DRAFT-12](../adr/ADR-DRAFT-12-gin-handwritten-http.md)），開發期亦不手寫維護 `api/openapi.yaml`、`api/events.yaml`（[ADR-DRAFT-13](../adr/ADR-DRAFT-13-code-first-contract-export.md)）：

- **回應型別**依 [framework/03 §2.4](03-module-anatomy.md) 決定是否共用。合併 DTO 或移動驗證前，核對可見欄位、JSON 名稱、空陣列、null、欄位省略、HTTP 狀態與錯誤碼。新增內部欄位不得自動擴大公開內容。
- **唯一來源**：路由與權限在各模組 `Routes()`（`http.go`）、請求與回應結構在各模組的 Go struct、錯誤碼在 `apperr`／各業務套件的 `errors.go`、即時事件在 `internal/events` 的 `events.All`。
- **契約匯出**：`make contract` 以反射讀取路由的型別宣告、`events.All` 與錯誤碼，產生 `api/openapi.json`（OpenAPI 3.1）給 API 使用端，不用容易漂移的手寫 Swagger 註解；做法見 [ADR-DRAFT-35](../adr/ADR-DRAFT-35-contract-export.md)。尚未掛載的路由標 `x-oneshort-mounted: false`，開發用路由標 `x-oneshort-dev: true`。
- **未開放路由**：後端已完成但前端尚未串接的端點，先不放進組裝根的 `APIRoutes()`。
  - 問題回報與公開統計摘要依 C127、C141 獨立分組。僅整合測試可用 `HTTPHandlerWithTestRoutes` 額外掛載，同時驗證一般組裝根不會開放。前端接入時改由 `APIRoutes()` 掛載並同步測試與文件。

**前端串接時的契約核對**

- **版本與操作**　提供含 [OpenAPI](../../api/openapi.json) 的完整提交 SHA，指出受影響的方法、路徑、欄位、錯誤碼及身分變化。合併時若有其他契約改動，對照使用端固定的版本，連同刪除的欄位與路由一起列出。只比對功能分支新增的內容會漏掉這些差異。
- **掛載狀態**　對照 [ContractRouteGroups](../../internal/app/contract.go)、一般啟動時的路由與[端點清單](../design/07-api-surface.md)。例如私訊路由可在整合測試額外掛載，不能據此判定一般啟動也可用。可參考 [TestDirectRoutesNotMounted](../../internal/app/direct_chat_integration_test.go) 核對一般入口。
- **相同路徑的不同結果**　以 `POST /auth/quick-login` 為例，分別驗證登入、未登入者註冊及訪客升級。即使查詢時帳號可用，寫入前也可能被占用。讓兩位訪客先查同一帳號，再依序註冊，確認後送出的一方收到 `409 IDENTITY_ACCOUNT_NAME_TAKEN`，原訪客身分與角色不變。並行送出的對照案例見[帳號整合測試](../../internal/app/account_login_integration_test.go)，欄位與回應見[身分與登入](../design/02-identity-and-session.md)。

### 1.1 handler 寫法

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

type reviewApplicationURI struct {
    PartyID       string `uri:"partyId" binding:"required,uuid"`
    ApplicationID string `uri:"applicationId" binding:"required,uuid"`
}

type reviewApplicationRequest struct {
    Action string               `json:"action" binding:"required"`
    Note   opt.Optional[string] `json:"note"` // 三態欄位的寫法示意：沒給／null／值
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
        return err // httpx 轉成 problem+json
    }
    c.JSON(http.StatusOK, out)
    return nil
}
```

- 路徑參數用 Gin 語法 `:partyId`（設計文件寫 `{partyId}`）。
- 每條路由在 `Routes()` 宣告 handler 綁定與回應的型別（填型別零值），供 `make contract` 匯出 `api/openapi.json`，規則見 [ADR-DRAFT-35](../adr/ADR-DRAFT-35-contract-export.md) 決策第 1、3 點：
  - `Request` 是 `BindJSON`／`BindStrictJSON` 的 body 型別，POST、PUT、PATCH 必填，不讀 body 填 `httpx.NoBody{}`；`Query`、`URI` 是 `BindQuery`、`BindURI` 的 struct。
  - `Response` 是成功時 `c.JSON` 的型別，回 204 填 `httpx.NoContent{}`；非 200 的成功狀態碼填 `Status`，同一型別會回多種成功狀態碼時填 `Statuses`。
  - problem+json 之外多帶欄位的錯誤回應填 `Errors`（狀態碼 → 型別）。
  - handler 一律以 `httpx.BindJSON`／`BindStrictJSON`／`BindQuery`／`BindURI` 綁定宣告的型別；整合測試會核對實際綁定與宣告是否一致，並以 `api/openapi.json` 驗證回應（7.2b）。
  - handler 換發或清除 session、加上 `X-Oneshort-Session` 的路由要填 `SessionChanged: true`。同一條路由只有部分成功回應換發 session 時，另用 `SessionChangedStatus` 指定該狀態碼。例如 Discord 回呼在 200 登入完成時帶標頭，202 仍為訪客。回呼與確認升級另填 `SessionClearedOnForbidden: true`，宣告 403 只有實際結束原訪客時才會帶標頭。`Idempotency-Key`、`Idempotent-Replayed` 與 `Retry-After` 由匯出器依路由自動宣告，不需要另外填（ADR-DRAFT-35 決策第 2 點）。
  - 漏填或型別無法對應時 `make check-contract` 失敗；改了路由、型別、即時事件或錯誤碼後執行 `make contract` 並提交 `api/openapi.json`。
- request／response struct 定義在模組的 `http.go`（或 `http_<資源>.go`），欄位名用 `json`／`form`／`uri` tag（snake_case）；`binding` tag 只驗證傳輸格式（必填、型別、UUID、長度上限），業務列舉在 `http.go` 邊界呼叫領域型別的 `Parse*` 轉成強型別後傳入模組方法（不在 `binding:"oneof=..."` 重複寫死列舉值），模組方法收領域型別並在入口以 `.Valid()` 驗證（[ADR-DRAFT-14](../adr/ADR-DRAFT-14-flat-go-modules.md)）。請求、查詢與回應的列舉性欄位宣告為具名型別而不是 `string`，契約才會輸出 `enum`；handler 仍以 `Parse*(string(v))` 驗證。所有會拒絕 null 的 `opt.Optional` 請求欄位都加 `contract:"nonnull"`，`binding` 表達不了的字串格式加 `contract:"pattern=…"`。用例或領域層驗證的長度、數值範圍與數量限制加在 `contract` tag（例如 `contract:"nonnull,minLength=1,maxLength=64"`），伺服器怎麼計算寫在 `doc` tag，並在模組的 `http_contract_test.go` 以 `testkit.ContractLimitTags` 核對 tag 與領域常數。這些宣告都要有測試確認與實際驗證一致（[ADR-DRAFT-35](../adr/ADR-DRAFT-35-contract-export.md) 決策第 3 點）。`internal/app/contract_nonnull_integration_test.go` 以反射列出所有 `nonnull` 欄位，要求每個欄位都有送 null 被拒絕、換成有效值會成功的案例，沒有可接受值的欄位（例如整隊編輯的 `character_id`）只驗證 null 被拒絕；新增標示時要在該測試補上案例。字串長度（`max`）以字元數計；可省略的數字查詢參數用指標（`*int` + `omitempty`），否則 0 會被當成沒給。
- `BindJSON` 與 `BindStrictJSON` 都要求 `Content-Type: application/json`，body 超過上限回 413 `REQUEST_BODY_TOO_LARGE`。其他解碼或驗證錯誤回 400 `REQUEST_VALIDATION_FAILED`。`errors[].field` 使用已知 JSON 欄位名，無法對應或遇到未宣告的欄位時用 `body`。
- 角色與公會的建立和編輯、問題回報、快速登入（`POST /auth/quick-login`）及 Discord 升級確認（`POST /auth/discord/upgrade`）用 `BindStrictJSON` 接收完整的一份 JSON。欄位名區分大小寫，拒絕未知欄位、重複鍵、無效 Unicode 與尾端多餘資料。解碼後沿用 Gin 的 `binding` tag 驗證。其他路由保留原有解析行為，見 [ADR-DRAFT-27](../adr/ADR-DRAFT-27-strict-json-binding.md)。
- 沒有固定筆數上限的配對清單用 `httpx.DecodeJSONItem` 逐筆解碼及驗證，首筆錯誤即停止，保留清單名稱與索引。物件沿用 `binding` 標記，純量傳入驗證規則。內層陣列先檢查數量再做 `dive`，避免累積整批錯誤。
- handler 回傳錯誤即可，不要自己寫錯誤回應；成功回應用 `c.JSON`／`c.Status`。

## 2. 路徑與方法

| 規則 | 例 |
|---|---|
| 前綴 `/api/v3` | |
| 資源用複數名詞、kebab-case | `/parties`、`/raid-targets` |
| 子資源最多兩層 | `/parties/{partyId}/applications/{applicationId}` |
| 本人用 `me` | `/me/characters`、`/parties/{partyId}/members/me` |
| 路徑參數 `{實體}Id`（camelCase） | `{partyId}` |
| 不屬於 CRUD 的動作 → 名詞化的子資源，用 POST 建立 | `POST /parties/{partyId}/liveness`、`POST /parties/{partyId}/password-checks` |
| 對集合的批次狀態更新 → 對集合 PATCH | `PATCH /me/notifications`（`{read: true}`） |
| GET 不得有副作用 | 查詢只讀取資料，不執行修復或回寫 |
| PATCH = 部分更新，必須區分「沒給」「給 null」「給值」 | request struct 欄位用 `opt.Optional[T]` |
| PUT = 整包取代，需要版本號時帶 `revision` | `PUT /parties/{partyId}` |
| DELETE 成功回 204 | |
| 建立成功回 201 + 資源本體 | |

## 3. JSON

| 項目 | 規則 |
|---|---|
| 欄位名 | snake_case |
| 時間 | RFC 3339 UTC 字串（`2026-12-01T08:00:00Z`）；可能帶小數秒（PostgreSQL 精度到微秒，例如 `2026-12-01T08:00:00.123456Z`），客戶端以標準 RFC 3339 解析 |
| ID | UUID 字串 |
| 列舉 | 全大寫 snake 字串，由領域型別的 `Parse`／`Valid` 驗證（單一真相來源） |
| 空值 | 可選欄位沒有值時省略或為 `null`；不用空字串代表「沒有」 |
| 純文字 | 原樣回傳，不做 HTML 跳脫（前端以文字渲染） |
| 富文字 | 欄位名以 `_html` 結尾，內容已依白名單清洗 |

## 4. 分頁

- 列表一律 keyset：`?limit=20&cursor=<opaque>`。
- 回應：`{ "items": [...], "next_cursor": "..." | null }`；需要總數的端點（如參與歷史）另加 `"total"`。
- **所有**回傳多筆的端點都用這個外層，包括不分頁的參照資料（`next_cursor` 永遠是 null）；不直接回傳 JSON 陣列，日後加分頁才不會破壞契約。
- 分頁的實作用 `platform/page`（第一個需要分頁的端點實作時建立：`page.NewRequest` 解析 limit／cursor，`page.Build` 產生下一頁 cursor）；預設 20 筆、上限 100 筆。
- `limit` 預設 20、最大 100，超過回 400。
- `cursor` 是伺服器編碼的不透明字串（base64url 的排序鍵），客戶端不得解析。

## 5. 錯誤格式

RFC 9457 problem+json，`Content-Type: application/problem+json`：

```json
{
  "type": "about:blank",
  "title": "Conflict",
  "status": 409,
  "code": "PARTY_ACTIVITY_CONFLICT",
  "detail": "同帳號已有角色在其他即時隊伍，請先離隊"
}
```

### 5.1 `platform/apperr`

```go
type Kind int
const (
    KindInvalid Kind = iota // 400
    KindUnauthenticated     // 401
    KindForbidden           // 403
    KindNotFound            // 404
    KindConflict            // 409
    KindTooLarge            // 413
    KindRateLimited         // 429
    KindUnavailable         // 503
    KindInternal            // 500
)
type Error struct {
    Kind    Kind
    Code    string         // 例如 PARTY_ACTIVITY_CONFLICT
    Message string         // 給使用者看的訊息（不含內部細節）
    Fields  []FieldError
    Cause   error          // 內部原因，只寫進日誌
}
```

規則：
- 業務錯誤一律是 `*apperr.Error`，依錯誤歸屬在各套件的 `errors.go`集中定義成變數或建構函式。
- 不是 `*apperr.Error` 的錯誤一律視為 500：回應只有 `SYSTEM_INTERNAL_ERROR`，完整錯誤寫日誌（含 request ID）。**絕不**把內部錯誤訊息回給客戶端。
- 錯誤碼格式為 `<範圍>_<原因>`（由 `scripts/archcheck` 檢查），前端據此判斷。命名規則見 [02 §3](02-project-layout.md#3-命名規則)。
- 平台層固定錯誤碼定義在 `internal/platform/apperr/codes.go`，依 YAGNI 原則隨對應功能用到時新增；目前常用錯誤碼包含 `ACCESS_SESSION_REQUIRED`、`ACCESS_MEMBER_REQUIRED`、`ACCESS_ORIGIN_REJECTED`、`REQUEST_VALIDATION_FAILED`、`REQUEST_NOT_FOUND`、`REQUEST_METHOD_NOT_ALLOWED`、`REQUEST_BODY_TOO_LARGE`、`SYSTEM_INTERNAL_ERROR`、`SYSTEM_SESSION_VERIFYING`（限流、冪等、外部服務不可用等錯誤碼待對應功能實作時補上）。
- `SYSTEM_SESSION_VERIFYING`（503，`Retry-After: 1`）表示暫時無法確認登入狀態，**不代表已登出**，回應不清除 cookie。Redis 連不上時，需要登入的路由、帶有 session cookie 的公開寫入，以及登入、建立訪客與 Discord 授權相關路由都回這個錯誤。帶有 cookie 的公開 GET 改以未登入身分回應，只有本人看得到的欄位依未登入處理。結果會綁定呼叫者的公開 GET 在路由設定 `RequireVerifiedSession`，同樣回 503。沒有 cookie 的請求不需查 session，不受影響。
- 閒置提醒的隊伍已不存在、已關閉或操作者已離隊時，`POST /parties/{partyId}/liveness` 回 404 `PARTY_IDLE_ACTION_EXPIRED`，前端靜默處理。

### 5.2 Kind 與 HTTP 狀態對照

| 情境 | Kind | 狀態 |
|---|---|---|
| 格式或業務驗證失敗 | Invalid | 400 |
| 沒有 session、session 失效 | Unauthenticated | 401 |
| 有身分但沒權限（含訪客做會員專屬操作） | Forbidden | 403 |
| 資源不存在，或存在但呼叫者無權得知 | NotFound | 404 |
| 狀態衝突、版本不符、唯一性衝突、冪等鍵進行中 | Conflict | 409 |
| 限流 | RateLimited | 429（附 `Retry-After`） |
| 依賴暫時不可用（外部服務未設定或故障） | Unavailable | 503 |

## 6. 身分、cookie、CORS

- 網站身分只來自 `oneshort_session` cookie。不支援 `Authorization: Bearer`（只有 `/metrics` 用 bearer token）。
- 一般路由的非 GET／HEAD／OPTIONS 請求必須帶白名單內的 `Origin`，否則回 403 `ACCESS_ORIGIN_REJECTED`。
- CORS：`Access-Control-Allow-Credentials: true`，開放前端讀取 `X-Request-ID`、`X-Oneshort-Session`、`Retry-After`、`Idempotent-Replayed` 四個回應標頭，允許的 origin 由環境設定 `HTTP.AllowedOrigins` 決定（見 [09 §1](09-operations.md#1-設定internalplatformconfig)）。
- 快速登入、Discord 回呼及確認升級宣告 `ExplicitSessionCookie: true`。中介層仍會記錄 session 活動，但不把舊憑證放回瀏覽器，避免較晚收到的錯誤或 202 覆蓋另一分頁已取得的新憑證。這項限制也適用於處理函式執行前的 429。
- `X-Oneshort-Session: changed` **只在 session token 換發（登入、建立訪客、升級）或清除（登出、因封禁結束訪客）時**加上，前端據此重建 WebSocket。Discord 回呼與確認升級若回 403，僅實際結束訪客時通知，因其他會員遭封禁或來源遭拒時不帶此標頭。滑動延展時重設 cookie 期限**不**加這個標頭（token 沒變，連線不需要重建）。

## 7. 存取等級（`httpx.Route.Access`）

每個路由在 `httpx.Route.Access` 宣告存取等級（`httpx.AccessPublic`／`AccessSession`／`AccessMember`）。`httpx.Mount` 在進入 handler 前檢查；沒填或填錯，服務啟動失敗：

| 等級 | 不符時 |
|---|---|
| `public` | 不要求登入，仍解析 session |
| `session` | 沒有 session → 401 `ACCESS_SESSION_REQUIRED` |
| `member` | 沒有 session → 401 `ACCESS_SESSION_REQUIRED`；訪客 → 403 `ACCESS_MEMBER_REQUIRED` |

這只是粗粒度的第一道關卡；資源層級的授權（隊長、幹部、本人）仍必須在 domain policy 檢查。

## 8. 冪等（`Idempotency-Key`）

- 有 session 的 POST／PUT／PATCH／DELETE 可帶 `Idempotency-Key`（UUID）。依 IP 限流的公開寫入預設忽略此鍵。只有 `POST /bug-reports` 明確啟用 `Route.IdempotentWithSession`，每次請求先計入 IP 限流，解析到 session 才處理冪等鍵。匿名一律忽略。若在其他存取等級、非依 IP 限流或非寫入的路由啟用此選項，`Mount` 會回傳錯誤並阻止啟動。見 [ADR-DRAFT-28](../adr/ADR-DRAFT-28-public-session-idempotency.md)。
- 宣告 `SessionChanged: true` 的路由（換發或清除 session，例如登出）不處理 `Idempotency-Key`（`Route.AcceptsIdempotencyKey` 回 false，契約也不宣告這個參數）：重放無法還原原本的 `Set-Cookie`，重送會拿到沒有新 session 的成功回應。
- 範圍：`(account_id, key)`，並記錄 method、路徑（含 query）、body 雜湊。
- 回應有不相容的契約變更時，受影響的路由可設定 `Route.ReplayVersion`。比對時在方法後加一個空格與固定版本值。未設定的路由維持既有比對方式。版本不相符時回 409 `IDEMPOTENCY_KEY_MISMATCH`，原帳號與冪等鍵仍受唯一約束保護。先重新查詢結果，避免直接換鍵重送。
- 流程：
  1. 中介層查 `platform.idempotency_keys`。雜湊不同回 409 `IDEMPOTENCY_KEY_MISMATCH`，沒有紀錄則往下執行。已完成且雜湊相同時，先執行路由宣告的 `AuthorizeReplay`（若有），通過才重放原狀態碼與 body。拒絕時回傳目前的授權錯誤，不執行寫入。
  2. 用例的 `tx.Run` 偵測 ctx 內有冪等鍵 → 在**同一交易**插入紀錄（`BeginHook`，只存帳號、鍵與請求雜湊）；插入遇到唯一鍵衝突（另一個相同請求正在執行或剛完成）→ 中止，回 409 `REQUEST_IN_PROGRESS`（客戶端稍後重試會拿到重放結果）。這保證最多執行一次；用例本身不感知冪等。
  3. **回應在 commit 之後存**　handler 結束後，若這次請求的交易確實 commit（`db.AfterCommit` 標記），中介層以單一 `UPDATE` 把狀態碼、`Content-Type` 與 body 存進同一筆紀錄。之後的重送仍依步驟 1 檢查。回應超過 1 MiB 時不存（記 warn log），該紀錄維持「處理中」。
  - 用例回傳錯誤時交易 rollback、紀錄一起消失，重試會重新執行。交易已 commit 之後 handler 才回的錯誤狀態碼照樣存下並重放（`TestIdempotency_ReplaysAnErrorReturnedAfterTheTransactionCommitted`）。若這個 commit 同時撤銷了請求自己的 session，重送會因為沒有 session 而回 401，不會重放。
  - 已知時間窗：commit 之後、回應存入之前程序當掉，或回應超過上限時，該鍵的重送會回 409 `REQUEST_IN_PROGRESS`，直到 24 小時後清除；業務**不會**重複執行。使用者可用新的鍵重送，或先查詢資源現況。
- 錯誤碼：鍵不是 UUID → 400 `IDEMPOTENCY_KEY_INVALID`；同鍵不同請求 → 409 `IDEMPOTENCY_KEY_MISMATCH`；處理中或無法重放 → 409 `REQUEST_IN_PROGRESS`。
- 請求雜湊 = SHA-256（方法、路徑與 query、body）。重放的回應加 `Idempotent-Replayed: true`，不還原 `Set-Cookie`；重放仍會經過限流。
- 保留 24 小時（`platform.idempotency-retention` 每小時分批清除）。
- 限制：一個帶冪等鍵的請求只能有一個寫入交易（本來就是「一個用例一個交易」）；同一請求內第二次 `tx.Run` 會遇到自己插入的紀錄而回 409。沒有 session 的路由、`SessionChanged` 路由與 GET／HEAD 忽略 `Idempotency-Key`。

## 9. 回應標頭

| 標頭 | 何時 |
|---|---|
| `X-Request-ID` | 每個回應（沿用客戶端提供的或自行產生） |
| `Cache-Control: no-store` | 所有含個人資料的回應（預設） |
| `Cache-Control: public, max-age=300` | 只限 catalog |
| `Cache-Control: public, max-age=3600`、`X-Content-Type-Options: nosniff` | 只限角色頭像與公會圖示的圖片回應（`GET /characters/{characterId}/avatar`、`GET /guilds/{guildId}/icon`），一律經 `httpx.WritePublicImage` 輸出並移除 `Set-Cookie`；讀取失敗的 404 維持 `no-store` |
| `Retry-After` | 429、503，能估計等待時間時才附上（整數秒，至少 1） |
| `X-Oneshort-Session: changed` | session 換發或清除時（§6） |
| `Idempotent-Replayed: true` | 冪等重放的回應（§8） |

`api/openapi.json` 宣告 `Idempotency-Key`、`X-Oneshort-Session`、`Idempotent-Replayed` 與 `Retry-After`，整合測試會核對回應帶的這三個回應標頭都有在對應狀態碼宣告。
