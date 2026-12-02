# 框架 05 — API 慣例

## 1. Gin 手寫 handler + API 文件

HTTP 層用 Gin 手寫，**不產生程式碼**（[ADR-DRAFT-12](../adr/ADR-DRAFT-12-gin-handwritten-http.md)）。兩份 OpenAPI **3.0.3** 檔是**給前端的 API 文件**，與程式碼由測試保持一致：

| 檔案 | 內容 | 對應的 Go 程式 | 怎麼保持一致 |
|---|---|---|---|
| `api/openapi.yaml` | HTTP operation、schema、錯誤碼 | 各模組 `httpapi`（路由、request／response struct）、`apperr` 錯誤碼 | `testkit.RequireRoutesMatchDoc`（路由、method、`x-access`）、`testkit.RequireMatchesContract`（回應）、archcheck（錯誤碼雙向比對） |
| `api/events.yaml` | 每種即時事件的 `data`（只有 `components/schemas`） | `internal/events` 的 payload struct 與 `events.All` | `internal/events` 單元測試（事件清單、欄位名、required） |

- 兩份檔案**完全獨立、不互相 `$ref`**；事件需要的列舉（例如隊伍狀態）在 events.yaml 內自行定義，值必須與 openapi.yaml 相同（archcheck 比對同名列舉）。
- 流程：改 yaml 文件 → 寫或改 Go 程式（路由、struct、驗證 tag）→ 測試確認一致。**同一個 PR 內兩邊一起改**；只改其中一邊會讓測試失敗或留下漂移。
- 前端以同兩份文件產生 TypeScript 型別與 client（`openapi-typescript` + `openapi-fetch`）。
- CI：`redocly lint`、上述比對測試、archcheck。
- 每個 operation 在文件中必須有：`operationId`（PascalCase 動詞開頭，與 app 用例同名）、`tags`（模組名）、`x-access`、所有成功回應、`default` 錯誤回應（`Problem`）。需要非預設限流時加 `x-rate-limit`（類別見 [07 §6](07-security.md#6-限流platformratelimit)）。後端已完成但前端尚未串接的 operation 標 `x-status: unreleased`，並且**不放進** `Routes()`（比對測試會檢查）。
- 文件**沒有**自動比對 request 的細部規則（長度、範圍、格式）：`binding` tag 與 yaml 的 `maxLength`／`minimum` 等要人工保持一致，review 時檢查。

### 1.1 handler 寫法

```go
// internal/party/httpapi/routes.go
func (h *Handler) Routes() []httpx.Route {
    return []httpx.Route{
        {Method: http.MethodPatch, Path: "/parties/:partyId/applications/:applicationId", Access: httpx.AccessSession, Handler: h.ReviewApplication},
    }
}

// internal/party/httpapi/review_application.go
type reviewApplicationURI struct {
    PartyID       string `uri:"partyId" binding:"required,uuid"`
    ApplicationID string `uri:"applicationId" binding:"required,uuid"`
}

type reviewApplicationRequest struct {
    Action string               `json:"action" binding:"required,oneof=ACCEPT REJECT"`
    Note   opt.Optional[string] `json:"note"` // 三態欄位的寫法示意：沒給／null／值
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
    ctx := c.Request.Context()
    out, err := h.svc.ReviewApplication(ctx, principal.From(ctx), reviewApplicationInput(uri, req))
    if err != nil {
        return err // httpx 轉成 problem+json
    }
    c.JSON(http.StatusOK, toApplication(out))
    return nil
}
```

- 路徑參數用 Gin 語法 `:partyId`，文件中寫 `{partyId}`，比對測試會自動轉換。
- request／response struct 定義在 httpapi，欄位名用 `json`／`form`／`uri` tag（snake_case），規則用 `binding` tag；字串長度（`max`）以字元數計。可省略的數字查詢參數用指標（`*int` + `omitempty`），否則 0 會被當成沒給。
- `BindJSON` 要求 `Content-Type: application/json`；body 超過上限回 413 `REQUEST_BODY_TOO_LARGE`；其他解碼或驗證錯誤回 400 `REQUEST_VALIDATION_FAILED`，`errors[].field` 是 JSON 欄位名。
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
| GET 不得有副作用 | 舊系統「讀取順便修資料」的做法禁止 |
| PATCH = 部分更新，必須區分「沒給」「給 null」「給值」 | request struct 欄位用 `opt.Optional[T]` |
| PUT = 整包取代，需要版本號時帶 `revision` | `PUT /parties/{partyId}` |
| DELETE 成功回 204 | |
| 建立成功回 201 + 資源本體 | |

## 3. JSON

| 項目 | 規則 |
|---|---|
| 欄位名 | snake_case |
| 時間 | RFC 3339 UTC 字串（`2026-12-01T08:00:00Z`） |
| ID | UUID 字串 |
| 列舉 | 全大寫 snake 字串，在文件用 `enum` 列出、request struct 用 `oneof` 驗證 |
| 空值 | 可選欄位沒有值時省略或為 `null`，在文件明確標示；不用空字串代表「沒有」 |
| 純文字 | 原樣回傳，不做 HTML 跳脫（前端以文字渲染） |
| 富文字 | 欄位名以 `_html` 結尾，內容已依白名單清洗 |

## 4. 分頁

- 列表一律 keyset：`?limit=20&cursor=<opaque>`。
- 回應：`{ "items": [...], "next_cursor": "..." | null }`；需要總數的端點（如參與歷史）另加 `"total"`。
- **所有**回傳多筆的端點都用這個外層，包括不分頁的參照資料（`next_cursor` 永遠是 null）；不直接回傳 JSON 陣列，日後加分頁才不會破壞契約。參照：`api/openapi.yaml` 的 `RaidTargetList`。
- 分頁的實作用 `platform/page`（`page.NewRequest` 解析 limit／cursor，`page.Build` 產生下一頁 cursor）；預設 20 筆、上限 100 筆。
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
  "detail": "這個角色已經在另一個進行中的隊伍",
  "errors": [{ "field": "character_id", "code": "PARTY_ACTIVITY_CONFLICT" }]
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
- domain 與 app 回傳的業務錯誤一律是 `*apperr.Error`，在 `domain/errors.go` 集中定義成變數或建構函式。
- 不是 `*apperr.Error` 的錯誤一律視為 500：回應只有 `SYSTEM_INTERNAL_ERROR`，完整錯誤寫日誌（含 request ID）。**絕不**把內部錯誤訊息回給客戶端。
- 錯誤碼在 `api/openapi.yaml` 的 `ErrorCode` enum 登記，前端據此判斷。新增錯誤碼 = 同時改 `apperr` 與文件（archcheck 雙向比對）。命名規則見 [02 §3](02-project-layout.md#3-命名規則)。
- 平台層固定錯誤碼（定義在 `internal/platform/apperr/codes.go`）：`ACCESS_SESSION_REQUIRED`、`ACCESS_MEMBER_REQUIRED`、`ACCESS_ADMIN_REQUIRED`、`ACCESS_ORIGIN_REJECTED`、`REQUEST_VALIDATION_FAILED`（請求解碼或 `binding` 驗證失敗）、`REQUEST_NOT_FOUND`（沒有這個路由，404）、`REQUEST_METHOD_NOT_ALLOWED`（405）、`REQUEST_BODY_TOO_LARGE`（413）、`REQUEST_RATE_LIMITED`、`REQUEST_IN_PROGRESS`、`IDEMPOTENCY_KEY_MISMATCH`、`SYSTEM_INTERNAL_ERROR`、`SYSTEM_UNAVAILABLE`。
- 「已經被別人處理」類的閒置提醒操作（舊 `PARTY_IDLE_ACTION_*`）保留同名錯誤碼，前端靜默處理。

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

- 身分只來自 `oneshort_session` cookie。不支援 `Authorization: Bearer`（只有 `/metrics` 用 bearer token）。
- 所有非 GET／HEAD／OPTIONS 請求必須帶白名單內的 `Origin`，否則 403 `ACCESS_ORIGIN_REJECTED`——這是 CSRF 的主要防線（cookie 可能是 `SameSite=None`）。
- CORS：`Access-Control-Allow-Credentials: true`，允許的 origin 由環境設定 `HTTP.AllowedOrigins` 決定（見 [09 §1](09-operations.md#1-設定internalplatformconfig)）。
- `X-Oneshort-Session: changed`（取代舊 `X-Oneshort-Guest-Session`）**只在 session token 換發（登入、建立訪客、升級、合併）或清除（登出）時**加上，前端據此重建 WebSocket。滑動延展時重設 cookie 期限**不**加這個標頭（token 沒變，連線不需要重建）。

## 7. 存取等級（`x-access`）

每個路由在 `httpx.Route.Access` 宣告存取等級（`httpx.AccessPublic`／`AccessSession`／`AccessMember`／`AccessAdmin`），文件同一個 operation 標相同的 `x-access: public | session | member | admin`（比對測試檢查）。`httpx.Mount` 在進入 handler 前檢查；沒填或填錯，服務啟動失敗：

| 等級 | 不符時 |
|---|---|
| `session` | 沒有 session → 401 `ACCESS_SESSION_REQUIRED` |
| `member` | 沒有 session → 401 `ACCESS_SESSION_REQUIRED`；訪客 → 403 `ACCESS_MEMBER_REQUIRED` |
| `admin` | 沒有 session → 401 `ACCESS_SESSION_REQUIRED`；非管理員 → 403 `ACCESS_ADMIN_REQUIRED` |

這只是粗粒度的第一道關卡；資源層級的授權（隊長、幹部、本人）仍必須在 domain policy 檢查。

## 8. 冪等（`Idempotency-Key`）

- 適用：有 session 的 POST／PUT／PATCH／DELETE，客戶端可選擇帶 `Idempotency-Key`（UUID）。
- 範圍：`(account_id, key)`，並記錄 method、路徑（含 query）、body 雜湊。
- 流程：
  1. 中介層查 `platform.idempotency_keys`：已完成且雜湊相同 → 重放儲存的狀態碼與 body；雜湊不同 → 409 `IDEMPOTENCY_KEY_MISMATCH`；沒有紀錄 → 往下執行。
  2. 用例的 `tx.Run` 偵測 ctx 內有冪等鍵 → 在**同一交易**插入紀錄（`BeginHook`）；唯一性衝突代表另一個相同請求正在執行或已完成 → 中止，回 409 `REQUEST_IN_PROGRESS`（客戶端稍後重試會拿到重放結果）。這保證最多執行一次。
  3. **結果在同一交易內寫入**：用例的回傳值在 commit 之前序列化存進同一筆紀錄（`platform/db` 的 commit 前鉤子，由 `platform/idempotency` 註冊；用例本身不感知冪等）。commit 成功即代表「已完成且可重放」，重放時 handler 以存下的回傳值重新產生同樣的回應。因此不存在「業務已 commit、紀錄卻停在處理中」的狀態：程序在任何時間點當掉，重試不是拿到重放結果，就是整個交易沒發生、可以安全重做。
  - 用例回傳業務錯誤時交易 rollback、紀錄一起消失，重試會重新執行（錯誤不快取）。
- 保留 24 小時（排程清除）。重放不還原 `Set-Cookie`。
- 限制：一個帶冪等鍵的請求只能有一個寫入交易（本來就是「一個用例一個交易」）。

## 9. 回應標頭

| 標頭 | 何時 |
|---|---|
| `X-Request-ID` | 每個回應（沿用客戶端提供的或自行產生） |
| `Cache-Control: no-store` | 所有含個人資料的回應（預設） |
| `Cache-Control: public, max-age=300` | 只限 catalog |
| `Retry-After` | 429、503 |
