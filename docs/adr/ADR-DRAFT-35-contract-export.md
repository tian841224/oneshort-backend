# ADR-DRAFT-35：路由宣告請求與回應型別，以 reflect 匯出 OpenAPI 給前端

- 狀態：草稿。文中的 `/admin/*`、`AdminRoutes` 與 Telegram webhook 已由 [ADR-DRAFT-47](ADR-DRAFT-47-remove-admin.md) 移除
- 日期：2026-12-17
- 範圍：platform/httpx、各業務模組的 `Routes()`、`internal/events`、錯誤碼、`scripts/`、Makefile、CI、前端契約交接
- 延伸：[ADR-DRAFT-13](ADR-DRAFT-13-code-first-contract-export.md) 決策第 4、5 點
- 部分取代：ADR-DRAFT-13 決策第 2 點中移除回應 schema 驗證（`RequireMatchesContract`）的部分。本 ADR 改以匯出的 `api/openapi.json` 在測試期驗證回應（決策第 4 點）；同一點其餘內容（移除 `contract.go` 的其他比對工具、archcheck 的 YAML 比對、`kin-openapi` 與 redocly）不變

## 背景

ADR-DRAFT-13 決定以 Go 程式碼為唯一契約來源，等前端串接時再從程式碼自動匯出規格或 TypeScript 型別，候選工具為 `tygo` 或自寫 reflect 匯出器。2026-12-17 前端開始串接，需要這份匯出。

盤點現況後，有三個限制決定了做法：

1. `httpx.Route` 只有 `Method`、`Path`、`Access`、`RateLimit`、`Handler` 等欄位。請求與回應型別只出現在 handler 內部（`httpx.BindJSON(c, &req)`、`c.JSON(status, x)`），程式碼裡沒有「哪條路由用哪個型別」的結構化資料。
2. 各模組 HTTP 檔案的 request／response struct 全部未匯出，而且跨模組同名，例如 `guild` 與 `party` 都有 `detailResponse`、`summaryResponse`。
3. 錯誤碼是散在 `internal/platform/apperr/codes.go` 與各模組 `errors.go` 的字串常數，執行期沒有清單；即時事件則已集中在 `events.All`。

前端要的是三件事：每條路由的請求、查詢參數與回應型別；即時事件依 `type` 區分的 payload 型別；全部錯誤碼的清單。輸出格式採 OpenAPI 3.1，使用端可用通用的 OpenAPI 工具（例如 openapi-typescript）產生型別。

## 決策

1. **`httpx.Route` 新增型別宣告欄位**（型別為 `any` 的欄位都填該型別的零值，例如 `Request: createRequest{}`）：
   - `Request` 是 JSON body，`Query` 是查詢參數 struct，`URI` 是路徑參數 struct。POST、PUT、PATCH 一律要填 `Request`，不讀 body 的路由填 `httpx.NoBody{}`（例如 `POST /auth/logout`、`POST /parties/:partyId/liveness`）。沒有 `URI` struct 的路由，路徑參數由 `Path` 的 `:name` 推導為字串；有的話取其 `binding` 規則（例如 `uuid`）作為格式。
   - `Response` 與 `Status` 是成功回應的型別與狀態碼。回傳無內容的路由填 `Response: httpx.NoContent{}`，`Status` 省略時為 204；其餘省略時為 200，回 201 等其他狀態碼要明確填寫。同一型別會依情況回不同成功狀態碼時改填 `Statuses`，例如 `PUT /admin/announcements/primary` 回 200 或 201。
   - `Errors`（`map[int]any`）宣告在 problem+json 之外多帶欄位的錯誤回應。目前專案路由沒有使用，由匯出器測試的 fixture 驗證。
   - `SessionChanged` 宣告成功回應會帶 `X-Oneshort-Session: changed`。這個標頭由 handler 換發或清除 session 時自行加上，無法從路由推導，所以靜態宣告（OS-38）。
2. **自寫匯出器 `scripts/contractexport`**：只用標準函式庫（`reflect`、`encoding/json`、`go/parser`），不新增依賴。輸出單一檔案 `api/openapi.json`（OpenAPI 3.1），內容：
   - `paths`：以 `app` 提供的路由清單產生，包含目前掛載的路由與「前端接入前只在整合測試掛載」的路由群組（`DirectRoutes`、`BugReportRoutes`、`SummaryRoutes`），後者標 `x-oneshort-mounted: false`。`DevRoutes` 也輸出並標 `x-oneshort-dev: true`，供前端端對端測試取得測試 session 的型別；它們只在 `APP_ENV=local` 掛載，前端只能在測試中呼叫。每個 operation 帶 `x-access`、`tags`（模組名）。
   - 錯誤回應：每個 operation 都輸出 `default: Problem`（problem+json），`code` 欄位引用 `ErrorCode` 列舉，涵蓋中介層與 handler 回的所有錯誤狀態碼。在 `Errors` 宣告的狀態碼另外列出，輸出 `anyOf: [Problem, 宣告型別]`（宣告型別多帶欄位，也同時符合 `Problem`，不能用 `oneOf`），因為同一狀態碼可能有多種形狀。
   - 標頭（OS-38）：一律用標準的 `parameters`（`in: header`）與 `responses.<code>.headers`，openapi-typescript 才讀得到，不用 `x-` 擴充欄位。
     - `Idempotency-Key`：`Route.AcceptsIdempotencyKey()` 為真的路由列為選填的請求標頭，`Mount` 也用同一個判斷決定是否掛冪等中介層，兩者不會分歧。中介層只要交易 commit 就存下回應，不限 2xx（`TestIdempotency_ReplaysAnErrorReturnedAfterTheTransactionCommitted`）；所以這些路由的每個回應（成功、`Errors`、`default` 與 429、503）都宣告選填的 `Idempotent-Replayed: true`。
     - `X-Oneshort-Session`：`SessionChanged` 的路由在成功回應宣告。冪等重放不還原這個標頭，所以是選填。
     - `Retry-After`：每條路由都經過限流與 session 解析，都可能回 429 或 503，所以每個 operation 都引用共用回應 `TooManyRequests`、`ServiceUnavailable`（接受冪等鍵的路由引用另外宣告重放標頭的 `IdempotentTooManyRequests`、`IdempotentServiceUnavailable`），兩者都宣告選填的 `Retry-After`（整數秒，至少 1）。伺服器只在能估計等待時間時附上，例如 `IDENTITY_DISCORD_UNAVAILABLE` 的 503 就不附。路由不能在 `Errors` 另外宣告 429 或 503，否則匯出失敗。`/ws` 握手不在 `paths` 內，它回 429、503 時的 `Retry-After` 不在契約中。
     - 宣告寫在 `components.parameters`、`components.headers`、`components.responses`，operation 以 `$ref` 引用。
   - `components.schemas.ErrorCode`：重用 `scripts/archcheck` 的錯誤碼掃描，範圍相同：`internal/` 下全部非測試 `.go` 檔中 `apperr.<Kind>("CODE", …)` 的字串參數（`errorConstructors`），加上 `apperr/codes.go` 的常數。平台層任意檔案宣告的錯誤碼（例如 `SYSTEM_SHUTTING_DOWN`）與業務模組 `errors.go`、`domain/errors.go` 的錯誤碼都包含在內。掃描邏輯抽成 `scripts/` 下兩者共用的套件，避免範圍分歧。
   - `components.schemas.RealtimeEvent`：由 `events.All` 加上平台層的 `system.resync`、`subscription.revoked` 產生，`oneOf` 每種事件一個 `{id, room, type, data, ts}` 變體，以 `type` 為 discriminator，openapi-typescript 會轉成可依 `type` 縮小範圍的聯集型別。
   - 通知的聯集（OS-13）：`MessagingNotificationItem` 與 `EventsNotificationCreated` 的 `data` 在 Go 是 `json.RawMessage`，內容由 `type` 決定。各類型的 `data` struct 登記在 `messaging.NotificationData`，`scripts/contractexport/union.go` 據此把兩個 schema 輸出成以 `type` 為 discriminator 的 `oneOf`，變體名稱為原名接上類型，例如 `MessagingNotificationItemPartyClosed`。登記的類型與 `NotificationType` 的列舉值不同、型別沒有輸出到契約，或用在請求時匯出失敗。
   - WebSocket 協定：另輸出客戶端操作（`subscribe`、`unsubscribe`、`chat.send`）與伺服器回覆（`ack`、`error`）的 schema。目前的協定 struct（`clientFrame`、`ackFrame`、`errorFrame`）未匯出，`chat.send` 的欄位定義在 messaging 的 `sendChatRequest`，因此：`realtime` 匯出外層協定型別；`ClientOpHandler` 新增回傳請求與 ack `data` 型別零值的方法（`chat.send` 由 messaging 宣告），匯出器由此組出每個操作的 schema。
3. **型別對應規則（無法對應就失敗，不猜）**：
   - schema 名稱為「宣告該型別的模組目錄名 + 型別名」的 PascalCase，與哪個模組的路由回傳無關：`internal/party` 的 `detailResponse` → `PartyDetailResponse`；`internal/party/domain` 的 `Kind` → `PartyKind`（子套件用所屬模組目錄名，不用 `domain`）；stats 路由回傳的 `identity.OnlineCharacter` 仍為 `IdentityOnlineCharacter`。泛型的外層型別只用型別名、不加套件前綴，再接型別參數的 schema 名稱，例如 `page.Page[summaryResponse]`（party）→ `PagePartySummaryResponse`。`internal/platform/*`、`internal/kernel/*` 與 `internal/events` 不屬於業務模組，以最內層套件名為前綴，例如 `realtime` 的協定型別 → `Realtime…`、`events.ChatSender` → `EventsChatSender`。同一型別只輸出一個 schema；不同型別產生同名時匯出失敗。
   - 具名字串或整數型別（例如 party domain 的 `Kind`、`Status`，guild domain 的 `Role`）：以 `go/parser` 掃描同套件中該型別的具型別常數，輸出為 `enum`；找不到常數時只輸出底層型別，並在匯出時列出警告。直接用 `string` 表示、又沒有 `binding:"oneof=…"` 的列舉性欄位不會變成 `enum`，包括回應（例如隊伍詳情與列表的 `kind`）、請求（例如 `createPartyRequest` 的 `kind`、`scope`、`type`）與查詢參數（例如 `listPartiesQuery` 的 `status`、`kind`、`type`、`time_scope`）；7.2 實作時列出這些欄位，改用具名型別或補上 `oneof` 另案處理。7.2c 一律改用具名型別、不用 `oneof`，handler 照舊 `Parse`，錯誤碼與大小寫處理不變。即時事件與通知的 payload 不能引用業務模組的型別，改在匯出器登記「欄位 → 列舉型別」；登記的欄位不存在、底層型別不同或沒有輸出到契約時匯出失敗。請求與查詢的 `enum` 列出該型別的全部值，用例可能再縮小範圍，例如職務調整不接受 `LEADER`、配對紀錄篩選只接受 `GENERATED`、公開列表的狀態篩選只接受招募中與已滿員；這些限制由錯誤回應表達，不另建型別。
   - 欄位與參數名：`Request` 與回應用 `json` tag，`Query` 用 `form` tag，`URI` 用 `uri` tag。
   - required：回應中沒有 `omitempty`／`omitzero` 的欄位列為 required；`Request`、`Query`、`URI` 只有 `binding:"required"` 的欄位列為 required。
   - 可 null：回應中的指標、`Request` 中沒有 `binding:"required"` 的指標，以及 `opt.Optional[T]`（不列為 required，PATCH 三態）。`Request` 中有 `binding:"required"` 的指標，以及 `binding:"dive,required"` 的陣列元素不可為 null；查詢與路徑參數無法表達 null，指標也不可為 null，且不能用 `opt.Optional[T]`。匯出器無法得知用例是否接受某個 `opt.Optional[T]` 欄位為 null，所以一律輸出可 null；實際拒絕 null 的欄位列入 roadmap 7.2c 另案標示。7.2c 以 `contract:"nonnull"` 標示這些欄位，輸出為不可 null。
   - `time.Time` → `string`／`date-time`，`uuid.UUID` → `string`／`uuid`，`json.RawMessage` → 任意值（通知的 `data` 例外，見決策第 2 點）。
   - `binding` tag 轉成 `required`、`minLength`／`maxLength`、`minimum`／`maximum`、`enum`（`oneof`）。不認得的規則保留原文於 `x-binding`，不丟棄。
   - `contract` tag 只給匯出器讀，補上 `binding` 表達不了、由用例或領域層驗證的限制。不寫進 `binding`，因為 Gin 遇到未註冊的驗證規則會在執行期 panic，而且改 `binding` 會改變錯誤碼。鍵以逗號分隔，其他值匯出失敗：
     - `nonnull`：只用於 `opt.Optional[T]`。
     - 上下限（OS-39）：`minLength`／`maxLength`（字串）、`minimum`／`maximum`（整數）、`minItems`／`maxItems`（陣列），值是非負整數，型別不符時匯出失敗。同一個界線已寫在 `binding` 時匯出失敗，避免兩處數字不一致；`binding` 已有的界線保留原處。輸出具名列舉或 struct 的 `$ref` 欄位不能加上下限。
     - `pattern=<regex>`：只用於字串，必須是最後一個鍵，regex 取等號後的全部內容，所以可以含逗號。
   - `doc` tag 輸出為欄位的 `description`（請求與回應都適用），寫伺服器怎麼計算或額外規則。
   - 請求欄位的上下限宣告伺服器實際驗證用的數字（字元數以 Unicode code point 計），計算方式寫在 `doc`：先去掉前後空白、去除重複後才計數、只有一般隊伍檢查、只在某個條件下檢查、另有位元組上限等。上限取決於其他欄位或目前狀態時（例如最低等級不能高於最高等級、公會容量不能小於目前人數）只寫 `doc`。清理 HTML 後才計算長度的欄位（公會介紹、公告內文、公會聊天）以清理後 HTML 的上限宣告原文的 `maxLength` 當近似值，可見字數寫在 `doc`。同一個請求型別在不同路由有不同上限時拆成兩個型別（置頂公告與跑馬燈）。
   - 請求端沒有執行期核對，宣告的數字由各模組的單元測試保護：`testkit.ContractLimitTags` 從路由列出所有帶上下限或 `pattern` 的欄位，模組在同套件以領域常數組出期望表，兩者必須完全相同。驗證程式中寫死的數字先抽成具名常數。
   - 其他實作 `json.Marshaler` 或 `json.Unmarshaler` 的型別（例如 guild 的 `matchList[T]`、會拒絕未知欄位的 `runMatchRequest`）要在匯出器登記對應方式，未登記就讓匯出失敗。
4. **防漂移**：
   - 靜態檢查（單元測試）：每條路由都填 `Response`（或 `httpx.NoContent{}`），POST、PUT、PATCH 都填 `Request`（或 `httpx.NoBody{}`），每個 `ClientOpHandler` 都宣告請求與 ack 型別；各模組的 `Routes()` 必須能在零值 `Module` 上呼叫（只取方法值，不碰依賴），匯出器才能在沒有資料庫的情況下執行。
   - 執行期核對（只在測試啟用）：`httpx.Mount` 增加測試用的契約核對選項，HTTP 整合測試的組裝一律開啟。開啟時，`httpx.BindJSON`、`BindStrictJSON`、`BindQuery`、`BindURI` 記錄實際綁定的型別，並依下列規則核對，不符就讓該次請求以測試錯誤失敗。正式啟動不開啟，不影響執行期行為。
     - 綁定了路由沒宣告的型別，或型別與宣告不同：不論請求結果都失敗。
     - 宣告了卻沒綁定：只在 handler 有執行、回 2xx、且回應沒有 `Idempotent-Replayed` 標頭時檢查；被中介層擋下（401、403、429）、handler 提早回錯與冪等重放不檢查。
     - 回應：以已提交的 `api/openapi.json` 驗證實際回應（`httpx` 只提供核對掛點，驗證器放在 `internal/testkit`，測試時載入該檔；檔案是否最新由 `check-contract` 保證。驗證只需涵蓋匯出器會產生的關鍵字，自行實作，不新增依賴），包含必填欄位都在、型別正確、沒有未宣告的欄位。2xx 的狀態碼要在 `Status`／`Statuses` 內；錯誤回應以該狀態碼在契約中的 schema 驗證（見決策第 2 點的 `anyOf`），契約沒有列出的錯誤狀態碼以 `default` 的 `Problem` 驗證。
   - 這項核對只涵蓋測試實際打到的路由；沒有 HTTP 測試的路由只受靜態檢查保護，實作時列出這些路由作為補測清單。設定 `ONESHORT_CONTRACT_COVERAGE=<檔案>` 跑 `internal/app` 整合測試即可重新產生清單（7.2b 實作時清單為空）。
   - 重放前的權限檢查（`AuthorizeReplay`）自行綁定的參數不屬於 handler 的綁定，不列入核對。
   - 回應標頭：回應帶了 `X-Oneshort-Session`、`Idempotent-Replayed` 或 `Retry-After`，該狀態碼在契約中就必須宣告這個標頭，值也要符合宣告的 schema。handler 自行加上標頭卻沒填 `SessionChanged`，整合測試會失敗。其他標頭不核對。
   - `make contract` 寫入 `api/openapi.json`；`make check-contract` 在隔離目錄重新產生並比對，納入 `make check` 與 CI。改了路由、struct、事件或錯誤碼而沒有重新產生，CI 失敗。
5. **交付**：`api/openapi.json` 提交在本 repo，以 commit 作為版本；使用端自行取用指定版本。後端不發佈 npm 套件。
6. **資安測試**：ADR-DRAFT-13 第 5 點留待「產出規格後」執行的 Schemathesis 黑盒掃描，改以 `api/openapi.json` 為輸入，導入時機依 framework/12 另行排定。

## 考慮過的方案（含被拒理由）

| 方案 | 結論 |
|---|---|
| A. `httpx.Route` 宣告型別 + 自寫 reflect 匯出 OpenAPI（本決策） | 採納：路由與型別的對應有機器檢查；不新增依賴；一個檔案同時涵蓋 API、事件與錯誤碼；之後可直接餵給 Schemathesis |
| B. `tygo` 只匯出型別，路由對應由前端手寫 | 拒絕：`tygo` 依原始碼轉換已匯出的型別，現有 struct 全部未匯出且跨模組同名，要先大量改名；路由與型別的對應沒有機器檢查，寫錯只能靠執行時發現。另需新增工具依賴 |
| C. 以泛型 handler 包裝（`httpx.Handle[Req, Resp]`）讓型別寫在函式簽章 | 拒絕：要改寫全部 handler 的寫法與 `c.JSON`／`c.Status` 的回應方式，影響每個模組與既有 HTTP 測試，改動遠大於收益；現有 handler 中需要設定 cookie、標頭或多種狀態碼的情況也不易套進固定簽章 |
| D. 用 `go/ast` 從 handler 內容推斷 `Bind*` 與 `c.JSON` 的型別 | 拒絕：handler 會經 helper 間接呼叫（例如 `m.handleAdmission(...)`），推斷規則脆弱，推不出來時無法分辨是漏寫還是寫法不同 |

依安全性 > 維護性 > 效能比較：四者都不影響執行期的授權、驗證與限流；A 的匯出檔只含路由、型別與錯誤碼，不含機密；開發路由只標示、不改變它只在本機掛載的限制，webhook 路由不輸出。維護性上 A 只在路由表多填型別欄位，宣告與實際綁定、回應的一致性由測試期核對保證，不需推斷 handler 內容（方案 D 的問題）；B 把對應關係推給前端手寫；C、D 的改動或不確定性較大。匯出在建置與 CI 階段執行，對執行期效能沒有影響。

## 後果（好處／代價）

**好處**

- 前端拿到的路由、參數、回應、事件與錯誤碼都來自 Go 程式碼，CI 擋下漏產生的情況。
- `Routes()` 一眼就能看出每條路由的輸入與輸出，審查時更容易對照 design/07。
- 有了 OpenAPI 檔，可以接上 Schemathesis 等黑盒掃描。

**代價**

- 每條路由要多填型別欄位，既有約 120 條路由需要一次補齊。
- 宣告與實際行為的一致性只在測試打到的路由上核對；沒有 HTTP 測試的路由，宣告錯誤要靠 code review 或前端端對端測試發現。
- `httpx` 多一個只在測試開啟的核對路徑，`Bind*` 要能在測試時回報綁定的型別。
- 匯出器要維護 Go 型別到 JSON Schema 的對應規則；新增特殊 `json.Marshaler`／`json.Unmarshaler` 型別時要一併登記。
- design/07 的 API 全覽與 `api/openapi.json` 會同時存在：design/07 保留為設計索引，欄位細節以 `api/openapi.json`（即 Go 程式碼）為準。

## 驗證方式

- `make check` 通過，其中 `check-contract` 確認 `api/openapi.json` 與程式碼一致。
- 路由宣告測試：刪掉任一條路由的 `Response`，或 POST 路由的 `Request`，測試失敗。
- 執行期核對：
  - 把 `GET /parties` 的 `Query` 宣告拿掉，對應的 HTTP 整合測試失敗。
  - 把某條路由的 `Response` 換成多了必填欄位或少了欄位的型別，先執行 `make contract` 再跑整合測試，對應的測試失敗；沒有重新產生時改由 `check-contract` 失敗。
  - 中介層擋下的 401 與冪等重放的既有測試，開啟核對後仍通過；另補一個 `POST /parties/:partyId/password-checks` 帶不合法 `partyId`、在 `BindURI` 就回 400（沒有走到 `BindJSON`）的整合測試，開啟核對後仍通過。
- 標頭（OS-38）：把任一條換發 session 的路由的 `SessionChanged` 拿掉並重新產生契約，對應的整合測試失敗；所有寫入路由中只有依 IP 限流的 `POST /auth/quick-login`、`POST /guest-sessions` 不宣告 `Idempotency-Key`。
- 以 openapi-typescript 轉換 `api/openapi.json` 不出錯，產生的型別中 `PartyDetailResponse` 等名稱沒有衝突，`RealtimeEvent` 可依 `type` 縮小為單一事件。
- 抽查輸出：`RealtimeEvent` 含 `system.resync` 與 `subscription.revoked`；`ErrorCode` 含 `SYSTEM_SHUTTING_DOWN`；`chat.send` 的請求含 `client_msg_id`、`body`、`body_html`，ack 的 `data` 含 `message_id`、`created_at`；`POST /dev/sessions` 標 `x-oneshort-dev: true`；`internal/party/domain` 的 `Kind` 輸出為 `PartyKind`；`PUT /admin/announcements/primary` 有 200 與 201；`ErrorCode` 含 `IDENTITY_DISCORD_TAKEN`，且沒有 `POST /me/account-merges`；`PartyKind` 為 `enum`；WebSocket 協定 schema 以 `Realtime` 為前綴；`GET /parties` 的查詢參數名與 `form` tag 一致；建立隊伍請求中沒有 `binding:"required"` 的欄位不是必填。
- `go.mod` 沒有新增依賴。

## 相關文件

- [ADR-DRAFT-13](ADR-DRAFT-13-code-first-contract-export.md)
- [ADR-DRAFT-12](ADR-DRAFT-12-gin-handwritten-http.md)
- [ADR-DRAFT-06](ADR-DRAFT-06-contract-first-openapi.md)（problem+json 與錯誤碼規則）
- [framework/05 API 慣例](../framework/05-api-conventions.md)
- [framework/12 資安測試](../framework/12-security-testing.md)
- [design/07 API 全覽](../design/07-api-surface.md)
