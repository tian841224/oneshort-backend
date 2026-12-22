# 框架 14 — 參照索引

先查實際範例，再依 [framework/03](03-module-anatomy.md) 判斷職責。審查步驟見 [module-boundaries](../../.claude/skills/module-boundaries/SKILL.md)。

## Phase 0 建立的參照

> platform、testkit 與組裝根的參照由 0.1–0.3 建立；標「0.4」的 catalog 參照已依 [ADR-DRAFT-14](../adr/ADR-DRAFT-14-flat-go-modules.md) 改為扁平套件結構。

| 要做的事 | 參照檔案 | 備註 |
|---|---|---|
| 合併前追蹤審查意見 | [ai-pr.yml](../../.github/workflows/ai-pr.yml)、[ADR-DRAFT-22](../adr/ADR-DRAFT-22-shared-ai-pr-workflow.md) | 依 PR 與問題編號去重，部分失敗後可補開 |
| 模組入口、對外契約與跨模組查詢（0.4） | `internal/catalog/catalog.go` | 主套件匯出方法與型別；跨模組查詢用 `Find…` 回傳 `(值, found, err)` |
| 領域值型別、驗證、Parse 函式（0.4） | `internal/catalog/catalog.go`、`seed.go` | catalog 是唯讀資料，所以欄位匯出；**有不變量的聚合要用不匯出欄位**（見下方「待補」） |
| 錯誤宣告（0.4；platform 的範例是 `internal/platform/apperr/codes.go`） | `internal/catalog/errors.go` | 各套件依責任宣告，模組內不可重碼 |
| 路由的請求與回應型別宣告（7.2a） | `internal/moderation/http.go` 的 `Routes()`（含 `Statuses`）、`internal/identity/http.go`（含 `Errors`）、[ADR-DRAFT-35](../adr/ADR-DRAFT-35-contract-export.md) | 填型別零值；POST、PUT、PATCH 必填 `Request`（不讀 body 填 `httpx.NoBody{}`）、回 204 填 `httpx.NoContent{}`；改完執行 `make contract` |
| 契約列舉與 `contract` tag（7.2c） | `internal/party/http_response.go`、`internal/party/http_contract_test.go`、`internal/app/contract_nonnull_integration_test.go`、`internal/moderation/http.go`、`scripts/contractexport/enums.go` | 列舉欄位用具名型別；拒絕 null 的 `opt.Optional` 加 `contract:"nonnull"`，字串格式加 `contract:"pattern=…"`，長度、數值範圍與數量限制加 `contract:"minLength=…,maxLength=…"` 等並以 `doc` tag 說明計算方式（OS-39，範例見 `internal/party/http.go` 的 `slotRequest` 與各模組 `http_contract_test.go`），並測試與領域規則一致；事件 payload 的列舉在 `enums.go` 登記 |
| 契約執行期核對（7.2b） | `internal/platform/httpx/contract.go`、`internal/testkit/contract.go`、`internal/app/app_integration_test.go` 的 `buildTestContainer` | handler 一律用 `httpx.Bind*` 綁定宣告的型別；整合測試組裝經 `app.Platform.Contract` 開啟核對，回應以 `api/openapi.json` 驗證 |
| sqlc 讀取與寫入查詢（0.4） | `db/queries/catalog/read.sql`、`seed.sql` | 可選篩選用 `sqlc.narg`；批次寫入每欄一個 `unnest()`，`ON CONFLICT … DO UPDATE … WHERE … IS DISTINCT FROM` 讓沒變的列不算進筆數 |
| 寫入用例（一個交易、callback 可重跑）（0.4） | `internal/catalog/seed.go` | 先驗證再開交易；結果在 callback 最後一步才賦值；JSON 檔讀取與解析在資料來源端 `db/catalog/seed.go`，模組只接收 `catalog.Seed` |
| HTTP handler、`Routes()`（0.4） | `internal/catalog/http.go` | Gin handler 回傳 error；列表外層用泛型 `list[T]`（`{items, next_cursor}`）；`binding` 只驗傳輸格式、列舉在 handler 邊界呼叫領域 `Parse*` 轉型後傳入模組方法 |
| migration（schema、具名約束、CHECK、Down） | `db/migrations/20261202120000_platform_baseline.sql`；公開 view：`db/migrations/20261203170000_catalog.sql`；外鍵、部分唯一索引、跨 schema 外鍵：`db/migrations/20261204030000_identity.sql`（1.2） | |
| schema 約束的整合測試（1.2） | `db/migrations/identity_integration_test.go` | 每個情境一個 rollback 的交易，以約束名比對擋下的原因 |
| platform 元件的 sqlc 查詢（`ON CONFLICT … DO UPDATE … WHERE`） | `db/queries/platform/job_runs.sql` | 產生到 `internal/platform/scheduler/sqlcgen` |
| 排程工作的定義與測試 | `internal/platform/scheduler/scheduler_test.go`、`scheduler_integration_test.go` | 真正的業務工作從 Phase 1 開始放在 `internal/<模組>/jobs.go` |
| 單元測試（表格驅動、錯誤碼比對） | `internal/platform/config/config_test.go`、`internal/platform/httpx/clientip_test.go`；領域規則：`internal/catalog/catalog_test.go` | 純函式與驗證測試，不需資料庫 |
| 整合測試（真資料庫、用例層）（0.4） | `internal/catalog/catalog_integration_test.go` | `testkit.NewDB(t)` 建立獨立資料庫。手動開啟的測試交易用 `testkit.Rollback(tx)` 清理，回滾有獨立的五秒期限 |
| 公會與隊伍的測試會員 | `internal/app/party_integration_test.go` | `member` 直接寫入獨立會員，再用身分模組的 `CreateDevSession` 免 PIN 登入，`quickLoginMember` 透過 HTTP 註冊有 PIN 的新會員，`loginExistingMember` 登入既有會員或示範帳號。參照 `TestMemberFixture_IndependentMembersWithoutQuickLogin` |
| 寫入用例（八步驟、交易外準備 ID 與 token、約束違反轉成業務錯誤）（1.3） | `internal/identity/guest.go` | 沒有既有資料要上鎖時第 1–3 步省略；外鍵違反轉成欄位錯誤；不發事件時省略第 7 步 |
| `policy.go` 與角色表格測試（1.3） | `internal/identity/policy.go`、`domain_test.go` 的 `TestCanCreateGuest` | 匿名、訪客、會員、管理員 |
| 輸入值的業務規則（純函式、欄位錯誤）（1.3） | `internal/identity/domain.go` | 長度以原始輸入計、trim 後保存 |
| 用例整合測試（成功、資格失敗、驗證失敗、失敗不留資料、並發互不影響）（1.3） | `internal/identity/guest_integration_test.go` | `testkit.RunConcurrently` |
| HTTP 寫入端點測試（cookie 屬性、回應標頭、IP 限流）（1.3） | `internal/app/identity_integration_test.go` | 每次請求用不同 `X-Forwarded-For` |
| token 與 PIN 雜湊（1.3、1.5） | `internal/platform/crypto/token.go`、`pin.go` | token 資料庫只存 SHA-256；PIN 先以 HMAC-SHA256(pepper, pin) 轉固定長度再做 bcrypt |
| 讀 `Container.APIRoutes()` 自動涵蓋所有路由的資安測試 | `internal/app/app_integration_test.go` 的 `TestUnsafeMethodsRequireOrigin` | 路徑參數以正規表示式換成 UUID；新增路由不用改測試 |
| HTTP 端到端測試（完整組裝） | `internal/app/app_integration_test.go`；模組 API 的範例：`internal/app/catalog_integration_test.go` | 驗證狀態碼、header、回應 JSON、錯誤碼 |
| 交易行為的測試 | `internal/platform/db/tx_integration_test.go` | |
| Gin 中介層、路由存取等級、請求綁定的測試 | `internal/platform/httpx/httpx_test.go` | |
| 設定（環境變數 + 環境設定表、遮蔽機密、依子指令載入） | `internal/platform/config/config.go`、`environments.go` | 只操作資料庫的子指令用 `LoadDB`（`DBConfig`），示範資料用 `LoadSeed`（`SeedConfig`），服務用 `Load`（`Config`） |
| 本機 HTTPS／WSS | `internal/platform/config/config.go`、`internal/app/run.go`、`internal/app/run_test.go` | 伺服器啟動時載入憑證，讓前端來源、Discord 回呼與監聽協定一致。以測試憑證驗證連線並確認 HTTPS 拒絕明文請求 |
| 唯讀查詢（直接 sqlcgen 轉回應、LEFT JOIN 可為 NULL 的欄位、session 失效時回平台錯誤）（1.4、1.5） | `internal/identity/query.go`、`db/queries/identity/me.sql`、`quick_login.sql` | 不經快取，從資料庫即時讀取 |
| 每實例記憶體快取（LRU + TTL、雙索引）與單元測試（1.4） | `internal/identity/session_cache.go`、`session_cache_test.go` | 只放可在 TTL 內容忍過期的資料；正確性仍以資料庫為準 |
| 先上鎖聚合根再改子資料、commit 後才做 Redis 廣播（1.4） | `internal/identity/session.go` 的 `Logout` | 交易內只寫資料庫；廣播失敗只記 log；`:execrows` 判斷這次是否真的撤銷 |
| 合併同一個 session 的並行解析 | `internal/platform/principal/session_parser.go`、`session_parser_test.go` | 依 token 雜湊共用進行中的查詢，來源 IP 各自檢查。用 `testing/synctest` 驗證並行及取消等待 |
| 寫入用例的上鎖與重讀、錯誤結果仍須 commit 的交易控制（1.5） | `internal/identity/quick_login.go` | 交易外檢查 PIN 節流與驗證 PIN；交易內鎖帳號與角色、重讀驗證；封禁命中時撤銷全部 session 並於 commit 後回業務錯誤 |
| Redis Lua 節流與單機記憶體退回（1.5） | `internal/identity/throttle.go`、`throttle_integration_test.go` | 以注入的 clock 與 PX TTL 自動過期；Redis 連不上時退回單機記憶體，不阻擋服務 |
| 並發測試（唯一約束擋下競爭）（1.5） | `internal/identity/quick_login_integration_test.go` 的 `TestQuickLogin_ConcurrentCodeRegistrationAndGuestUpgrade` | `testkit.RunConcurrently` |
| 條件式 `UPDATE … FROM … RETURNING`（節流寫入，沒更新時查不到列）（1.4） | `db/queries/identity/session.sql` 的 `ExtendSession` | |
| platform 介面的手寫 fake 與中介層測試（1.4） | `internal/platform/httpx/session_test.go` 的 `fakeResolver` | |
| `rt:control` 發布與訂閱、Redis 連不上時能結束（1.4、1.6、2.1） | `internal/platform/realtime/control.go`、`control_integration_test.go` | 支援 `session.revoked`、`account.sessions_invalidated` 與 `system.resync` |
| PATCH 三態部分更新與 `opt.Optional` 驗證（1.6） | `internal/identity/http_characters.go`、`character.go`、`domain.go` | 區分省略／`null`／新值；切換主角色先清舊再設新 |
| 多實例行為的整合測試（同一資料庫上建兩個模組、真的 Redis 廣播）（1.4） | `internal/identity/session_integration_test.go` 的 `TestSessionRevoked_*` | 外部服務（廣播）用手寫 fake `recordingBroadcaster`，只有驗證廣播本身時用真的 Redis |
| HTTP 測試推進假時鐘（從 `Container.Clock` 取回 `*testkit.Clock`）、帶 cookie 的請求（1.4） | `internal/app/identity_integration_test.go` 的 `identityServer` | |
| Redis 整合測試（真的 Redis、key 帶隨機值、兩個實例並發）（1.1） | `internal/platform/ratelimit/ratelimit_integration_test.go` | `testkit.NewRedis(t)`；Redis 掛掉的情境用連不上的位址，不用 mock |
| 路由宣告限流類別（1.1） | `internal/platform/httpx/ratelimit_test.go` 的 `limitedServer` | `httpx.Route.RateLimit`；沒宣告時 GET 用 `query`、其他用 `write` |
| 外部服務轉接與 `fake.go`（1.7） | `internal/identity/discord/client.go`、`fake.go`、`client_test.go` | 由消費端（`internal/identity/identity.go`）定義最小介面 `DiscordClient`；`HTTPClient` 以 `httptest.Server` 測試，業務整合與 HTTP 測試注入 `discord.Fake` |
| OAuth 簽章 state cookie 與防重放（1.7） | `internal/identity/oauth_state.go`、`http_discord.go` | HMAC-SHA256 簽章綁定 PKCE verifier、`intent` 與發起帳號 ID；Redis `SetNX` 搭配單機記憶體防止重放 |
| 模組排程清理工作與 `FOR UPDATE SKIP LOCKED` 分批（1.8） | `internal/identity/jobs.go`、`cleanup.go`、`db/queries/identity/cleanup.sql` | 游標分批掃描、每筆或每批獨立交易、`SKIP LOCKED` 略過鎖定列、部分失敗回傳 `scheduler.Partial`；組裝根 `Container.Jobs()` 註冊 |
| 歷史資料保留清理（C174） | `internal/party/retention.go`、`internal/guild/retention.go`、`internal/identity/ban_retention.go`、`internal/platform/scheduler/retention.go`、`db/queries/party/retention.sql`、`internal/app/history_retention_integration_test.go` | 每日 cron、一批一個交易、`FOR UPDATE SKIP LOCKED` 並在刪除語句重驗條件、批次失敗回 `scheduler.Partial`；跨模組刪除在同一交易呼叫對方公開方法（`guild.RemoveMatchRunPartyLinks`）；`scheduler.RetentionJobs` 由組裝根註冊 |
| 遊戲時區、配對週期與 336 時段（1.8、5.4） | `internal/kernel/gamecalendar/gamecalendar.go` | 提供固定 `Asia/Taipei` 的 `Location`、`NextCycle` 嚴格下週一計算與 `EncodeBitString`／`DecodeBitString` |
| 僅本機掛載的開發端點（1.9） | `internal/identity/dev.go`、`http_dev.go` | `APP_ENV=local` 才於 `APIRoutes()` 附加 `DevRoutes()`，模組內另有 `AllowDevSessions` 旗標防護 |
| 示範資料冪等寫入（1.9、3.9、5.6、6.1） | `internal/identity/seed.go`、`db/queries/identity/seed.sql`、`internal/guild/seed.go`、`internal/party/seed.go`、`db/queries/party/seed.sql`、`internal/moderation/seed.go` | `LoadSeed` 限 `local` 與 `demo`。`Seeder` 在同一交易鎖定帳號與角色，依序建立公會、補缺少的隊伍並首次建立歡迎公告。訪客僅首次建立 24 小時有效的 session |
| 示範資料重跑及回滾（3.9、5.6、6.1） | `internal/app/seed_integration_test.go`、`db/migrations/demo_parties_integration_test.go` | 從 CLI 驗證並行只建一組、重跑保留公會與成員異動及公告編輯、停用與刪除結果，關團後只補缺少的種類。建隊或公告事件失敗時整筆回滾 |
| 交易型 outbox 寫入、常駐派送者與保留清除（2.1） | `internal/platform/outbox/writer.go`、`dispatcher.go`、`jobs.go`、`db/queries/platform/outbox.sql` | 交易內寫入並 `pg_notify`；leader 無鎖批次讀取、交易外 Redis pipeline 發布、超過 2 分鐘一般事件改送 `system.resync`（`subscription.revoked` 例外）；`scheduler.Job.Continuous` 常駐重啟與每日 04:15 保留清除 |
| WebSocket gateway、直接發布與撤銷快速通道（2.2） | `internal/platform/realtime/gateway.go`、`gateway_http.go`、`connection.go`、`client_protocol.go`、`subscriptions.go`、`resync.go`、`publisher.go`、`internal/platform/db/tx.go` | 握手、連線讀寫、房間訂閱及恢復工作按責任分檔；房間與身分版本阻止過時事件或查詢結果生效；單一可取消 resync 工作不阻塞事件接收，關機等待工作結束；撤銷快速通道沿用 `db.AfterCommit` |
| HTTP／WebSocket 共用解析防洪與撤銷競態測試 | `internal/platform/principal/session_parser.go`、`internal/platform/realtime/gateway_security_test.go`、`conn_limit_integration_test.go` | 心跳重驗 session 與更新 Principal、私密訂閱版本、解析前 IP 限流、無效 cookie 共用防護，以及真 Redis 租約恢復／超限 4429 |
| 即時事件契約與反射驗證（2.3） | `internal/events/events.go`、`events_test.go` | `events.All` 集中登記事件類型與 struct，測試檢查事件名與 `snake_case` JSON tag |
| 交易內寫入業務即時事件（2.3） | `internal/identity/events.go` | 在寫入交易內呼叫 `outbox.Enqueue` 送出 `character.updated` 到 `account:{id}` |
| Redis ZSET 在線追蹤、降級查詢與去重廣播（2.3） | `internal/stats/stats.go`、`http.go`、`jobs.go`、`stats_integration_test.go` | 實作 `realtime.PresenceTracker`、`GET /stats/online` 異常降級回 `0` 與每 10 秒去重廣播 `system.online_count` |
| keyset 分頁解析與結果組裝（2.4） | `internal/platform/page/page.go`、`page_test.go` | `NewRequest` 驗 `limit`（1–100）與 `cursor`（含 `Validator` 與防多餘內容），`Build` 裁切並將 `nil` 正規化為空陣列 |
| 個人通知扁平模組（2.4） | `internal/messaging/notification.go`、`query.go`、`http.go`、`cleanup.go`、`jobs.go`、`db/queries/messaging/notifications.sql` | 跨模組 `Notify` 寫入通知與 `outbox`、`LEFT JOIN character_profiles_v` 讀時取角色、keyset 分頁、每小時 7 天保留清除 |
| 大廳聊天（2.5） | `internal/messaging/chat.go`、`chat_ws.go`、`db/queries/messaging/chat.sql`、`internal/app/lobby_chat_integration_test.go` | 交易內重驗 session 與目前角色、全域客戶端識別碼去重並核對角色／房間／原文、提交後直接發布，公開歷史讀時 JOIN 並限最新 100 則與 24 小時 |
| 通知異動與無目前角色的會員授權 | `internal/identity/session.go` 的 `LockSession`、`internal/messaging/notification.go`、`notification_integration_test.go` | 沿用呼叫端交易鎖帳號、重驗 session，以最新 Principal 經 policy 授權；撤銷、過期及帳號不符時資料維持不變 |
| 訪客身分結束與登入回滾（3.9） | `internal/identity/guest_lifecycle.go`、`internal/app/guest_lifecycle_integration_test.go` | 快速登入與 Discord 登入既有會員共用 `endGuest`。驗證中途失敗、提交失敗與重試，確認原訪客 session、通知與聊天歸屬 |
| 過期訪客補處理與清除（3.9） | `db/queries/identity/cleanup.sql`、`internal/messaging/guest.go`、`internal/app/guest_lifecycle_integration_test.go`、`party_close_timing_integration_test.go` | 取消已過期訪客遺留的待審申請，清除前重驗訊息與關團名單的保留期限 |
| 聊天去重約束遷移與資料保留 | `db/migrations/20261207141529_global_chat_client_id.sql`、`messaging_integration_test.go` 的 `TestChatClientIDMigration` | 往返保留訊息；既有重複鍵使升版回滾並保留原約束 |
| 多入口登入的共用收尾 | `internal/identity/login.go`、`guest_lifecycle.go`、`quick_login.go`、`discord_login.go` | 共用會員 session 期限與連線資訊處理。登入既有會員時以 `guest_ended` 回報訪客離隊與取消申請結果，註冊新會員則原地升級 |
| 訪客確認 Discord 升級 | `internal/identity/discord_login.go`、`discord_upgrade.go`、`login.go`、`internal/app/discord_upgrade_integration_test.go` | 分開辨認與確認，綁定授權、原訪客 session 與分頁。測試同時確認、跨分頁、封禁、過期與代碼重試 |
| 完整服務依賴與 CLI 能力分離 | `internal/identity/identity.go` 的 `Validate`、`seed.go` 的 `Seeder`、`internal/app/app_integration_test.go` | `Wire` 後檢查完整服務依賴，漏接拒絕啟動；seed 不建立完整登入模組 |
| 產生碼完整性與工作目錄保留 | `scripts/checkgenerate/main.go`、`main_test.go`、`Makefile` | 空白暫存產生後比對完整檔案集合；check 唯讀，write 限定 `sqlcgen` Go 檔且產生失敗不更新 |
| 排隊私密事件撤銷與恢復期間訊息接收 | `internal/platform/realtime/delivery_test.go`、`resync_test.go`、`resync_integration_test.go` | 真 WebSocket 驗證撤銷、取消及重新訂閱不能送出舊事件；受控 resolver 與真 Redis 驗證恢復期間仍能接收事件及 session 撤銷 |
| 以約束表達的聚合不變量與約束測試（3.1） | `db/migrations/20261210090000_party.sql`、`party_integration_test.go` | 一格一人的可延遲 `EXCLUDE USING btree`、部分唯一索引（活動排他、一位隊長、同隊同角色）、複合外鍵 `ON DELETE SET NULL (欄位)`；逐條約束表格測試，並檢查每個連帶刪除的外鍵都有索引 |
| 冪等鍵（`Idempotency-Key`）（3.1） | `internal/platform/idempotency/`、`internal/platform/httpx/idempotency.go`、`db/migrations/20261210070000_platform_idempotency.sql`、`internal/app/idempotency_integration_test.go` | `BeginHook` 在業務交易內登記鍵（唯一鍵保證最多執行一次），commit 後由中介層補寫回應並重放；用 `db.AfterCommit` 判斷交易是否 commit；中介層以假 store 單元測試、完整流程以真資料庫與並發請求驗證 |
| 重放前的資源授權（5.6） | `internal/platform/httpx/idempotency.go`、`internal/guild/access.go`、`internal/app/guild_match_replay_integration_test.go` | 只有已完成且雜湊相同的請求執行 `AuthorizeReplay`。以降職、離會與合法重送驗證不洩漏內容也不重複寫入 |
| 私人角色資料與讀取快照 | `internal/identity/query.go`、`internal/identity/current_principal_integration_test.go`、`internal/app/idempotency_integration_test.go` | 訪客升級時以一致快照查詢角色清單，重放建角、編輯與切角回應前重驗 session |
| 玩家代碼的並行申領與日誌 | `db/queries/identity/character.sql`、`internal/identity/character.go`、`internal/identity/quick_login.go`（註冊帳號同一做法）、`internal/app/player_code_log_integration_test.go` | 讓兩筆請求同時等鎖，核對唯一成功、撞碼、立即重用及日誌。用 pgx 追蹤確認沒有產生帶鍵值的 23505 |
| 快速註冊撞號保留訪客 | `internal/app/quick_login_intent_integration_test.go`、`internal/identity/quick_login_integration_test.go` | 先查詢可用，再由他人搶先註冊。驗證同 PIN 與不同 PIN 皆回撞號，重送不計入 PIN 嘗試，換碼後可沿用原訪客角色 |
| 有不變量的聚合（不匯出欄位、`New` 驗證並建構、`Snapshot` 深層複本）與 PartyPolicy 表格測試（3.2） | `internal/party/domain/party.go`、`policy.go`、`party_test.go`、`policy_test.go` | 狀態由席位佔用推導，欄位不匯出；規則表（design/03 §1.3）直接寫成測試的預期值 |
| 帶 `db.Tx` 的跨模組 `Lock…`（鎖帳號與名下角色，回傳最新身分）（3.2） | `internal/identity/session.go` 的 `LockOwnedCharacter`、`lock_owned_character_integration_test.go`、`db/queries/identity/character.sql` | 呼叫端用回傳的最新 Principal 授權，不用請求開始時的舊身分 |
| 建隊時一次鎖定多個自有角色 | `internal/identity/owned_characters.go`、`db/queries/identity/owned_characters.sql`、`internal/app/party_create_companions_integration_test.go` | 重驗 session，將指定角色去重後以單一查詢依 ID 排序並鎖定，核對歸屬與啟用狀態 |
| 公開圖示上傳及讀取 | `internal/platform/iconfile/iconfile.go`、`internal/identity/character.go`、`internal/app/character_avatar_integration_test.go`、`internal/app/guild_icon_integration_test.go` | 交易外限制解碼資源，交易內驗證權限並儲存。列表僅查版本，公開檔案回應移除 Cookie |
| 建立聚合的寫入用例：交易外驗證與準備、交易內鎖定與授權（3.2） | `internal/party/create.go`、`internal/app/party_integration_test.go` | ID 與密碼密文在交易外產生；約束違反（`party_members_exclusive_uq`）轉成業務錯誤；同一角色並發建立只成功一次 |
| 唯讀詳情的檢視資格與遮罩、keyset 列表、可選篩選的單一 SQL（3.2） | `internal/party/query.go`、`db/queries/party/read.sql` | `sqlc.narg` 可選條件；職業／等級篩選以 `EXISTS` 檢查空位；公開列表用部分索引 `parties_public_list_idx` |
| AEAD keyring（輪替、AAD 綁定）與設定載入驗證（3.2） | `internal/platform/crypto/keyring.go`、`keyring_test.go`、`internal/platform/config/config.go` 的 `PartyPasswordKeys` | 密文格式含金鑰 ID，第一把加密、其餘只解密；設定在啟動時解析驗證，錯誤訊息不含金鑰 |
| 「只計失敗」的限流：先扣、成功退還（3.2） | `internal/platform/ratelimit/ratelimit.go` 的 `Refund`、`internal/party/password.go`、`ratelimit_integration_test.go` | Redis Lua 與記憶體版本結果一致；兩層額度（帳號×隊伍、IP）任一層被擋時退還已扣的另一層 |
| 只計密碼錯誤且需跨 Redis 降級退回原計數的限流（5.2） | `internal/platform/ratelimit/ratelimit.go` 的 `Reserve` 與 `Reservation.Refund`、`internal/guild/application.go`、`internal/app/guild_password_integration_test.go` | 交易外分別預留帳號與公會、來源 IP 的額度。鎖定後重驗資格與設定，只有密碼確實錯誤才計次 |
| 申請、審核、取消的寫入用例：受影響集合鎖定、接受後重新判斷、並發測試（3.3） | `internal/party/application.go`、`db/queries/party/application.sql`、`internal/app/party_application_integration_test.go` | 無鎖算出集合 → 依 id 升序單一語句鎖住 → 上鎖後重查集合（變大回 409）；排他衝突時整個交易回滾；席位選擇 `BestSlot` 在 `domain/application.go`，狀態重算 `AfterActivity` 在 `domain/lifecycle.go`，不需要重建整個聚合 |
| 大廳跨房快速加入 | `internal/party/quick_join.go`、`db/queries/party/quick_join.sql`、`internal/app/party_quick_join_integration_test.go` | 同一組查詢用於跨頁排序與鎖後重驗。用儲存點釋放未入選的隊伍鎖，所有入席路徑共用席位分配與事件 |
| 席位條件比對（職業 OR、等級區間）（3.3） | `internal/kernel/jobclass/jobclass.go`、`internal/party/domain/application.go`、`application_test.go` | 空條件代表不限；挑選優先順序的預期值直接寫在表格測試 |
| 通知與即時事件在同一交易登記（3.3） | `internal/party/application.go` 的 `acceptApplication`、`internal/events/events.go` | 通知經 `messaging.Notify`（依事件指定收件人），房間事件經 outbox；自己審核自己的事不通知自己 |
| 多角色離隊、單格變動與部分設定（3.4） | `internal/party/domain/leave.go`、`slot.go`、`update.go` 與 `internal/party/mutation.go` | 依帳號判斷最後一個角色是否離隊，席位與設定各自驗證，版本與狀態事件在同一交易寫入 |
| 預約改即時（3.4） | `internal/party/update.go`、`internal/app/party_update_integration_test.go` | 先鎖隊長、成員與待審者的帳號，再鎖在隊角色與受影響隊伍，重驗帳號歸屬與名單 |
| 同帳號多角色入隊（3.6a） | `internal/identity/session.go`、`internal/party/mutation.go`、`internal/app/party_account_exclusive_integration_test.go` | `LockSessionWithAccounts` 依主鍵順序一次鎖帳號。檢查跨角色佔用、取消待審申請 |
| 訪客隊長交接與隊伍回滾（3.9） | `internal/party/domain/guest_expiry.go`、`internal/party/guest_expiry.go`、`internal/app/party_guest_conflict_integration_test.go` | 依席位順序略過手動佔位，無人接任才關團。驗證會員原有席位與申請不變，提交失敗時訪客仍是隊長 |
| 訪客過期的帳號隔離（3.9） | `db/queries/party/guest_expiry.sql`、`internal/party/guest_expiry_integration_test.go`、`internal/app/party_guest_expiry_integration_test.go` | 訪客建隊並接受會員申請，登出或過期後由會員接任。驗證只取消該訪客的待審申請、清除其看房紀錄與密碼授權，重試不會重複發送事件 |
| 整隊編輯（3.5） | `internal/party/domain/replace.go`、`replace_conflict.go`、`internal/party/replace.go`、`internal/app/party_replace_integration_test.go` | 先比對原名單和版本，再依最終名單區分換格與離隊。延遲約束支援交換，按帳號合併通知及撤銷訂閱 |
| 看房與狀態訂閱（3.6） | `internal/party/visitor.go`、`internal/party/access.go`、`db/queries/party/read.sql`、`internal/app/party_visitor_ws_integration_test.go` | 同帳號在同房共用驗證，詳情與房間授權共用資格查詢。看房者失去資格時撤銷狀態訂閱。主動離隊後仍在可聊天的房間內時保留起點與訂閱，最後離房才撤銷狀態與聊天訂閱 |
| 隊伍可見狀態與閒置掃描（3.8） | `internal/party/domain/lifecycle.go`、`internal/party/lifecycle.go`、`db/queries/party/lifecycle.sql`、`internal/app/party_lifecycle_integration_test.go` | 候選分頁，逐隊跳過已上鎖的列，等待發言提交後重讀。驗證多批重試、排程延遲與最後提醒寫入耗時 |
| 隊伍關閉與唯讀名單（3.8） | `internal/party/close.go`、`db/queries/party/close.sql`、`db/queries/party/read.sql`、`internal/app/party_closed_read_integration_test.go` | 同一交易結束成員資格、清隊聊與退訂。依關團離隊原因還原席位，保留 72 小時 |
| 確認與解散等鎖期間的通知（3.8） | `internal/identity/session.go`、`internal/app/party_lifecycle_activity_integration_test.go`、[ADR-DRAFT-21](../adr/ADR-DRAFT-21-session-lock-and-party-notifications.md) | 先確認實際卡在隊伍鎖，再由持有隊伍鎖的交易寫入同一帳號的通知 |
| 隊聊資格與歷史（3.7） | `internal/party/access.go`、`internal/messaging/chat.go`、`internal/platform/realtime/subscriptions.go`、`internal/app/party_chat_delivery_integration_test.go`、`internal/app/party_visitor_chat_integration_test.go` | 讀取與訂閱共用入隊或進房的訊息起點，發言重驗目前角色。測試同帳號兩條連線共用限額、入隊遇到尚未提交的發言、隊長發言等待入隊通知，以及延遲到達的推播 |
| 參與歷史（3.7） | `db/queries/party/history.sql`、`leave.sql`、`internal/app/party_history_integration_test.go` | 依帳號合併同隊紀錄，批次記錄離隊前人數，以隊伍版本分辨離隊先後，游標後無資料仍保留總數 |
| 訪客與會員的組隊紀錄、隊聊隔離（3.9） | `internal/app/party_guest_history_integration_test.go` | 登入既有會員只沿用會員自己的隊聊資格、歷史與通知。驗證登入等待帳號鎖時 session 過期，以及隊伍設定同時取消申請 |
| 我的申請與最近活動（3.7） | `internal/party/http_personal.go`、`personal.go`、`internal/app/party_personal_integration_test.go` | 保留隱藏房的待審摘要並遮住頻道，最近活動沿用公開列表的資格與卡片 |
| 撤銷事件的重複投遞（3.6） | `db/queries/platform/outbox.sql`、`internal/platform/outbox/writer.go`、`internal/platform/realtime/subscriptions.go`、`internal/app/party_visitor_ws_integration_test.go` | 批次寫入後使用資料庫回傳的事件 ID，先驗證重新訂閱，再派送延遲的副本與新狀態 |
| 富文字白名單清洗與可見字元數（5.1） | `internal/platform/sanitize/sanitize.go`、`sanitize_test.go` | 以 `bluemonday` 清洗公會 HTML 並強制 `rel="nofollow noopener noreferrer"`，去除標籤與 HTML entity 後以 rune 計算可見字數。公會介紹用 `GuildHTML`，公告與聊天內文寫入用 `GuildBodyHTML` 拒絕含零字元的原文 |
| 一般密碼雜湊（5.1） | `internal/platform/crypto/password.go`、`password_test.go` | 直接使用 bcrypt（不先經 SHA-256），領域層另檢查 72 位元組上限 |
| 聚合的 `Rehydrate`、`PullEvents` 與房間授權（5.1） | `internal/guild/domain/guild.go`、`internal/guild/update.go`、`disband.go`、`access.go`、`internal/app/guild_integration_test.go` | 欄位不匯出的聚合經 `Rehydrate` 重建、失敗不改寫狀態、成功後由 `PullEvents` 寫入 outbox 與撤銷事件 |
| 公會職務與審核（5.2） | `internal/guild/application.go`、`membership.go`、`domain/membership.go`、`db/queries/guild/membership.sql`、`internal/app/guild_membership_review_integration_test.go` | 公會鎖內重驗現任職務與容量，搭配部分唯一索引避免重複待審，轉讓時先降後升 |
| 公會與隊伍的雙向接線（5.2） | `internal/app/wiring.go`、`internal/guild/access.go`、`internal/party/guild_access.go`、`internal/party/guild.go`、`internal/app/party_guild_lifecycle_integration_test.go` | 使用端定義小介面，在同一交易內依序鎖定公會、成員和隊伍。離會依席位交接，降職保留在隊資格，撤銷事件須在提交後才發布 |
| 公會與個人列表的資格過濾（5.2） | `db/queries/party/read.sql`、`history.sql`、`internal/party/query.go`、`internal/app/party_guild_read_integration_test.go` | 在分頁與計數前以現任會員資格過濾。公會列表在同一快照批次讀取席位，歷史摘要和唯讀詳情分別授權 |
| 公會公告（5.3） | `internal/guild/announcement.go`、`domain/announcement.go`、`db/queries/guild/announcements.sql`、`internal/app/guild_announcement_integration_test.go` | 依職務與作者判斷哪些欄位可修改。先取最新 50 則，再將置頂公告排在前面 |
| 公會聊天（5.3） | `internal/messaging/chat.go`、`chat_ws.go`、`db/queries/messaging/chat.sql`、`internal/app/guild_chat_integration_test.go` | 發言與重送都重驗目前角色及公會資格，依原文雜湊核對重送。歷史先限制時間與總筆數，再套用游標 |
| 公會配對設定與候選查詢（5.4） | `internal/guild/matching_setup.go`、`http_matching_setup.go`、`domain/matching_setup.go`、`db/queries/guild/matching_setup.sql` | 依全域鎖順序鎖定帳號與交集內的本人啟用角色再取公會鎖；離會、被踢與解散同交易清除每週確認並保留偏好 |
| 公會 BOSS 配對與黃金測試（5.5） | `internal/guild/domain/planner.go`、同目錄的 `planner_test.go` 與 `testdata/matching/*.json` | 純函式依時段與原始志願組隊，回溯比對重疊的職業需求。固定名冊驗證席位、隊長及未入選原因，另以四人名冊窮舉核對選人結果 |
| 清單逐筆驗證 | `internal/guild/http_match_list.go`、`internal/platform/httpx/bind.go`、`internal/guild/http_matching_test.go`、`internal/app/guild_match_runs_integration_test.go` | 保留批次索引，辨別解碼與欄位驗證錯誤，測試大批合法輸入及錯誤回應大小 |
| 嚴格 JSON 請求驗證（6.1） | `internal/platform/httpx/bind.go`、`internal/moderation/http.go`、`internal/app/moderation_content_integration_test.go` | `BindStrictJSON` 拒絕重複鍵、大小寫拼錯、無效編碼與尾端資料。測試驗證拒絕後未寫入或廣播 |
| 配對草案與確認（5.6） | `internal/guild/matching.go`、`match_roster.go`、`match_generation.go`、`domain/confirm.go`、`internal/party/guild_match.go`、`internal/app/guild_match_runs_integration_test.go` | 預讀後依序鎖定帳號、角色、公會與成員，重驗身分、版本與席位，在同一交易建隊與送出 outbox。測試涵蓋並行確認與整筆回滾 |
| 每週配對與個別重試（5.6） | `internal/guild/jobs.go`、`db/queries/guild/match_runs.sql`、`internal/app/guild_matching_jobs_integration_test.go` | 依原排程時點分批選取公會，逐公會提交。透過部分唯一索引記住已生成、零隊與略過的公會，補跑只處理失敗者 |
| 系統公告兩段分頁（6.1） | `db/queries/moderation/announcements.sql`、`internal/moderation/query.go`、`internal/app/moderation_content_integration_test.go` | 只把全站最新三則有效置頂排在前段。游標記錄所在區段、建立時間和 ID，跨頁保留第四則的置頂設定 |
| 管理員資格與空集合的並行寫入（6.1） | `internal/moderation/moderation.go`、`internal/identity/session.go`、`internal/app/moderation_security_integration_test.go` | 管理讀取和重放重查目前資格，寫入鎖帳號再取交易層級 advisory lock。以不同管理員並行首次寫入驗證結果，公開內容改變才寫入 outbox |
| 最新 50 筆公開範圍與管理分頁（6.2） | `db/queries/moderation/bug_reports.sql`、`internal/moderation/bug_report_query.go`、`internal/app/bug_report_pages_integration_test.go` | 先限制公開資料範圍再套游標。公開 SQL 排除聯絡資料與回報者，管理端另查所有歷史 |
| 公開回報隱藏與恢復 | `internal/moderation/bug_report.go`、`internal/app/bug_reports_integration_test.go` | 狀態與公開範圍分開。鎖住回報後一併記錄實際異動，公開清單先過濾再取最新 50 筆 |
| 公開提交的身分、限流與重放（6.2） | `internal/platform/httpx/router.go`、`internal/moderation/bug_report.go`、`internal/app/bug_reports_security_integration_test.go` | IP 限流先於 session 解析，回報路由選用已登入者的冪等處理。測試撤權、重試、重放範圍與並行更新 |
| 尚未綁定的 Discord 身分與並行封禁（6.3） | `internal/identity/bans.go`、`db/queries/identity/bans.sql`、`discord.sql`、`internal/identity/ban_discord_integration_test.go`、`bans_integration_test.go` | 先鎖外部身分，再依 ID 一次鎖操作者與目標帳號。用 PostgreSQL 實際阻塞驗證首次登入、綁定和解綁 |
| 會員帳號與 Discord 封禁共存 | `internal/identity/bans.go`、`internal/identity/account_bans_integration_test.go`、`internal/app/admin_account_bans_integration_test.go` | 同一交易鎖定管理員與目標，僅撤銷登入，兩種封禁分別解除 |
| 跨模組管理端查詢與異動（6.3） | `internal/moderation/admin.go`、`http_admin.go`、`internal/party/admin.go`、`internal/guild/disband.go`、`internal/app/admin_access_integration_test.go` | 讀取共用授權快照，寫入與重放各自重驗。由所屬模組沿用既有關團與解散流程 |
| 外部 webhook 驗證與重送（6.4） | `internal/platform/httpx/router.go`、`internal/moderation/http_telegram.go`、`telegram.go`、`internal/app/telegram_delivery_integration_test.go` | 限定路由可省略 Origin。鎖定系統帳號後在同一交易完成去重和寫入，提交後才回覆 |
| 限時的背景回覆（6.4） | `internal/moderation/telegram_delivery.go`、`internal/moderation/telegram/client.go`、`client_test.go` | 限制並行數，不記錄含憑證的錯誤。純文字分段傳送，失敗不補送 |
| 公開摘要與管理統計（6.5） | `internal/stats/query.go`、`internal/moderation/admin.go`、`internal/app/stats_summary_integration_test.go` | 公開端只快取一筆。管理端重驗權限並透過同一唯讀交易取得兩個模組的計數 |
| 跨日在線峰值與定時彙整（6.5） | `internal/stats/peak.go`、`jobs.go`、`daily_integration_test.go`、`internal/platform/scheduler/scheduler_integration_test.go` | 連線異動與峰值一起更新。五欄 cron 加固定秒數，依預定時間取前一日。交易前讀 Redis，以日期主鍵處理並行補跑 |
| 後端監控（7.3） | `internal/platform/observability/otlp.go`、`otlp_test.go`、`internal/platform/httpx/middleware.go`、`internal/platform/db/db.go` | 由組裝根注入追蹤器，查詢沿用請求的追蹤。用 `testkit.NewTraceRecorder(t)` 比對 span，以本機 HTTPS 接收端驗證分批外送的實際內容 |
| 前端接入前的路由測試（6.2） | `internal/app/http_routes_integration_test.go`、`internal/app/bug_reports_integration_test.go` | 用 `HTTPHandlerWithTestRoutes` 在整合測試掛載明確指定的路由，共用完整中介層。驗證正常啟動時各環境設定都不開放 |
| 公開卡片的批次預覽 | `internal/party/query.go`、`db/queries/party/read.sql`、`internal/app/party_preview_integration_test.go` | 在同一快照批次讀取整頁可見隊伍的空席與成員，只組裝允許公開的欄位 |
| 角色在線狀態 | `internal/stats/online.go`、`internal/identity/online.go`、`internal/app/stats_presence_integration_test.go` | 以連線租約查詢有效角色，清單先篩選再分頁，透過公開欄位摘要判斷是否通知 |
| 雙方共用聊天室 | `internal/messaging/direct.go`、`direct_lifecycle.go`、`internal/app/direct_sync_integration_test.go` | 依帳號配對與房間鎖處理同時開聊、已讀、離開和禁止關係，個人房更新不帶本文 |

## 待補（由指定的 roadmap 項目提供，完成後補進上表）

| 模式 | 由哪個項目提供 |
|---|---|
| — | 已無待補項目（聚合的 `Rehydrate` 與 `PullEvents` 已於 5.1 提供） |
