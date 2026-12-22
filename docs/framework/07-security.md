---
description: 跨模組的授權、輸入驗證、限流、機密與資料保護規則
covers:
  - internal/platform/httpx/
  - internal/platform/principal/
  - internal/platform/apperr/
  - internal/platform/sanitize/
  - internal/platform/crypto/
---

# 框架 07 — 安全：授權、輸入、限流、機密

權衡順序：**安全性 > 維護性 > 效能**。

如何驗證本文件的規則（靜態掃描、濫用情境測試、動態掃描、AI 審查）見 [12 資安測試與合併前關卡](12-security-testing.md)。

## 1. 授權的三層

| 層 | 在哪裡 | 檢查什麼 |
|---|---|---|
| 1. 存取等級 | `httpx.Mount`，依每個路由的 `httpx.Route.Access`（文件中的 `x-access`） | 有沒有 session、是不是會員、是不是管理員 |
| 2. 資源授權 | app 交易內讀事實 → domain policy | 是不是隊長、公會幹部、資源擁有者、成員 |
| 3. 資料約束 | PostgreSQL 約束 | 排他、唯一、外鍵，作為最後防線 |

規則：
- 第 2 層一定在**寫入的同一個交易內**、讀取最新資料後判斷（不用快取、不用交易外的讀取結果）。
- 當已儲存的冪等回應包含受目前職務保護的資料，重放前也要向業務模組確認現在仍可讀取。配對草案、確認建隊、BOSS 設定，以及回傳隊伍詳情或席位的整隊編輯、修改設定、新增及修改席位路由使用 `httpx.Route.AuthorizeReplay`，依最新職務判斷。授權失敗或查詢失敗都不回傳舊內容，見 [ADR-DRAFT-24](../adr/ADR-DRAFT-24-idempotent-replay-authorization.md)。
- 公告、跑馬燈與問題回報管理路由在 `AccessAdmin` 之外還要重驗 session 和管理員身分。管理查詢在讀取內容的同一份快照使用 `identity.GetCurrentPrincipal`。寫入在交易內使用 `identity.LockSession`，重放前透過 `AuthorizeReplay` 使用 `identity.GetCurrentPrincipal`。即使快取尚未更新，也不能讓已撤權者取得停用內容、作者、聯絡方式或回報帳號。
- 前端按鈕的顯示與否不是授權。
- 「存在但你無權看」一律回 404（例如非成員查看公會隊伍），避免洩漏存在與否；業務規則附錄明確要求 403 的情況（例如密碼隊伍詳情）照附錄。
- 任何以路徑參數定位的子資源，都要同時用父資源 ID 篩選（`WHERE party_id = $1 AND id = $2`），不能只用子資源 ID。
- Policy 函式放在各模組的 `policy.go`（主套件命名 `can<動作>`；拆出 `domain/` 時放 `domain/policy.go`，匯出為 `Can<動作>`，見 [13 §2](13-conventions.md#2-檔案與型別放置)），必須有表格驅動測試涵蓋每種角色（匿名、訪客、會員、隊長、幹部、管理員）。

## 2. Principal

```go
type Kind string // "", "GUEST", "MEMBER"
type Principal struct {
    AccountID   uuid.UUID // 匿名時為零值
    Kind        Kind
    CharacterID uuid.UUID // 目前角色；會員可能為零值（例如剛用 Discord 註冊）
    IsAdmin     bool
    SessionID   uuid.UUID
}
func From(ctx context.Context) Principal
```

- 只有 session 中介層可以把 Principal 放進 context。
- 用例與查詢不得信任客戶端傳來的 account ID 或 character ID 作為身分。客戶端指定操作者角色時，必須透過 `identity` 的公開方法 `GetCharacterForAction`（或寫入用例中的 `LockCharacterForAction`）驗證屬於 Principal 的帳號且未刪除。
- 開啟私訊時，`character_id` 指向對方。操作者採用工作階段的目前角色。交易內以 `FindDirectPeer` 解析對方帳號，依序鎖定雙方帳號並重驗工作階段，再查一次對方角色的歸屬和資格。拒絕同帳號、已失效或歸屬改變的對象。

## 3. 輸入處理

| 項目 | 規則 |
|---|---|
| 格式驗證 | OpenAPI 請求驗證（型別、必填、enum、長度、範圍）在中介層完成 |
| 業務驗證 | domain 建立／變更方法內 |
| 長度 | 以 **Unicode 字元數**（rune）計算，在任何轉換之前檢查 |
| 純文字 | 依欄位規格處理前後空白（聊天本文保留原文，去除前後空白後計算字數）；**不做 HTML 跳脫**；前端以文字渲染 |
| 富文字（`_html` 欄位） | `platform/sanitize` 的 bluemonday 白名單清洗後儲存；清洗後沒有可見文字視為空值 |
| JSON 內容（攻略模板、widget 狀態） | domain 驗證結構、大小上限、ID 唯一、保留 ID |
| 上傳 | 角色及公會以 `icon_base64` 上傳，僅接受標準 Base64 的 PNG、JPEG、GIF 或 WebP。檢查解碼後檔案容量（512 KiB）、實際格式、長寬（各 4096 像素以內），詳見 [§6.1](#61-本機圖示上傳) |
| Body 大小 | 1 MB |
| SQL | 只用 sqlc 參數化查詢；禁止字串拼接 |

## 4. Session 與 cookie

- Token 由 `crypto/rand` 產生 32 bytes；資料庫只存 SHA-256；比對用常數時間比較。
- Cookie 使用 `HttpOnly`、`Secure`、`Path=/`、`SameSite=Lax`。
- 本人觸發的身分變更（登入、訪客升級）一律換發新 token，防止 session fixation。訪客原地升級前先撤銷該帳號全部舊 session，避免其他訪客憑證沿用會員權限。
- 快速登入先區分註冊與登入。註冊撞號一律在比對原帳號的 PIN 前拒絕，不能消耗 PIN 驗證額度、結束訪客或換發會員 session。HTTP 路由限流仍適用。舊版完整角色資料視為註冊，詳見 [身分與登入 §4.2](../design/02-identity-and-session.md)。
- 他人觸發的變更不換 token：封禁 → 撤銷該帳號所有 session；管理員權限變更 → 廣播 `account.sessions_invalidated` 讓各實例清快取（見 [design/02 §3](../design/02-identity-and-session.md#3-session)）。
- Discord OAuth：state 與 PKCE verifier 放短效（5 分鐘）HttpOnly cookie；callback 驗證後立即清除。
- 訪客以 Discord 登入時，簽章 cookie 額外綁定原訪客 session。未綁定的 Discord 另發 5 分鐘、限確認路徑的 HttpOnly 授權 cookie，資料庫只存雜湊。由原訪客帶同次授權編號完成確認，細節見 [ADR-DRAFT-44](../adr/ADR-DRAFT-44-discord-upgrade-confirmation.md)。

## 5. CSRF 與 CORS

- 除下列例外，一般路由的非安全方法（POST／PUT／PATCH／DELETE）必須帶白名單內的 `Origin`，否則 403 `ACCESS_ORIGIN_REJECTED`；沒帶 `Origin` 也一樣拒絕（`httpx.CORS`，在 session 解析之前執行，被拒絕的請求不會查資料庫）。
- `httpx.MountWithCORS` 只允許已註冊 `VerifyWebhook` 的 `POST /webhooks/telegram` 省略 `Origin`。若有此標頭必須唯一且在白名單內。停用時回 404。啟用時先驗證唯一的 `X-Telegram-Bot-Api-Secret-Token`，以 SHA-256 摘要做常數時間比對。缺漏、重複或錯誤回 401。忽略 cookie 與 `Idempotency-Key`，只接受指定本人私訊並在交易內重驗系統作者，見 [design/06 §3.1](../design/06-supporting-modules.md#31-telegram-機器人)。
- WebSocket 握手同樣檢查 Origin。
- WebSocket 的 session 解析使用與 HTTP 共用的 `principal.SessionParser` 無效 cookie 防洪；同來源每分鐘 20 次無效解析後，在查詢前回 429。確認無效的 token 以 SHA-256 記在 parser 的有界快取（最多 10,000 筆、10 分鐘），期間內同一個 token 再出現直接當成匿名，不查詢也不再計入額度；不同的無效 token 仍逐一計數。同一執行個體以 token 雜湊合併進行中的解析，最多登記 10,000 筆。等待者仍要通過來源 IP 檢查，也可單獨取消等待。發起者取消導致解析失敗時，其他請求可重新查詢。登記表滿時，新 token 仍照常檢查及解析，確認無效時只記一次。升級前另外以來源 IP 套用獨立的 `ws_connect` 請求限流（不與 HTTP `query` 共用額度），同時連線數不能代替請求速率限制。
- CORS 只允許設定中的 origin，`Allow-Credentials: true`。

## 5.1 安全標頭與富文字渲染

`platform/httpx` 對**每個** API 回應加上：

| 標頭 | 值 |
|---|---|
| `Content-Security-Policy` | `default-src 'none'; frame-ancestors 'none'`（API 只回 JSON，不需要載入任何資源） |
| `X-Content-Type-Options` | `nosniff` |
| `Referrer-Policy` | `no-referrer` |
| `Strict-Transport-Security` | `max-age=31536000`（只在 `demo`、`production`） |
| `Cross-Origin-Resource-Policy` | `same-site` |

回應內容的契約：只有 `_html` 結尾的欄位（公會描述、公會公告、公會聊天、攻略模板內文）是經白名單清洗的 HTML；系統公告是 Markdown 原文；其他欄位都是不做 HTML 跳脫的純文字（空白處理見 §3），使用端必須以純文字呈現；其餘渲染細節不在本文件範圍。

## 6. 限流（`platform/ratelimit`）

- 演算法：GCRA，Redis Lua 實作；Redis 錯誤時退回單機記憶體限流（每實例各自計算），並記指標。
- 全域 Origin 檢查與路由比對完成後，Telegram webhook 先驗證密鑰並解析更新，不是管理員本人私訊的更新直接回 200 忽略，其餘以 IP 套用 `write`，不解析 session。一般公開且依 IP 限流的路由先限流，再進入 session 解析防洪、解析 session 與檢查存取等級。其餘 API 路由先完成 session 解析防洪、解析及存取等級檢查，再依身分限流。`/ws` 握手先以 IP 套用 `ws_connect`。格式不合的 cookie 與不存在的路徑不查資料庫（design/02 §3）。
- Key：有 session 用 `account_id`，沒有用 client IP。**例外**：數值欄寫「（IP）」的類別（`public_query`、`login`、`guest_create`、`bug_report`）一律以 client IP 為 key，不論有沒有 session（訪客帳號很便宜，不能讓每個訪客各有一份額度）。
- Client IP：環境設定 `HTTP.TrustedProxyHops`（前面有幾層會附加 `X-Forwarded-For` 的代理）大於 0 時，取 `X-Forwarded-For` 右數第 N 個位址；為 0 時用 TCP 連線位址。IPv6 一律以 /64 前綴當 key。各環境的設定值見 [10 §5.1](10-deployment-environments.md#51-來源-ip)。

數值是 `platform/ratelimit` 內的程式常數（不做成環境變數，見 [09 §1](09-operations.md#1-設定internalplatformconfig)）；本表是唯一定義，其他文件只引用類別名稱。

| 類別 | 數值 | 適用 |
|---|---|---|
| `query` | 每分鐘 100 | GET |
| `public_query` | 每分鐘 100（IP） | `GET /auth/quick-login/status`、`GET /auth/discord/authorize`（訪客帳號很便宜，依帳號計算會被放大） |
| `write` | 每分鐘 20 | 一般寫入 |
| `login` | 每分鐘 5（IP） | 快速登入、Discord callback、訪客確認 Discord 升級 |
| `guest_create` | 每小時 20、每 10 秒 1（IP） | `POST /guest-sessions` |
| `bug_report` | 每分鐘 3（IP） | `POST /bug-reports`。重送仍計入，有 session 才使用冪等鍵（[ADR-DRAFT-28](../adr/ADR-DRAFT-28-public-session-idempotency.md)） |
| `party_password`、`party_password_ip` | 只計密碼錯誤：同帳號對同一隊每 10 分鐘 5 次（`party_password`，subject 是 `帳號:隊伍`）；同一 IP 每小時 30 次、不分隊伍（`party_password_ip`）。交易前以 `Limiter.Reserve` 預留兩層額度，僅 `PARTY_PASSWORD_INCORRECT` 保留扣次，其餘結果在交易與重試結束後用 `Reservation.Refund` 退回原儲存層，不是路由層宣告的類別，由 party 用例呼叫（限流會呼叫 Redis，放在交易之外） | 所有會比對隊伍密碼的操作：`password-checks`、申請、直接加入與公開隊伍進房（[design/03 §9](../design/03-party.md#9-密碼)） |
| `guild_password`、`guild_password_ip` | 同帳號對同一公會每 10 分鐘 5 次，同一 IP 跨公會每小時 30 次。與隊伍分開計算，交易外預留兩層額度，僅在密碼錯誤時扣次。任一層不足則退還已預留的額度。每層退回原本的 Redis 或單機計數。Redis 當下無法退還時記錄警告，額度隨時間回補 | 密碼入會 `POST /guilds/{guildId}/join-requests` |
| `chat_lobby` | 每 5 秒 1（帳號） | 大廳（WebSocket `chat.send`，由 gateway 套用） |
| `chat_party`／`chat_guild` | 每秒 1，可突發 5（帳號） | 隊伍與私訊共用 `chat_party`，公會聊天使用 `chat_guild` |
| `ws_connect` | 每分鐘 120（IP） | `GET /ws` 握手升級前限流（不與 `query` 共用） |
| `ws_subscribe` | 每秒 10，可突發 30（帳號） | 已登入者以 WebSocket `subscribe` 訂閱私密房間，gateway 在呼叫房間授權（會查資料庫）前扣額度；公開房間與匿名不限流 |
| `media_image` | 每分鐘 300（IP） | `GET /characters/{characterId}/avatar`、`GET /guilds/{guildId}/icon`，公開讀取已儲存的圖示 |
| `icon_upload` | 每分鐘 10（IP） | 角色與公會共用上傳額度，省略圖示或清除時不扣 |
| `ws_anonymous` | 同一 IP 同時 50 條連線 | 沒有 session 的 WebSocket 連線（gateway 在 upgrade 前檢查；這是同時連線數，不是速率） |

- PIN 錯誤節流獨立於 HTTP 限流類別表之外，由 `internal/identity` 以 Redis Lua + TTL（出錯時退回單機記憶體）實作，依來源 IP 與全站失敗次數節流、不鎖本人，規則見 [design/02 §4.2](../design/02-identity-and-session.md#pin-錯誤節流刻意變更-c482026-12-02-tian-確認) 與 [ADR-DRAFT-15](../adr/ADR-DRAFT-15-redis-pin-throttling.md)。
- 一般門檻觸發鎖定時，同步寫入 `:normal_lock` 短效紀錄，值須與該層的完整鎖定狀態相符。退額時若紀錄缺少或不符，依較嚴格的警戒門檻判定，避免混用舊版本或紀錄被淘汰時提早解除鎖定。單機模式直接保存鎖定時的門檻。
- 類別由路由在程式碼宣告（`httpx.Route.RateLimit`，值是 `ratelimit.Class`）。沒有宣告的 GET、HEAD 用 `query`，其他方法用 `write`。`httpx.Mount` 遇到不在表中的類別時啟動失敗。
- 超過限制回 429 `REQUEST_RATE_LIMITED` 並附 `Retry-After`（秒，無條件進位）。冪等處理與 handler 都在這些檢查之後。公開且依 IP 限流的寫入只有明確啟用 `IdempotentWithSession` 且有 session 時才處理冪等鍵。
- 實作（2026-12-03，roadmap 1.1）：Redis Lua 腳本一次判斷一個類別的所有規則，全部通過才扣額度（被擋的請求不消耗額度）；key 是 `rl:{<類別>:<對象>}:<規則序號>`，額度回滿時自動過期。時間來自注入的 clock，不用 Redis 的 `TIME`。Redis 出錯後 5 秒內直接用記憶體計算，不再等 Redis 逾時；切換與恢復各寫一次 log。`party_password` 與 `guild_password` 透過 `Reservation.Refund` 退還額度（GCRA 的 tat 往回推一個間隔，推回後不晚於現在就刪除紀錄，所以退還不會讓額度超過上限）。退還不受請求取消影響，Redis 仍有逾時限制，失敗時記錄警告。`chat_*`、`ws_anonymous` 隨各自的階段加入。

## 6.1 本機圖示上傳

角色與公會由 `internal/platform/iconfile` 驗證上傳圖檔。伺服器不接受外部圖檔網址，也不會代為連線讀取。見 [ADR-DRAFT-41](../adr/ADR-DRAFT-41-uploaded-icons.md)。

- `icon_base64` 僅接受標準 Base64 原始檔。交易前檢查容量（512 KiB）、格式（PNG、JPEG、GIF、WebP）及長寬（各至多 4096 像素）。超過 699,052 個編碼字元時直接拒絕。每個程序同時只解碼一張，最多另有四個請求等候。額滿時回 429 `REQUEST_RATE_LIMITED` 與 `Retry-After: 1`。等候中的請求若取消會釋放位置。
- 交易內重驗角色或公會編輯資格。圖檔與主資料同時提交或回滾。
- 圖示公開。前端應在上傳前告知使用者，避免上傳包含個資的檔案。回應依檔案內容設定 `Content-Type`，加 `X-Content-Type-Options: nosniff` 並移除 `Set-Cookie`。

## 7. 機密與加密

| 機密 | 來源 | 用途 |
|---|---|---|
| `PIN_PEPPER` | 環境變數／secret manager | PIN HMAC-SHA256 + bcrypt 的伺服器端 pepper |
| `PARTY_PASSWORD_KEYS` | 同上，`<keyId>:<base64>` 逗號分隔，第一把用於加密 | 隊伍密碼 AES-GCM；支援輪替 |
| `DISCORD_CLIENT_SECRET` | 同上 | OAuth |
| `TELEGRAM_BOT_TOKEN`、`TELEGRAM_WEBHOOK_SECRET` | 同上 | Telegram 傳送及收件驗證。禁止記錄含 token 的 URL、回覆或原始 HTTP 錯誤 |
| `METRICS_BEARER_TOKEN` | 同上 | `/metrics`（Demo 的 Grafana Cloud 代管抓取、正式的 Alloy 使用） |
| `OTEL_EXPORTER_OTLP_ENDPOINT`、`OTEL_EXPORTER_OTLP_HEADERS` | 同上 | OTLP 基底網址與單一驗證標頭。伺服器成對驗證，錯誤與設定日誌不含原值 |

- 機密由 `config` 從環境變數讀取。本機 TLS 私鑰只透過 `ONESHORT_LOCAL_TLS_KEY_FILE` 指定 repo 外的檔案路徑，限制檔案存取權限。不得將機密寫進程式碼、測試 fixture、日誌、錯誤訊息或事件 payload。
- `config` 的 `String()`／日誌輸出必須遮蔽機密欄位。

## 8. 日誌與個資

- 不記錄 cookie、token、PIN、玩家代碼、升級授權、隊伍及公會密碼、Discord token、聯絡方式。
- PostgreSQL 的唯一鍵錯誤可能在 `DETAIL` 直接記錄衝突鍵值。玩家代碼的申領須依 [交易與鎖](04-data-and-transactions.md#51-全域順序) 先序列化相同代碼的寫入，再重查占用。
- 記錄 account ID 可以；記錄 IP 只在安全相關事件（登入失敗、限流、封禁）。
- 外送 OTLP 使用 [監控欄位清單](11-observability.md#2-統一標籤所有訊號都必須帶)。只保留請求識別碼、路由樣板、狀態和耗時等診斷欄位。禁止帶入帳號、IP、網址原文、標頭、本文、SQL、參數、錯誤原文及堆疊。匯出失敗只記錄訊號類別。
- 錯誤回應不含內部錯誤字串、SQL、Redis key。

## 9. 開發用端點

- `POST /dev/sessions` 只在 `APP_ENV=local` 時註冊；`APP_ENV` 不是 `local` 時不註冊任何開發端點。
- `/debug/pprof` 預設不註冊；需要時以獨立 port 且只綁 localhost。
