# ADR-DRAFT-12：HTTP 層改用 Gin 手寫路由與 handler，不用 oapi-codegen

- 狀態：部分取代（by [ADR-DRAFT-13](ADR-DRAFT-13-code-first-contract-export.md)：決策第 6 點；by [ADR-DRAFT-14](ADR-DRAFT-14-flat-go-modules.md)：`httpapi` 子套件邊界限制；其餘仍有效）
- 日期：2026-12-02
- 範圍：全 API、即時事件 payload 型別、`platform/httpx`、各模組 `httpapi`
- 取代：[ADR-DRAFT-06](ADR-DRAFT-06-contract-first-openapi.md) 決策第 2 點（後端由契約產生）、第 4 點（中介層依契約驗證請求）與第 7 點（為了 oapi-codegen 選 3.0.3 的理由）

## 背景

ADR-DRAFT-06 讓 oapi-codegen 從 `api/openapi.yaml` 產生 `internal/apigen`（models + strict server 介面 + 內嵌 spec），從 `api/events.yaml` 產生 `internal/eventgen`，執行期再用 kin-openapi 依內嵌 spec 找路由、驗證請求、讀 `x-access`。

使用者（專案唯一開發者）在 Phase 0 完成後評估：產生出來的 strict server 介面、`RequestObject`／`ResponseObject` 型別、`nullable.Nullable[T]` 與執行期 spec 驗證不好讀也不好追，增加理解成本；希望 HTTP 層用熟悉、常見的 Gin 寫法，看程式碼就能知道路由、驗證與權限。決定時（2026-12-02）尚未有任何業務 operation，改動成本最低。

## 決策

1. **路由與 handler 用 Gin（`github.com/gin-gonic/gin`）手寫。** 各模組 `httpapi.Routes()` 回傳 `[]httpx.Route{Method, Path, Access, Handler}`；組裝根以 `httpx.Mount` 掛在 `/api/v3`。handler 型別是 `func(*gin.Context) error`，回傳的錯誤一律由 `httpx.ErrorWriter` 轉成 problem+json。
2. **請求驗證用 struct tag。** request struct 以 `json`／`form`／`uri` tag 命名欄位、`binding` tag（go-playground/validator，Gin 內建）寫規則，以 `httpx.BindJSON`／`BindQuery`／`BindURI` 解碼並驗證；錯誤轉成 `REQUEST_VALIDATION_FAILED`，欄位名與 JSON 欄位名相同。PATCH 的三態欄位直接用 `opt.Optional[T]`（自己實作 `UnmarshalJSON`）。
3. **存取等級寫在程式碼。** 每個 `httpx.Route` 必填 `Access`（public／session／member／admin），`Mount` 在 handler 前檢查；沒填或填錯時啟動失敗。
4. **中介層全部改成 Gin middleware**，功能不變：request id、存取日誌與 metrics、panic 復原、安全標頭、body 上限、CORS／Origin 檢查、session 解析；404／405 也回 problem+json。
5. **即時事件 payload 改成手寫 Go struct**，放在 `internal/events`，並在 `events.All` 登記事件類型。
6. **`api/openapi.yaml`、`api/events.yaml` 保留，改為「給前端的 API 文件」**，不再產生後端程式碼。前端仍可用它們產生 TypeScript 型別。為了避免文件與程式碼漂移（ADR-DRAFT-06 拒絕「手寫 handler + 手寫文件」的理由），用測試機械化比對：
   - `testkit.RequireRoutesMatchDoc`（`internal/app` 整合測試）：掛載的路由與 openapi.yaml 的 operation 一一對應（method、路徑、`x-access`），`x-status: unreleased` 的 operation 必須有文件但不掛載。
   - `testkit.RequireMatchesContract`：handler 測試的回應必須符合 openapi.yaml 的狀態碼與 schema。
   - `internal/events` 單元測試：`events.All` 與 events.yaml 中標了 `x-event` 的 schema 一一對應，欄位名稱與 required 相同。
   - archcheck 繼續雙向比對錯誤碼與 `ErrorCode`、兩份文件的同名列舉；redocly 繼續 lint。
7. problem+json、錯誤碼登記、`x-access` 四個等級、路徑與 JSON 慣例維持 ADR-DRAFT-06 與 framework/05 的規定。

## 考慮過的方案（含被拒理由）

| 方案 | 結論 |
|---|---|
| A. 維持 oapi-codegen 契約優先（ADR-DRAFT-06） | 拒絕：產生碼與執行期 spec 驗證是理解專案的主要障礙；使用者決定不用 |
| B. Gin 手寫 + 文件 + 測試比對（本決策） | 採納：寫法常見、程式碼即可看出路由、驗證與權限；漂移靠測試擋下，代價是改 API 時要同時改程式與文件 |
| C. 標準庫 `net/http`（Go 1.22 路由）手寫 + 文件 + 測試比對 | 拒絕：少一個依賴，但綁定、驗證、錯誤欄位都要自己寫，使用者偏好 Gin 的寫法 |
| D. 從程式碼產生文件（swaggo 註解） | 拒絕：舊系統已證明註解會漂移（ADR-DRAFT-06 背景），且又回到產生碼 |

依安全性 > 維護性 > 效能比較：B 與 A 的安全控制相同（存取等級、Origin 檢查、body 上限、輸入驗證都保留，存取等級改為必填欄位、漏填啟動失敗）；維護性上 B 對唯一開發者更好讀；效能差異可忽略。

## 後果（好處／代價）

**好處**
- handler、驗證規則、權限都在同一個 Go 檔案看得到，不用理解產生碼。
- 不再需要 `make generate` 產生 HTTP 與事件型別（sqlc 仍產生）；少一個工具（oapi-codegen）與 `oapi-codegen/nullable`。

**代價**
- 文件不再是唯一來源：改 API 或事件時要同時改 Go 程式與 yaml。路由清單、存取等級、事件欄位由測試擋；request schema 的細部規則（長度、範圍）與 `binding` tag 是否一致**沒有自動比對**，靠 code review 與 `RequireMatchesContract` 涵蓋的回應。
- 少了「漏實作 operation 編譯失敗」，改由 `RequireRoutesMatchDoc` 在整合測試中失敗。
- Gin 帶進較多間接依賴（validator、sonic、quic-go 等），由 Dependabot 與 govulncheck 追蹤。
- 執行期不再依 spec 驗證請求；未在 struct 定義的 JSON 欄位會被忽略（與 OpenAPI 預設 `additionalProperties: true` 相同）。

## 驗證方式

- `make test`：`internal/events` 比對測試、`platform/httpx` 的路由／權限／綁定測試、archcheck 規則測試。
- `make test-integration`：`TestRoutesMatchAPIDoc`、各模組 HTTP 測試的 `RequireMatchesContract`。
- archcheck：只有 `httpapi`、`platform/httpx`、組裝根（與 testkit、scripts）可以 import Gin；app 不得 import `net/http` 或 `platform/httpx`。
- golangci-lint depguard 禁止 oapi-codegen 與其他 HTTP 框架。

## 相關文件

- [framework/05-api-conventions](../framework/05-api-conventions.md)
- [framework/03-module-anatomy](../framework/03-module-anatomy.md)
- [ADR-DRAFT-06](ADR-DRAFT-06-contract-first-openapi.md)
