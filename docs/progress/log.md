# 工作紀錄（只能在檔尾追加，不得修改既有紀錄）

每個工作階段（session）結束前追加一筆。新的 session 開工時讀**最後 3 筆**，就知道做到哪裡、留下什麼決定、下一步是什麼。

格式：

```markdown
## YYYY-MM-DD — <roadmap 項目編號與名稱>
- 分支／PR：
- 完成：
- 未完成／已知限制：
- 做了哪些小型決定（已寫進哪份文件）：
- 下一步：
```

---

## 2026-12-01 — Phase 0 地基（0.1–0.6）

- **分支／PR**：`claude/sleepy-fermi-lsjuua` → `develop`
- **完成**：
  - 工具鏈、platform 套件、testkit、catalog 參考模組、品質關卡（golangci-lint、archcheck、redocly、CI）、部署描述。
  - 本機實測：單元與整合測試在 `-race` 下全綠、lint 0 issue、archcheck ok、redocly 通過；`oneshort migrate up` → `seed-catalog` → `all` 可啟動，`/readyz` ok，SIGTERM 能正常關機。
- **未完成／已知限制**：
  - Phase 0 刻意不含的 platform 元件，見 roadmap 的表格。
  - 本機沒有 Docker，所以 Dockerfile 的 image build 只在 CI 驗證。
- **做了哪些小型決定（已寫進文件）**：
  - **測試資料庫**：用環境變數 `ONESHORT_TEST_POSTGRES_URL` 指向 PostgreSQL，加上模板資料庫，取代 testcontainers（framework/01、08）。
  - **migration 命名**：改用 14 碼時間戳記，避免平行分支撞號（framework/04）。
  - **約束與索引命名**：統一用後綴 `_pk/_fk/_uq/_ck/_ex/_idx`，由 archcheck 檢查（framework/04）。
  - **交易 callback**：簽名改成 `func(ctx, tx)`，用以偵測巢狀交易（framework/03、04）。
  - **跨模組查詢**：查不到的情況一律用 `Find*` 回傳 `(值, found, err)`，不用錯誤表示（framework/03）。
  - **httpapi 與 domain 分離**：httpapi 不 import domain；app 的 Input 用基本型別，由 app 解析成 domain 值（framework/03、10）。
  - **地圖主鍵**：catalog 地圖改用目錄自行指派的穩定 `id`，因遊戲內的 `game_map_id` 不保證唯一（design/06）。
  - **地區名稱錯字**：資料中「路德ers湖」的錯字先保留，列為 Q22。
- **文件審查（同一個工作階段）**：
  - 商業規則缺口整理成 design/00 §5 的 Q6–Q22，每題附預設做法與擋住的階段。
  - framework 01–10 對齊 Phase 0 實作（工具版本、目錄樹、交易簽名、命名後綴、testkit、CI、設定）。
  - 跨模組方法改成統一動詞（`GetMemberCapabilities`、`ListForAdmin`、`Find*`／`Has*` 等）。
  - 補上設計細節：Discord state 綁定 login／link 用途、快速登入升級用請求內的角色資料、封禁檢查範圍、軟刪除角色在隊伍中的規則、一般隊伍只能走申請、moderation 的合併鉤子、WebSocket 自動訂閱、匯入保留 UUID。
  - 新增的預設值（待使用者確認）：匿名 WebSocket 同 IP 20 條（C31、`ws_anonymous`）；Q7 加上「代碼登入時目前角色同時設為主角色」。
  - 整理資料流與功能規格，作為後續設計文件的業務規則依據。
- **下一步**：使用者確認 Q6–Q8 後，開始 Phase 1 項目 1.1。

## 2026-12-02 — 確認待確認事項 Q6–Q22（文件）

- **分支／PR**：`claude/sleepy-fermi-lsjuua` → `develop`（tian841224/oneshort-backend#1）
- **完成**：Q6–Q22 全部確認，design/00 §5 清空。結論寫進 design/02、03、04、05、06，決策摘要 D15–D18，刻意變更 C31–C44。
- **未完成／已知限制**：無。訪客清除 cookie 換新身分可以繞過「被踢 3 次」上限，這是拋棄式訪客的固有限制。
- **做了哪些小型決定（已寫進文件）**：
  - 聊天算閒置活動，但發聊天不寫隊伍資料；閒置掃描讀 `messaging.party_chat_activity_v`（design/03 §3）。
  - 被踢次數由成員紀錄推導，不新增欄位（design/03 §3.1）。
  - 公會聊天 HTML 全長上限 20000 字（design/05 §4）。
  - 移除 OCR：沒有 `ocr` 模組、`platform/objectstore`、S3 依賴；archcheck 錯誤碼範圍拿掉 `OCR`。
  - 地圖錯字「路德ers湖」已在 `db/catalog/maps.json` 修正，代碼 07001 不變。
- **下一步**：Phase 1 項目 1.1（`redisx`、`ratelimit`、`x-rate-limit` 中介層）。

## 2026-12-02 — 整併 Phase 0 與部署、測試、監控、資安文件

- **分支／PR**：`claude/project-thread-aq4ohn` → `develop`（取代 tian841224/oneshort-backend#1）
- **完成**：
  - 合併 Phase 0（原 PR #1）與已合併的 PR #2 文件（部署環境、測試分兩層、`app/ports`、監控、資安測試），解決 7 個文件衝突。
  - 文件改編號：`framework/10-conventions` → `13-conventions`、`11-reference-index` → `14-reference-index`（10、11、12 已由部署、監控、資安文件使用）。
  - catalog 改由 `app/ports` 存取資料：新增 `internal/catalog/app/ports`，app 不再 import store，store 實作 `ports.Store`、module 注入；archcheck 加上 `ports` 層規則與測試。
  - 新增第一個 app 單元測試範例（fake store，不需要資料庫）。
  - `deploy/compose.yaml` 拿掉 PostgreSQL 容器，正式環境改連 Supabase（session pooler）。
  - roadmap 加上 0.7（本次）、0.8（資安 CI 第一批）、7.3（監控）、7.7／7.8（Demo、正式部署）。
- **做了哪些小型決定（已寫進文件）**：
  - 整合測試沿用 Phase 0 的實作：真的 PostgreSQL 由 `ONESHORT_TEST_POSTGRES_URL` 指定（CI 用 service container、本機 `make db-start`），不用 testcontainers；ADR-DRAFT-09、framework/01、08、12 已改寫。
  - 單元測試的時鐘用 `testkit.NewClock()`；`db.FakeTxRunner`、`outbox.Fake` 在第一個需要的用例時建立。
- **下一步**：roadmap 0.8 或 Phase 1 項目 1.1。

## 2026-12-02 — 改為只保留文件；整理業務規則

- **分支／PR**：`claude/project-thread-aq4ohn` → `develop`（tian841224/oneshort-backend#4，取代 #1 與 #5）
- **完成**：
  - 依 Tian 的決定捨棄 Phase 0 程式碼：Go 程式、產生碼、CI workflow、Dockerfile、compose、scripts、`api/*.yaml`、`db/`（migration、查詢、catalog 參照資料）全部移除，本 repo 只剩文件。
  - 併入 PR #5：保留業務規則，移除資料流與功能說明文件，攻略規則整理至設計文件。
  - roadmap 的 Phase 0 項目 0.1–0.7 改回未完成；framework/02、08、12、14 與 AGENTS 標明 Phase 0 的檔案尚未實作。
- **未完成／已知限制**：上方 2026-12-01、2026-12-02 兩筆紀錄中「已完成」的程式碼已不存在；文件中的決定（測試資料庫、命名、交易簽名、`app/ports` 等）仍然有效。
- **做了哪些小型決定（已寫進文件）**：catalog 參照資料（含 Q22 錯字修正）在 Phase 0 項目 0.4 從 PR #1 分支取回（roadmap）。
- **下一步**：Phase 0 項目 0.1。

## 2026-12-02 — 業務規則搬進 design 文件

- **分支／PR**：`claude/project-thread-aq4ohn` → `develop`（tian841224/oneshort-backend#4）
- **完成**：帳號與登入、遊戲角色、隊伍、公會、通知、聊天、即時更新、攻略、管理、在線統計與跨模組欄位範圍的業務規則，依模組整理至 design 文件附錄。13 條「⚠ 待確認」原樣保留。AGENTS、README、skill、roadmap、design/08、framework/02、03、07、08、12、13 的引用都改指向附錄。
- **未完成／已知限制**：部分「⚠ 待確認」可能已被 Q6–Q22 的結論回答，尚未逐條核對。
- **做了哪些小型決定（已寫進文件）**：附錄內的「§N」指該附錄的節次；附錄與 design/08 衝突時以 design/08 為準。
- **下一步**：Phase 0 項目 0.1。

## 2026-12-02 — 核對業務規則附錄的「⚠ 待確認」

- **分支／PR**：`claude/project-thread-aq4ohn` → `develop`（tian841224/oneshort-backend#4）
- **完成**：13 條中 9 條已有結論，改寫成確定規則並註明依據：Discord 自動綁定（Q8／C32）、合併搬公會資格（Q17／C39）、改名後顯示最新值（ADR-07）、`recruit_until` 移除（Q10／C35）、接受後取消申請的範圍（Q11／C37）、公會聊天長度（Q19／C33）、通知偏好（Q18／C9）、大廳發送上限（design/07 移除 HTTP 發送，一律 2000 字）、每日統計 48 小時（實作保險時間，補跑以 C23 為準）。
- **未完成／已知限制**：剩 4 條列為 design/00 §5 的 Q23–Q26（預約改現在開始、訪客佔用 2 小時失效、公會事件是否留存通知、Telegram 聯絡方式遮蔽），各附預設做法；roadmap Phase 3、5、6 的「需先確認」已更新。
- **做了哪些小型決定（已寫進文件）**：無新決定；Q23–Q26 的預設待 Tian 確認。
- **下一步**：Phase 0 項目 0.1。

## 2026-12-02 — 確認 Q23、Q25

- **分支／PR**：`claude/project-thread-aq4ohn` → `develop`（tian841224/oneshort-backend#4）
- **完成**：
  - Q23：預約隊伍可改成「現在」開始，即時改預約仍不行。design/03 §1.1、§3 與 `UpdateParty` 步驟已改寫。
  - Q25：公會加入申請的審核結果留存為申請人的個人通知，受 `application_status` 控制；新增刻意變更 C45，design/05 對照表已更新。
  - design/00 決策摘要新增 D19，§5 刪除 Q23、Q25；roadmap Phase 3、5 的「需先確認」已更新。
- **做了哪些小型決定（已寫進文件）**：預約改即時時，任一現任成員已在其他即時隊伍就整次拒絕（409 `PARTY_ACTIVITY_CONFLICT`）；成功時比照被接受進即時隊伍，取消成員在其他即時隊伍的待審申請（design/03 §3）。
- **下一步**：等 Tian 決定 Q24、Q26；之後 Phase 0 項目 0.1。

## 2026-12-02 — 確認 Q24、Q26

- **分支／PR**：`claude/project-thread-aq4ohn` → `develop`（tian841224/oneshort-backend#4）
- **完成**：Q24 訪客佔用不設 2 小時期限，與登入玩家相同（C46）；Q26 Telegram 回覆完整顯示聯絡方式（C47）。design/00 §5 清空，D19 補上兩題；roadmap Phase 3、6 不再有待確認問題。
- **下一步**：Phase 0 項目 0.1。

## 2026-12-02 — 依設計審查修正文件

- **分支／PR**：`claude/project-thread-apeo5q` → `develop`
- **完成**（審查報告的項目編號）：
  - H1 即時撤銷：`subscription.revoked` 不套用 2 分鐘丟棄、commit 後經撤銷快速通道再直接發布一次；Redis 重連或 `system.resync` 時伺服器先收回私密房間訂閱並重新解析 session（design/05、framework/06、ADR-05、AGENTS、skill）。
  - H2 自訂網域：Demo `demo.`／`demo-api.`、正式 `app.`／`api.`，`SameSite=Lax`、host-only cookie；來源 IP 改用 `HTTP_TRUSTED_PROXY_HOPS`（framework/10 §5、07、09、ADR-08）。
  - H3 PIN 節流：依「來源 × 帳號」「來源」「全站」三層，只擋可疑來源、不鎖本人，全站失敗激增時告警（design/02 §4.2、C48、framework/11）。
  - H4 連線預算：依 Supabase 官方文件（Nano：max_connections 60、pooler 用戶端 200、預設 pool size 15）寫成預算表，Demo `DB_MAX_CONNS=8`（framework/10 §3.4、04 §7）。
  - M1 鎖順序、M2 密碼檢視授權（24 小時）、M3 冪等結果同交易寫入、M4 派送者不在交易內呼叫 Redis、M5 roadmap（0.9 最小 Demo、前端並行、演練環境）、M6 安全標頭、M7 公會 `icon_url`、M8 大廳訪客訊息顯示最新資料（C49）、M9 cron 失敗重試、M11 操作者欄位外鍵、M12 角色代碼正規化。
  - 低嚴重度：附錄標註刻意變更、移除不存在的上傳／轉移隊長敘述、AGENTS 章節編號、roadmap 改指向 commit `3cf52d3`、清除工作、leader 告警、Supabase Data API、切換檢查清單、Demo 可跑 `seed`（不建管理員）。
- **未處理**（未經使用者決定）：M10 訪客帳號放大限流額度、L12 改 PIN 是否要舊 PIN、L14 手動隱藏的隊伍不會自動關閉。
- **待補**：自訂網域的實際名稱（文件以 `<domain>` 表示）。
- **repo 設定**：module path 使用 `github.com/tian841224/oneshort-backend`（`go.mod` 在 Phase 0 建立時設定）。
- **下一步**：Phase 0 項目 0.1。

## 2026-12-02 — 新增工作流程 skill

- **分支／PR**：`claude/project-thread-apeo5q` → `develop`（tian841224/oneshort-backend#6）
- **完成**：新增 7 個專案 skill：`git-commit`、`open-pr`、`finish-task`、`doc-sync`、`local`、`clean-comment`、`write-adr`（`.claude/skills/`）；AGENTS.md §2 加上 skill 清單，`oneshort-architecture` §4 改為引用這些 skill。
- **未完成／已知限制**：`local`、`clean-comment` 的指令要等 Phase 0（0.1、0.6）與 1.10 建立後才能實際使用。
- **做了哪些小型決定（已寫進文件）**：
  - 同一時間只開一個 PR，合併前新修改都加在開著的 PR 上（AGENTS.md §9、framework/13 §9、skill `open-pr`）。
  - `clean-comment` 的定義：清掉過時、重複或被註解掉的程式碼，並把註解改成規範要求的語言（Tian 可再調整）。
- **下一步**：Phase 0 項目 0.1。

## 2026-12-02 — 精簡環境變數與設定

- **分支／PR**：`claude/project-thread-t32a2b` → `develop`
- **完成**：環境變數從 26 個減為 11 個（另有 2 個測試用），分成三類（framework/09 §1）：
  - 環境變數只放機密、連線字串，以及不能進公開 repo 的 `TELEGRAM_ALLOWED_CHAT_IDS`。
  - 依環境不同但很少改的值，改放 `internal/platform/config/environments.go` 的 Go 設定表，以 `APP_ENV` 選擇，不能被環境變數覆寫，不得有機密欄位。
  - `GAME_TIMEZONE`、`HTTP_ADDR`、`SESSION_COOKIE_SAMESITE`、Telegram 系統管理員帳號改為程式常數。
  - 刪除 `DEPLOY_ENV`（`APP_ENV` 改為 `local`、`demo`、`production` 並當作監控標籤 `env`）、`HTTP_TRUSTED_PROXIES`（只保留代理層數）、`TELEGRAM_ENABLED`（有 bot token 就是啟用）。
- **做了哪些小型決定（已寫進文件）**：整合測試連線字串沒設時預設本機（framework/08 §3）；Telegram 系統管理員帳號由 migration 以固定 UUID 建立（design/06 §3.1）。
- **下一步**：Phase 0 項目 0.1（config 套件照 framework/09 §1 實作）。

## 2026-12-02 — Phase 0：專案骨架、platform、testkit、CI、部署、資安 CI

- **分支／PR**：`claude/project-thread-lvyagc` → `develop`（Tian 指定 0.1、0.2、0.3、0.5、0.6、0.8 放在同一個 PR）
- **完成**：
  - 0.1 骨架與工具鏈：設定 module path 為 `github.com/tian841224/oneshort-backend`，catalog 留給 0.4；`openapi.yaml` 目前沒有 operation，只有 `Problem` 與平台錯誤碼。
  - 0.2 platform：`config` 照 framework/09 §1 重寫（`APP_ENV` 只有 local／demo／production、環境設定表 `environments.go`、機密遮蔽）；`db.Hooks`（Begin、BeforeCommit、OnRetry）；安全標頭依 07 §5.1（HSTS 只在非 local）；`httpx.ClientIP`／`ClientKey`（`HTTP.TrustedProxyHops`、IPv6 /64）；指標與 log 帶 `env`、`service="backend"`，新增 `db_pool_*`、`tx_retries_total`、`scheduler_is_leader`、`postgres_available`；scheduler 的 `PARTIAL`、`attempts` 與每 10 分鐘重試（最多 5 次），查詢改用 sqlc。
  - 0.3 testkit：`ONESHORT_TEST_POSTGRES_URL` 沒設時用本機預設、連不上就失敗；`RequireMatchesSpec`／`MatchSpec`；testkit 自己的單元測試。
  - 0.5 品質關卡：golangci-lint v2.15.0、archcheck 加上 `app/ports` 的相依規則、redocly、`ci.yml`。
  - 0.6 部署：Dockerfile（base image 固定 digest、distroless nonroot）、`compose.yaml` 改連 Supabase（不含 PostgreSQL，只有 oneshort 與 Redis，Alloy 留到 7.3）、`compose.local.yaml`、`.dockerignore`。
  - 0.8 資安 CI：`ci.yml` 加 govulncheck、gitleaks、Trivy image／config、actionlint、zizmor；`codeql.yml`、`dependency-review.yml`、本機 security-review 的自訂掃描與誤判過濾指示、`dependabot.yml`、`.gitleaks.toml`。所有 action 固定 commit SHA。
- **測試結果**：`make generate` 無差異、golangci-lint 0 issues、archcheck ok、redocly 通過（1 個 `Problem` 尚未被引用的警告，0.4 加入 operation 後消失）、單元測試與 `-race` 整合測試全過；image 建置後以 `migrate up`、`all` 冒煙測試，`/readyz` 回 ok；本機以 Trivy（image、config）、gitleaks、actionlint、zizmor 檢查無發現。govulncheck 因本機網路擋 `vuln.go.dev` 無法執行，交給 CI。
- **未完成／已知限制**：
  - 0.4 catalog、0.7 的 catalog 部分、0.9 Demo 尚未做。
  - branch protection、secret scanning、dependency graph 要 Tian 在 GitHub 後台設定。
  - Tian 決定 Claude security-review 只在本機做：移除 CI 的 `security-review.yml`，repo 不需要 `ANTHROPIC_API_KEY`；AI 攻擊探測也改為本機執行。
  - 自訂網域未定，`environments.go` 暫用 `oneshort.invalid`。
- **做了哪些小型決定（已寫進文件）**：
  - 設定欄位與環境變數在第一個讀取它的項目才加入（framework/09 §1）。
  - platform 元件的 SQL 也用 sqlc，放 `db/queries/platform`（framework/13 §6）。
  - `scheduler.Partial(err)` 表示部分失敗；「最多 5 次」指重試次數，`attempts` 最多 6（framework/06 §4.2）。
  - 正式環境 `DB.MaxConns` 先用 8（預設 pool size 15），選定方案後再調。
- **下一步**：Phase 0 項目 0.4 catalog。

## 2026-12-02 — HTTP 層改用 Gin 手寫，移除 oapi-codegen

- **分支／PR**：`claude/project-thread-lvyagc` → `develop`（加在 Phase 0 的 PR #8 上，同時只開一個 PR）
- **完成**：
  - Tian 覺得 oapi-codegen 產生的程式碼難懂，決定改用 Gin 手寫路由與 handler（[ADR-DRAFT-12](../adr/ADR-DRAFT-12-gin-handwritten-http.md)，部分取代 ADR-DRAFT-06）。
  - 移除 oapi-codegen（`tools/go.mod`、`api/oapi-codegen*.yaml`、`internal/apigen`、`internal/eventgen`、`oapi-codegen/nullable`）；`make generate` 只剩 sqlc。
  - `platform/httpx` 改為 Gin：`NewEngine`（404／405 回 problem+json）、`Route{Method, Path, Access, Handler}` + `Mount`（存取等級必填、在 handler 前檢查）、`BindJSON`／`BindQuery`／`BindURI`（`binding` tag 驗證，欄位名用 JSON 名稱）；中介層全部改成 Gin middleware，功能不變。
  - `kernel/opt.Optional` 自己實作 `UnmarshalJSON`，取代 `nullable.Nullable`。
  - 即時事件 payload 改為手寫的 `internal/events`（`events.All` 登記事件）。
  - `api/openapi.yaml`、`api/events.yaml` 保留為給前端的文件，由測試比對：`TestRoutesMatchAPIDoc`（路由、method、`x-access`、`x-status: unreleased`）、`RequireMatchesContract`（回應）、`TestPayloadsMatchEventsDoc`（事件欄位）。
  - archcheck：Gin 只能用在 `httpapi`、`platform/httpx`、組裝根；app 不得 import `platform/httpx`；`events` 只能 import 標準庫、uuid、kernel。depguard 改為禁止 oapi-codegen 與其他 HTTP 框架。
  - 同步更新 AGENTS.md、design 00／01／05／07、framework 01／02／03／05／06／07／08／12／13／14、roadmap、skill（oneshort-architecture、doc-sync、git-commit、local、clean-comment）、ADR-DRAFT-04／06。
- **測試結果**：見 PR #8 的「驗證」區段。
- **未完成／已知限制**：request 的細部規則（長度、範圍）與文件的 `maxLength`／`minimum` 沒有自動比對，靠 review。
- **做了哪些小型決定（已寫進文件）**：
  - handler 型別是 `func(*gin.Context) error`，錯誤一律交給 `ErrorWriter`（framework/05 §1.1）。
  - `BindJSON` 要求 `Content-Type: application/json`；可省略的數字查詢參數用指標（framework/05 §1.1）。
  - 事件 schema 加 `x-event: <事件類型>`，名稱與 Go 型別相同（framework/13 §5）。
  - metrics 的 `route` 標籤改為 Gin 樣板（`GET /api/v3/parties/:partyId`），`/livez` 等基礎路由也有自己的標籤。
- **下一步**：Phase 0 項目 0.4 catalog（照新寫法實作第一個 operation）。

## 2026-12-03 — 改以 Go 程式碼為唯一來源，移除開發期 YAML 契約強一致性

- **分支／PR**：`refactor/remove-contract-sync` → `develop`
- **完成**：
  - 決定改以 Go 程式碼為唯一契約來源，移除開發期手寫 YAML 與雙邊強一致性檢查，待接前端時再從 Go 程式碼自動匯出規格或 TypeScript 型別（[ADR-DRAFT-13](../adr/ADR-DRAFT-13-code-first-contract-export.md)，部分取代 ADR-DRAFT-12 第 6 點與 ADR-DRAFT-06）。
  - 移除 `api/openapi.yaml`、`api/events.yaml`、`redocly.yaml`、`internal/testkit/contract.go`、`TestRoutesMatchAPIDoc` 與 `kin-openapi` 依賴。
  - 導入 YAGNI 原則（`AGENTS.md` 鐵則 16）：移除目前尚無呼叫端的 `internal/events`、`internal/platform/page`，以及 `internal/platform/apperr` 尚未使用的錯誤分類、建構函式與錯誤碼（待對應 Phase 用到時再建立）。
  - `scripts/archcheck` 移除錯誤碼與 YAML 比對及雙 YAML 列舉比對，保留錯誤碼 `<SCOPE>_<REASON>` 格式與宣告位置檢查。
  - `Makefile` 與 `.github/workflows/ci.yml` 移除 `redocly lint` 與 Node 設定步驟。
  - 同步更新 `AGENTS.md`、`.golangci.yml`、`.github/security-review/custom-scan.txt`、`.claude/skills/`（`oneshort-architecture`、`doc-sync`）、`docs/adr/`（06、11、12、13、README）、`docs/design/`（00、05、07）、`docs/framework/`（01、02、03、05、06、08、12、13、14）與 `docs/roadmap.md`。
- **測試結果**：`go run ./scripts/archcheck`、`go test ./...`、`go vet -tags integration ./...`、`go build ./cmd/oneshort` 全數通過；本機 `golangci-lint` 以 Go 1.26 建置（低於 `go.mod` 的 1.27.4）未能執行，整合測試未於本機執行。
- **下一步**：確認變更後 commit／開 PR，接著進入 Phase 0 項目 0.4 catalog。

## 2026-12-03 — Demo 部署流程（roadmap 0.9 的一部分）

- **分支／PR**：`refactor/remove-contract-sync` → `develop`（Tian 指定加在 PR #9）
- **完成**：
  - Tian 決定 Demo 從獨立的 `demo` 分支部署；已從 `develop`（`0f3330f`）建立 `demo` 分支。
  - 新增 `.github/workflows/deploy-demo.yml`：push 到 `demo` 時，先以 GitHub Actions 對 Supabase 跑 `migrate up`，再用 Render deploy hook（`ref=<commit>`）部署，最後等 `/readyz` 回 200。
  - framework/10 新增 §2.5（流程、GitHub environment 與 Render 設定），刪除「Demo migration 執行方式」「Demo 部署描述」兩個待決定事項；同步更新 framework/02、11、12、AGENTS.md、skill git-commit、ADR-DRAFT-08、roadmap。
- **測試結果**：`actionlint` v1.7.12、`zizmor`（離線、high 以上）無發現；部署本身要等 Tian 設定好 GitHub environment 與 Render 服務後實測。
- **未完成／已知限制**：0.9 其餘項目（自訂網域、catalog、TrustedProxyHops 與連線預算實測、Synthetic Monitoring）未做；Supabase session pooler 是否接受啟動參數 `statement_timeout` 需在第一次部署時確認。
- **做了哪些小型決定（已寫進文件）**：Render Health Check 用 `/livez`（Supabase 暫停時不會讓 Render 判定服務掛掉）；Render 服務以 Dashboard 手動設定，不寫 Blueprint。

## 2026-12-03 — 1.1 platform：redisx、ratelimit、限流中介層（含自訂網域）

- **分支／PR**：`claude/project-thread-drgnfl` → `develop`
- **完成**：
  - `platform/redisx`：依 `REDIS_URL` 建立 go-redis client（連線 1 秒、讀寫 500ms 逾時），啟動時不實際連線；`redis_available` 指標每 15 秒 ping 一次（`Metrics.WatchRedis`，和 `WatchPostgres` 共用 `watch`）。
  - `platform/ratelimit`：GCRA，Redis Lua 腳本一次判斷一個類別的所有規則、全部通過才扣額度；Redis 出錯時退回單機記憶體，5 秒內不再試 Redis；限流類別表 `query`、`write`、`login`、`guest_create`、`bug_report`（framework/07 §6）；指標 `ratelimit_rejected_total{class}`、`ratelimit_fallback_total`。
  - `platform/httpx`：`Route.RateLimit`；`Mount` 改收 `MountOptions{Errors, Limiter, TrustedProxyHops}`，限流在存取等級檢查之後套用；429 `REQUEST_RATE_LIMITED` 附 `Retry-After`；`apperr.KindRateLimited`。
  - `config`：`REDIS_URL` 必填（`redis://` 或 `rediss://`，錯誤訊息不帶網址）；`testkit.NewRedis`（`ONESHORT_TEST_REDIS_URL`）；CI 加 Redis service container。
  - 自訂網域：Tian 提供 `tian1224.com` 並選定 `oneshort-` 前綴（Demo 前端 `oneshort-demo`、後端 `oneshort-demo-api`；正式 `oneshort`、`oneshort-api`）。`siteDomain` 與各環境 `AllowedOrigins` 已改，framework/09、10、ADR-DRAFT-08、README 同步。
- **測試結果**：`go run ./scripts/archcheck`、golangci-lint v2.15.0、`go test ./...`、`go test -race -tags integration ./...`（本機 PostgreSQL 16 + Redis）、`go build ./cmd/oneshort` 全數通過。
- **未完成／已知限制**：
  - Demo 部署前要在 Render 建 Key Value 並把內部連線字串設成 `REDIS_URL`，否則新版啟動失敗；正式的 `.env.production` 也要加 `REDIS_URL=redis://redis:6379/0`。
  - 目前 `APIRoutes()` 沒有路由，限流要到 1.3 才有實際作用的端點。
  - Makefile 的 `db-start`／`db-stop` 指向的 `scripts/local-postgres.sh` 已在 91676ee 被刪除，本次未處理。
- **做了哪些小型決定（已寫進文件）**：
  - 限流時間來自注入的 clock，不用 Redis `TIME`；key 為 `rl:{<類別>:<對象>}:<規則序號>`，對象是 `a:<account_id>` 或 `ip:<IP key>`（framework/07 §6）。
  - Redis 測試共用同一個 Redis，每個測試的 key 帶隨機值、不得清空整個 Redis（framework/08 §3）；Redis 掛掉的情境用連不上的位址測試，不用 mock。
- **下一步**：1.2 identity schema migration 與 `kernel/level`。

## 2026-12-03 — 0.4 catalog 參照資料模組（含 0.7 的 catalog 部分）

- **分支／PR**：`claude/project-thread-c1tn8p` → `develop`
- **完成**：
  - migration `20261203170000_catalog.sql`：`catalog` schema、`job_classes`、`maps`、`raid_targets` 三張表與 `*_v` 公開 view。`maps.game_map_id` 改為可為空（楓情報沒有遊戲地圖 ID）；Tian 決定「隱藏地圖」只靠地區名稱標示，`maps` 不設 `is_hidden`；`code` 用 CHECK 綁定為 `id` 補零 5 碼。三張表只有幾百列、列表一次回傳整張表，不另建索引。
  - `db/catalog/*.json` 依 `docs/catalog/` 產生：地圖 828、職業 48、BOSS／組隊任務 17。
  - `internal/catalog`：domain（型別、`Seed.Validate`）、app（三個列表用例、`SeedCatalog`、跨模組查詢）、`app/ports`、store、httpapi、module；根套件 `catalog.API` 提供 `FindRaidTarget`、`FindRaidTargetByName`、`FindMap`、`FindMapByName`、`HasJobClass`。
  - `oneshort seed-catalog`：先驗證整份資料再開一個交易 upsert；資料沒變的列不會被更新，輸出每張表實際變動的列數；從不刪除資料。
  - 公開 API `GET /api/v3/catalog/maps`、`/catalog/raid-targets`（`?kind=BOSS|GROUP`）、`/catalog/job-classes`，`Cache-Control: public, max-age=300`。
  - `deploy-demo.yml` 在 migrate 之後加 `seed-catalog`；兩個步驟補上 `REDIS_URL` 佔位值（1.1 之後設定驗證要求它，原本的 migrate 步驟會失敗）。
- **測試結果**：`go run ./scripts/archcheck`、golangci-lint v2.15.0、`go test ./...`、`go test -race -tags integration ./...`（本機 PostgreSQL 16 + Redis）、`go build ./cmd/oneshort` 全數通過；本機對空資料庫實跑 `migrate up` → `seed-catalog` 兩次，第二次變動 0 列。
- **未完成／已知限制**：地圖沒有停用欄位，遊戲第一次移除地圖時再加（docs/catalog/README §6）；`seed-catalog` 和 `migrate` 一樣要求設定 `REDIS_URL`，雖然不會連線。
- **做了哪些小型決定（已寫進文件）**：沒有其他模組依賴、沒有排程工作的模組不建 `Peers`／`Wire`／`Jobs`（framework/14）；app 單元測試的 fake 嵌入 `ports.Store` 介面、只實作用到的方法（framework/14）。
- **下一步**：0.9 Demo 剩餘驗證；1.2 identity schema（會用到 `catalog.API.HasJobClass`）。

## 2026-12-04 — 1.2 identity schema migration

- **分支／PR**：`claude/project-thread-pvow74` → `develop`
- **完成**：
  - migration `20261204030000_identity.sql`：`identity` schema 的 `accounts`、`auth_identities`、`characters`、`sessions`、`bans`、`auth_throttles`、`merge_intents` 與公開 view `character_profiles_v`。帳號種類相關的規則（訪客沒有 PIN、不能是管理員等）、角色代碼格式與唯一、每帳號一個未刪除主角色、等級與名稱範圍、token 雜湊長度、session 到期不超過絕對上限，都寫成具名約束。
  - `characters.job_class_id` 外鍵到 `catalog.job_classes`（`ON DELETE RESTRICT`）。
  - `db/migrations/identity_integration_test.go`：27 個情境逐條確認約束會擋、邊界值能寫入、刪帳號的 cascade／SET NULL、view 欄位順序。
  - sqlc 重新產生後，各模組的 `sqlcgen/models.go` 多了 identity 的型別（sqlc 依整個 schema 產生 models，屬正常）。
- **測試結果**：`go run ./scripts/archcheck`、golangci-lint v2.15.0、`go test ./...`、`go test -race -tags integration ./...`（本機 PostgreSQL 16 + Redis）、`go build ./cmd/oneshort` 全數通過。
- **未完成／已知限制**：「同一登入方式最多一筆有效封禁」依現在時間判斷，無法寫成約束，要在封禁的寫入用例中上鎖後檢查；`bans.reason` 的長度上限尚未規定，做封禁功能時再定。
- **做了哪些小型決定（已寫進文件）**：
  - Tian 確認（design/02 §2、design/01 附錄、design/06）：角色代碼只能大寫英數字 1–8 碼；角色名稱與訪客暱稱都是 1–20 字元；解除封禁保留紀錄（`lifted_at`、`lifted_by`）；職業用外鍵綁 catalog；`kernel/level` 移到 1.3。
  - 一個帳號只能綁一個 Discord（`auth_identities_account_provider_uq`）；時間欄位不設資料庫預設值；只建外鍵與已知查詢需要的索引（design/02 §2）。
  - 尚無 store 的 schema，約束測試放 `db/migrations/<schema>_integration_test.go`（framework/13 §6、framework/14）。
- **下一步**：1.3 建立訪客 `POST /guest-sessions`（含 `platform/crypto`、`kernel/level`）。

## 2026-12-04 — 業務模組職責規範
- 分支／PR：develop，未開 PR。
- 完成：新增 module-boundaries，從 AGENTS.md 與 oneshort-architecture 引用，同步 ADR-DRAFT-14 與 framework。
- 未完成／已知限制：archcheck 仍採舊結構，同套件呼叫須人工審查。本機找不到 make，未執行完整檢查。
- 做了哪些小型決定：framework/03 §1.1 依不變量決定封裝邊界，允許簡單模組合併檔案。§2.1 依消費端需求決定介面。module-boundaries 補上 catalog、party 的判斷與驗證範例。
- 下一步：遷移 catalog 與 archcheck 時補允許及拒絕案例。本次未完成新的 roadmap 項目。

## 2026-12-04 — 同步模組設計與審查判準
- 分支／PR：develop，未開 PR。
- 完成：同步系統相依、模組結構、HTTP 契約、測試與 ADR。參照索引改列實際檔案。
- 未完成／已知限制：僅修改文件，未變更 CI 或執行階段。本機缺少 make。
- 做了哪些小型決定：framework/03 §1.2 以變更原因與必要封裝決定拆分，framework/08 §5 列出驗證方式。
- 下一步：遷移 catalog 與 archcheck 時核對契約及更新參照索引。

## 2026-12-04 — 補充交易結果、方法用途與錯誤歸屬
- 分支／PR：develop，未開 PR。
- 完成：同步架構、交易、HTTP、品質規範與專案 Skill，區分現行檢查和遷移目標。
- 未完成／已知限制：文件草案，尚未修改 Go 或 archcheck。本機缺少 make。
- 做了哪些小型決定：framework/03、04、13 規範接收者、組裝方法、選用 InTx、提交失敗回傳零值。ADR-DRAFT-14 改採各套件集中宣告錯誤，模組內禁止重碼。
- 下一步：遷移檢查器與 catalog，驗證交易結果及錯誤碼。

## 2026-12-04 — 依 ADR-DRAFT-14 重構 catalog、config、組裝根與 archcheck
- 分支／PR：develop，未 commit、未開 PR。
- 完成：
  - `internal/catalog` 改為單一套件：`catalog.go`（Module、型別、列表與跨模組查詢）、`seed.go`、`errors.go`、`http.go`、`sqlcgen/`；刪除 `api.go`、`module/`、`app/`、`app/ports/`、`domain/`、`store/`、`httpapi/` 與 `fakeStore`。每種參照資料只剩一個型別，HTTP 回應欄位仍在 `http.go` 另外定義。
  - JSON 讀取與解析移到 `db/catalog/seed.go`（`catalogdata.Load`），`SeedCatalog` 只接收 `catalog.Seed`。
  - `platform/config` 新增 `DBConfig`／`LoadDB`：`migrate`、`seed-catalog` 只需要 `APP_ENV`、`DB_URL`；`deploy-demo.yml` 移除 `REDIS_URL` 佔位值與 `METRICS_BEARER_TOKEN`。
  - `scripts/archcheck` 改為扁平規則：跨模組只能 import 主套件、`domain/` 純淨、業務模組只有 `http*.go` 可用 Gin（新增檔案級檢查）、錯誤只能宣告在 `errors.go`／`domain/errors.go` 且同模組不重碼；每條規則有允許與拒絕案例。`.golangci.yml` 的 `time.Now` 規則改套用到業務模組路徑。
  - **影響前端契約**：`GET /catalog/raid-targets?kind=<不合法值>` 由 400 `REQUEST_VALIDATION_FAILED`（`errors[].field=kind`）改為 400 `CATALOG_RAID_TARGET_KIND_INVALID`（Tian 2026-12-04 同意）。成功回應不變。
- 測試結果：sqlc 重新產生無差異；golangci-lint v2.15.0、archcheck、`go test ./...`、`go test -tags integration ./...`（Docker PostgreSQL 16 + Redis）全數通過；以刻意違規的暫存檔確認 archcheck 擋下 Gin、錯放錯誤宣告與重碼，forbidigo 擋下業務模組的 `time.Now`。空資料庫只設 `APP_ENV`、`DB_URL` 實跑 `migrate up` → `seed-catalog` 兩次，第二次變動 0 列；`api` 仍要求 `REDIS_URL`。
- 未完成／已知限制：本機沒有 cgo，整合測試未加 `-race`，由 CI 補跑；本機沒有 make，指令逐一執行。
- 做了哪些小型決定（已寫進文件）：跨模組查詢與列表共用同一組型別（`Map` 含 `GameMapID`、`SortOrder`），尚無消費端，design/06 §1 已更新；JSON 解析的錯誤是一般錯誤（CLI 邊界），資料內容錯誤仍是 `CATALOG_SEED_INVALID`。
- 下一步：1.3 建立訪客 `POST /guest-sessions`，以扁平結構建立 identity 模組。

## 2026-12-04 — 1.3 建立訪客 `POST /guest-sessions`
- 分支／PR：`feat/1.3-guest-sessions` → `develop`，尚未開 PR。
- 完成：
  - `internal/kernel/level`（1–200）、`internal/platform/crypto`（32 bytes token、SHA-256）、`apperr.Conflict`（409）。
  - `internal/identity` 扁平套件：`guest.go`（八步驟寫入用例，一個交易建立訪客帳號、主角色、session）、`policy.go`（`canCreateGuest`）、`domain.go`（暱稱、職業、等級檢查）、`errors.go`、`http.go`、`sqlcgen/`、`db/queries/identity/guest.sql`。
  - `POST /api/v3/guest-sessions`：public、限流 `guest_create`（IP）；成功回 201 `{account, character}`、session cookie（HttpOnly、Secure、SameSite=Lax、30 天）、`X-Oneshort-Session: changed`。已掛進 `APIRoutes()`（Tian 決定）。
  - **影響前端契約**：新增 `POST /guest-sessions`（request `{name, job_class_id, level}` 三欄必填；錯誤碼 `IDENTITY_PROFILE_INVALID`、`IDENTITY_ALREADY_AUTHENTICATED`）。
- 測試結果：golangci-lint v2.15.0、archcheck、`go test ./...`、`go test -tags integration ./...`（Docker PostgreSQL 16 + Redis）全數通過；sqlc 重新產生無差異。本機沒有 cgo，未加 `-race`。
- 未完成／已知限制：session 中介層（1.4）還沒有，所有請求都是匿名，HTTP 層的 409 等 1.4 再補測試（用例層已測）。
- 做了哪些小型決定（已寫進文件）：
  - Tian 確認：大廳訪客也必須填職業與等級（刻意變更 C50）；identity 採扁平套件、不建 `domain/` 與 `events.go`；並發測試只驗證同時建立互不影響，「唯一約束擋下競爭」延到 1.5。
  - 職業是否存在改由外鍵 `characters_job_class_id_fk` 判斷並轉成欄位錯誤，identity 不呼叫 catalog（design/01 §4、design/06 §1）。
  - 暱稱長度以原始輸入計，trim 後保存（framework/07 §3）。HTTP 測試打 IP 限流路由時，每次用不同的 `X-Forwarded-For`（framework/08 §3）。
- 下一步：1.4 session 中介層（`principal.Resolver`、`GET /me`、`POST /auth/logout`）。

## 2026-12-04 — 1.4 session 中介層
- 分支／PR：`feat/1.4-session-middleware` → `develop`，尚未 commit、尚未開 PR。
- 完成：
  - `internal/identity/session.go`：實作 `principal.Resolver`（`Resolve`、`Touch`）與 `Logout`；`session_cache.go` 每實例 LRU（10,000 筆、TTL 30 秒）；`query.go` 的 `GetMe`；SQL 在 `db/queries/identity/session.sql`、`me.sql`。
  - `principal.Resolver.Touch` 改回傳 `principal.Extension`（有沒有延展、cookie 要保留多久）。
  - `platform/httpx/session.go`：`Session` 中介層解析後延展，延展時以同一個 token 重設 cookie、不加 `X-Oneshort-Session`，延展失敗只記 warn log；cookie 寫入與清除（`SetSessionCookie`／`ClearSessionCookie`）從 identity 搬到這裡，屬性只定義一次。
  - `platform/realtime/control.go`：`rt:control` 的發布與訂閱，目前只有 `session.revoked`；`RunAPI` 訂閱並清 session 快取，重新訂閱時清空整個快取。
  - 組裝根：identity 成為 `Resolver`；`HTTPHandler` 沒有解析器時啟動失敗。
  - **影響前端契約**：新增 `GET /me`（`account{id,kind,is_admin}`、`character{id,code,name,job_class_id,level}|null`、`login_methods{pin,discord}`、`session{expires_at,absolute_expires_at}`）、`POST /auth/logout`（一律 204、清 cookie、`X-Oneshort-Session: changed`）。帶有效 session 呼叫 `POST /guest-sessions` 現在會收到 409 `IDENTITY_ALREADY_AUTHENTICATED`；session 延展時回應多一個 `Set-Cookie`。
- 測試結果：golangci-lint v2.15.0、archcheck、`go test ./...`、`go test -tags integration ./...`（Docker PostgreSQL 16 + Redis）全數通過；sqlc 重新產生無差異。本機沒有 cgo，未加 `-race`。
- 未完成／已知限制：訪客登出只寫 `guest_expired_at`，隊伍等模組的過期鉤子在 3.9；`account.sessions_invalidated`、`system.resync` 等有發布端時再加；多實例只在同一程序內用兩個模組模擬；帶 cookie 的請求在路由限流前就會查一次資料庫（design/02 §3）；CORS 對沒有 `Origin` 的寫入請求放行，與 framework/05 §6 不一致（既有行為，未在本次處理）。
- 複審：第一輪找到登出與並行請求的快取競態（已撤銷的 session 可能在清除後被寫回快取），改用快取版本（只在撤銷時遞增，`Touch` 沒延展到只移除該項目，避免連鎖作廢）修正並補測試；同輪修正登出時重複的 `Set-Cookie`、廣播改用不會被取消的 context、帳號已刪除時登出回 204，並在 framework/05 註明時間可能帶小數秒。
- 做了哪些小型決定（已寫進文件）：`/me` 的欄位結構（design/07）；只快取有效 session；登出以 cookie token 查找，已過期的 session 也撤銷，重複登出不再廣播（design/02 §3）；新增參照範例（framework/14）。
- 下一步：1.5 快速登入（註冊、登入、原地升級、PIN 節流、封禁檢查）。

## 2026-12-04 — CORS 拒絕沒有 Origin 的寫入請求
- 分支／PR：`feat/1.4-session-middleware`（併入 1.4 的 PR，獨立 commit），尚未開 PR。
- 完成：`httpx.CORS` 對沒有 `Origin` 的 POST／PUT／PATCH／DELETE 改回 403 `ACCESS_ORIGIN_REJECTED`，與 framework/05 §6、framework/07 §5 一致；新增 `TestUnsafeMethodsRequireOrigin`，讀 `APIRoutes()` 自動涵蓋所有寫入路由。
  - **影響前端契約**：沒有 `Origin` 的寫入請求由放行改為 403；瀏覽器前端的請求都帶 `Origin`，不受影響。
- 測試結果：golangci-lint、archcheck、`go test ./...`、`go test -tags integration ./...` 全數通過。
- 未完成／已知限制：伺服器對伺服器的路由（Telegram webhook）上線時，要以路由宣告例外（framework/07 §5）。
- 做了哪些小型決定（已寫進文件）：不預先建立 webhook 例外機制；Origin 檢查在 session 解析之前，被拒絕的請求不查資料庫。
- 下一步：輕量處理「帶 cookie 的請求在限流前查資料庫」（token 格式檢查、session 解析移到路由比對之後）。

## 2026-12-04 — 減少 session 解析在限流前的資料庫查詢
- 分支／PR：`feat/1.4-session-middleware`（併入 1.4 的 PR，獨立 commit），尚未開 PR。
- 完成：
  - `platform/crypto.ValidToken`：只接受 `NewToken` 的格式（43 字元 base64url、解碼後 32 bytes）；identity 的 `Resolve`、`Logout` 遇到格式不合的 token 不查資料庫。
  - session 解析從全域中介層改由 `httpx.Mount` 放進每個路由的處理鏈（session → 權限等級 → 限流 → handler），`MountOptions.Resolver` 必填；404、405 不再解析 session。`httpx.Session` 改為不匯出。
  - 沒有 API 欄位變更，不影響前端契約。
- 測試結果：golangci-lint、archcheck、`go test ./...`、`go test -tags integration ./...` 全數通過。
- 未完成／已知限制：格式正確的隨機 token 打已存在的路由仍會在限流前查一次唯一索引（design/02 §3）。
- 做了哪些小型決定（已寫進文件）：處理順序寫進 framework/07 §6 與 design/01 §7。
- 下一步：開 1.4 的 PR（含 catalog 列舉、CORS、本項三個額外 commit），之後進行 1.5 快速登入。

## 2026-12-06 — 1.5 快速登入

- **分支／PR**：`feat/1.5-quick-login` → `develop`，尚未開 PR。
- **完成**：
  - 平台元件：`platform/apperr` 新增 `RateLimited`、`RetryAfter`／`WithRetryAfter`；`platform/httpx` 由 `ErrorWriter` 統一輸出 `Retry-After`，並修正 `SetSessionCookie` 覆寫同一回應先前延展的 `oneshort_session` cookie 避免重複 `Set-Cookie`；`platform/crypto` 新增 `HashPIN`／`VerifyPIN`（`HMAC-SHA256(pepper, pin)` 轉 base64url 後接 `bcrypt`）；`platform/config` 新增必填 `PIN_PEPPER`（僅限完整服務 `Config`）與遮蔽輸出；`platform/observability` 新增 `identity_pin_failures_total` 與 `identity_pin_throttled_total{layer}`。
  - `internal/identity` 與 `db/queries/identity/quick_login.sql`：實作 `NormalizeCode`、`validatePIN`、`GetQuickLoginStatus`（`GET /api/v3/auth/quick-login/status`）與單一交易寫入用例 `QuickLogin`（`POST /api/v3/auth/quick-login`），涵蓋註冊、訪客原地升級（覆蓋資料、補代碼、撤銷舊訪客 session 防 session fixation）、登入／切換帳號、訪客合併（先刪除訪客帳號與撤銷訪客 session）、封禁檢查（命中時撤銷該帳號全部 session 並留存安全 warn log），以及 `auth_throttles` 三層 PIN 錯誤節流（`src_acct`、`src`、`global` 警戒）。
  - 補齊平台與 `identity` 單元測試（PIN 雜湊、正規化、policy、三層節流純函式）、整合測試（`internal/identity/quick_login_integration_test.go`）與 HTTP 端到端測試（`internal/app/identity_integration_test.go`）；同步更新 `design/02`、`design/08`、`framework/07`、`09`、`14`、`.env.example` 與 `roadmap`。
  - **影響前端契約**：新增 `GET /api/v3/auth/quick-login/status?code=`（200 `{code, status}`，其中 `status` 為 `AVAILABLE`｜`REQUIRES_PIN`｜`DISCORD_ONLY`）與 `POST /api/v3/auth/quick-login`（request `{code, pin, name?, job_class_id?, level?}`；200 `{account{id,kind,is_admin}, character{id,code,name,job_class_id,level}, guest_merge: null | {claimed,skipped,warnings}}`、設定 90 天會員 session cookie 與 `X-Oneshort-Session: changed`；錯誤碼 `IDENTITY_CODE_INVALID`、`IDENTITY_PIN_INVALID`、`IDENTITY_PROFILE_INVALID`、`IDENTITY_CODE_TAKEN`、`IDENTITY_DISCORD_ONLY`、`IDENTITY_INVALID_CREDENTIALS`、`IDENTITY_TOO_MANY_ATTEMPTS`、`IDENTITY_ACCOUNT_BANNED`、`IDENTITY_CHARACTER_UNAVAILABLE`）。
- **測試結果**：`go test -count=1 ./...` 單元測試全數通過、`go test -run=^$ -tags integration ./...` 與 `go vet -tags integration ./...` 編譯／檢查通過、`go run ./scripts/archcheck` 通過、`go build ./cmd/oneshort` 通過；`golangci-lint`（v2.15.0，以 `GOTOOLCHAIN=go1.27.4` 執行）除 Windows CRLF 既有檔 `1:1` 格式差異外 0 項程式碼 lint 問題，新增檔案通過 `gofumpt -d`。本機未啟動 Docker／PostgreSQL／Redis（且 `CGO_ENABLED=0`），實際資料庫與 Redis 整合測試（含 `-race`）與 `make check` 須於有資料庫／Docker 的本機環境或 CI 補跑。
- **未完成／已知限制**：
  - `QuickLogin` 訪客合併目前僅處理 `identity` 本身資料（刪除訪客帳號與撤銷 session，`guest_merge` 回傳空陣列）；`party`、`messaging`、`moderation` 的合併鉤子於對應階段補上。
  - Windows 本機無 `make`、Docker Desktop 未啟動，整合測試尚未實跑。
- **做了哪些小型決定（已寫進文件）**：
  - 2026-12-06 Tian 確認：PIN 雜湊採 `HMAC-SHA256(PIN_PEPPER, pin)` + `bcrypt`；`/auth/quick-login/status` 的 `status` 採全大寫（`AVAILABLE`／`REQUIRES_PIN`／`DISCORD_ONLY`），且不揭露角色是否已軟刪除，實際登入驗證 PIN 通過後才回 `IDENTITY_CHARACTER_UNAVAILABLE`（design/02 §4.2、design/08 §2）。
- **下一步**：開 1.5 的 PR（CI 驗證整合測試與 `-race`），之後進行 1.6 角色（`/me/characters`、`PATCH /me/session`、`PUT /me/pin`）。

## 2026-12-06 — 將 PIN 錯誤節流改為 Redis（ADR-DRAFT-15）

- **分支／PR**：`feat/1.5-quick-login` → `develop`（加在 1.5 的獨立 commit），尚未開 PR。
- **完成**：
  - 依 Tian 決定，將快速登入三層 PIN 錯誤節流由 PostgreSQL `identity.auth_throttles` 改為 Redis Lua + TTL（Redis 不可用時退回單機記憶體），並將設計取捨記錄為 [ADR-DRAFT-15](../adr/ADR-DRAFT-15-redis-pin-throttling.md)。
  - 新增 migration `20261206030000_drop_identity_auth_throttles.sql` 移除 `identity.auth_throttles`（附完整 Up／Down），更新 `db/migrations/identity_integration_test.go` 與 `db/queries/identity/quick_login.sql` 並重跑 `sqlc generate`。
  - 重寫 `internal/identity/throttle.go`（`pinThrottle`：Redis `MGET`／`pinFailureScript` Lua／`DEL`，失敗退回單機記憶體並定期清理）；更新 `identity.go`、`wiring.go` 與 `quick_login.go`（節流檢查與 PIN 驗證移到交易外，錯誤嘗試不開資料庫寫入交易；交易內僅在並發變更 PIN 時重驗）。
  - 補齊 `throttle_test.go` 單機記憶體測試與 `throttle_integration_test.go`（Redis TTL、成功只清除 `src_acct`、清空僅重置計數、Redis 斷線退回記憶體、多實例並發）；同步更新 `design/02`、`framework/06`、`07`、`12`、`14`、`adr/README.md` 與 `ratelimit.go` 註解。
- **測試結果**：`go test -count=1 ./...` 單元測試全數通過、`go test -run=^$ -tags integration ./...` 與 `go vet -tags integration ./...` 通過、`go run ./scripts/archcheck` 通過、`go build ./cmd/oneshort` 通過；`golangci-lint`（v2.15.0，以 `GOTOOLCHAIN=go1.27.4` 執行）除 Windows CRLF 既有檔 `1:1` 格式差異外 0 項程式碼 lint 問題，異動與新增檔案通過 `gofumpt -d`。本機未啟動 Docker／PostgreSQL／Redis（且 `CGO_ENABLED=0`），實際資料庫與 Redis 整合測試（含 `-race`）須於有服務環境或 CI 補跑。
- **未完成／已知限制**：本機未啟動 Docker／PostgreSQL／Redis（且 `CGO_ENABLED=0`），整合測試與 `-race` 須於有資料庫／Redis 的本機環境或 CI 補跑。
- **做了哪些小型決定（已寫進文件）**：Redis key 前綴採 `pin_throttle:`（`src:`、`src_acct:`、`global`），以注入的 `clock.Now().UnixMilli()` 計算 TTL 與鎖定到期，不使用 Redis `TIME`（ADR-DRAFT-15、design/02 §4.2）。
- **下一步**：開 1.5 的 PR，之後進行 1.6 角色。

## 2026-12-06 — 1.5 快速登入：code review 與資安審查修正

- **分支／PR**：`feat/1.5-quick-login` → `develop`，與 1.5 同一個 PR。
- **完成**：
  - 修正封禁帳號登入回 200 空結果（變數遮蔽）。
  - PIN 節流改為驗證前預扣、通過後退回；記憶體鎖定優先於 Redis；註冊撞號回 `IDENTITY_CODE_TAKEN`；PIN 雜湊與角色資料檢查移到交易外。
  - `Deps.PINThrottlePrefix` 讓整合測試隔離節流 key；移除未使用的 `GuestMergeReason` 常數、`newProfile`、`throttleIPKey`（改用 `httpx.ClientKey`）。
  - 同步 `design/01`、`design/02` §4.2、ADR-DRAFT-15、`framework/10`（補 `PIN_PEPPER`）。
- **測試結果**：本機首次以 Docker 的 PostgreSQL、Redis 實跑整合測試。完整 `go test -tags integration ./...` 最後三輪只有 `TestSecurityHeadersOnEveryResponse` 失敗（本機 AdGuard 改寫 CSP 標頭，修正前就失敗，這次不處理）。其後只改測試檔尾空行與文件，依 Tian 指示不再跑 Redis 測試，重跑單元測試與不需 Redis 的整合測試通過。`archcheck`、golangci-lint v2.15.0（LF 副本）、`go vet` 通過；`sqlc generate` 只有行尾差異。
- **未完成／已知限制**：
  - 複審後追加：退回預扣時比對計數視窗、改用 defer 退回、記憶體鎖測試改為在 Redis 恢復後斷言。這批改動已對真的 Redis 重跑：`PINThrottle` 全部通過，完整整合測試連續三輪只有 `TestSecurityHeadersOnEveryResponse` 失敗。Lua 腳本「換視窗不退回」的分支只有記憶體版有測試，Redis 版沒有測試覆蓋。
  - `-race` 未跑（本機 `CGO_ENABLED=0`）。
  - `platform/ratelimit`、`platform/realtime` 在本機並行跑完整測試時曾數輪連 Redis 逾時（依序跑與最後三輪通過），原因未確認。
  - 合併到 `demo` 前要先在 Render 設定 `PIN_PEPPER`。
- **做了哪些小型決定（已寫進文件）**：預扣與退回規則（design/02 §4.2、ADR-DRAFT-15）。
- **下一步**：確認 CI（含 `-race`）後開 1.5 的 PR。

## 2026-12-06 — 1.6 角色

- **分支／PR**：`feat/1.6-characters` → `develop`，尚未開 PR。
- **完成**：
  - `platform/realtime`：`rt:control` 新增 `account.sessions_invalidated`（`ControlAccountSessionsInvalidated`、`PublishAccountSessionsInvalidated`、`ControlHandlers.AccountSessionsInvalidated`、`omitzero` 省略零值 UUID），組裝根 `RunAPI` 接上 `Identity.ForgetAccountSessions`。
  - `internal/identity` 與 `db/queries/identity/character.sql`：新增 `sessionCache.forgetAccount`（依 `byAccount` 移除該帳號全部快取項目並遞增版本號）、`ListMyCharacters`、`CreateCharacter`、`UpdateCharacter`（無實際變更時略過寫入）、`DeleteCharacter`、`SwitchSessionCharacter`、`UpdatePIN`，並新增錯誤碼 `IDENTITY_CHARACTER_NOT_FOUND`、`IDENTITY_PRIMARY_CHARACTER_PROTECTED`；`http.go` 與 `http_characters.go` 註冊並實作 6 條端點。
  - 補齊單元測試（`domain_test.go` 的 `validateCharacterPatch` 與角色／PIN policy 表格測試、`session_cache_test.go` 的 `forgetAccount`、`control_test.go` 的零值欄位省略）、整合測試（`character_integration_test.go`、`control_integration_test.go`）與 HTTP 端到端測試（`internal/app/identity_integration_test.go`）；同步更新 `design/02`、`framework/14` 與 `roadmap`。
  - **影響前端契約**：新增 6 條端點（既有 `design/07` 路徑清單一致）：
    - `GET /api/v3/me/characters`（`session`，200 `{items: [{id, code, name, job_class_id, level, is_primary, is_active, created_at, updated_at}], next_cursor: null}`）
    - `POST /api/v3/me/characters`（`member`，request `{code, name, job_class_id, level}` 必填，201 角色物件）
    - `PATCH /api/v3/me/characters/{characterId}`（`session`，request 三態可選 `{name?, code?, job_class_id?, level?, is_active?}`，訪客僅能改 `name`/`job_class_id`/`level`，200 角色物件）
    - `DELETE /api/v3/me/characters/{characterId}`（`member`，204）
    - `PATCH /api/v3/me/session`（`session`，request `{current_character_id}`，200 `{character}`，不換發 cookie 與 `X-Oneshort-Session`）
    - `PUT /api/v3/me/pin`（`member`，request `{pin}`，204，保留現有 session）
    - 新增錯誤碼：`IDENTITY_CHARACTER_NOT_FOUND`（404）、`IDENTITY_PRIMARY_CHARACTER_PROTECTED`（409）。
- **測試結果**：`go run ./scripts/archcheck` 通過、`go vet -tags integration ./...` 通過、`go test -count=1 ./...` 單元測試全數通過、`go test -run=^$ -tags integration ./...` 整合測試編譯通過、`golangci-lint run --new-from-rev=develop ./...` 0 issues、`go build` 通過。本機未啟動 Docker／PostgreSQL／Redis（且 `CGO_ENABLED=0`），實際資料庫／Redis 整合測試（含 `-race` 與 `ListCharactersByAccount` 的 `EXPLAIN`）須於有服務環境或 CI 補跑。
- **未完成／已知限制**：
  - `character.updated` 即時事件依 roadmap 留待 2.6 補接。
  - 本機無 PostgreSQL／Redis，整合測試與 `-race` 待 CI 實跑驗證。
- **做了哪些小型決定（已寫進文件）**：
  - 2026-12-06 Tian 確認：`PUT /me/pin` 不要求驗證舊 PIN，已登入會員直接設定或覆蓋並保留現有 session；`POST /me/characters` 建立時 `code` 必填、`PATCH /me/characters/{characterId}` 不允許將 `code` 設為 `null`（design/02 §7）。
  - 重新啟用已停用角色維持 `is_primary=false`，由 `PATCH /me/session` 統一切換主角色；停用最後一個啟用角色會清空該帳號未撤銷 session 的 `current_character_id` 並廣播 `account.sessions_invalidated`（design/02 §3、§7）。
- **下一步**：檢視變更、commit 並開 1.6 的 PR（由 CI 驗證整合測試與 `-race`），之後進行 1.7 Discord。

## 2026-12-06 — 1.7 Discord

- **分支／PR**：`feat/1.7-discord` → `develop`。
- **完成**：
  - 平台元件：`platform/apperr` 新增 `KindUnavailable`／`Unavailable`（503）；`platform/config` 新增必填環境變數 `DISCORD_CLIENT_ID`、`DISCORD_CLIENT_SECRET`（`LogValue`/`String` 遮蔽機密）與各環境 `Discord.RedirectURL`（`http://localhost:3000/auth/discord/callback`、`https://oneshort-demo.tian1224.com/auth/discord/callback`、`https://oneshort.tian1224.com/auth/discord/callback`）；同步更新 `.env.example`。
  - `internal/identity/discord`：實作 Discord OAuth2 HTTP 轉接器（`HTTPClient`，`AuthorizeURL` 與 `ExchangeAndIdentify`）、執行緒安全手寫測試替身 `Fake` 與 `httptest.Server` 單元測試（驗證錯誤不洩漏憑證）。
  - `internal/identity` 與 `db/queries/identity/discord.sql`、`quick_login.sql`：實作簽章 `HttpOnly` OAuth state cookie + PKCE S256 + Redis／記憶體防重放（`oauth_state.go`）、`AuthorizeDiscord`、`CompleteDiscordLogin`（新會員、既存會員登入／切換、未過期訪客原地升級、訪客合併含收養訪客角色）、`LinkDiscord`（直接綁定、冪等重綁、衝突回傳 `MergePreview` 並核發 5 分鐘一次性 `merge_intents` token）、`UnlinkDiscord`（需保留 PIN 與至少一個啟用中的有代碼角色）、`ConfirmAccountMerge`（單一交易消費憑證、重驗封禁、搬移角色與 Discord、標記 `merged_into` 並清除來源 PIN、撤銷來源 session 與目前裝置舊 session 並換發新 cookie），並補齊錯誤碼、`domain.go`／`policy.go` 表格測試、`discord_integration_test.go` 及 `internal/app/identity_integration_test.go`（含 Phase 1 全流程端到端測試）。
  - 組裝根：`internal/app/wiring.go` 接上 `discord.HTTPClient`（測試可由 `Platform.Discord` 注入 `discord.Fake`）。
  - **影響前端契約**：新增 5 條端點（既有 `design/07` 路徑清單一致）：
    - `GET /api/v3/auth/discord/authorize?intent=login|link`（`public`，`link` 需會員，200 `{authorize_url}`，寫入 `oneshort_discord_oauth` 短效 `HttpOnly` cookie）
    - `GET /api/v3/auth/discord/callback?code=&state=`（`public`，`login` 限流，200 `{account, character, guest_merge}`，設定 `oneshort_session` cookie 與 `X-Oneshort-Session: changed`、清除 OAuth cookie）
    - `POST /api/v3/me/identities/discord`（`member`，request `{code, state}`；200 `{login_methods: {pin, discord}}`；帳號衝突回 409 RFC 9457 `application/problem+json` 擴充 `merge_preview`，無阻擋為 `IDENTITY_MERGE_REQUIRED` 含 5 分鐘 `merge_token`，有阻擋為 `IDENTITY_MERGE_BLOCKED` 且 `merge_token: null`）
    - `DELETE /api/v3/me/identities/discord`（`member`，204）
    - `POST /api/v3/me/account-merges`（`member`，request `{merge_token}`，200 `{account, character, login_methods}`，設定新 `oneshort_session` cookie 與 `X-Oneshort-Session: changed`）
    - 新增錯誤碼：`IDENTITY_OAUTH_INTENT_INVALID`（400）、`IDENTITY_OAUTH_STATE_INVALID`（400）、`IDENTITY_OAUTH_FAILED`（400）、`IDENTITY_DISCORD_UNAVAILABLE`（503）、`IDENTITY_DISCORD_ALREADY_LINKED`（409）、`IDENTITY_MERGE_REQUIRED`（409）、`IDENTITY_MERGE_BLOCKED`（409）、`IDENTITY_MERGE_TOKEN_INVALID`（400）、`IDENTITY_LAST_LOGIN_METHOD`（409）。
- **測試結果**：`sqlc generate`、`go run ./scripts/archcheck`（`ok`）、`golangci-lint run --new-from-rev=develop ./...`（`0 issues`）、`go vet -tags integration ./...`、`go test -count=1 ./...` 單元測試與 `go build ./cmd/oneshort` 全數通過。透過本機 Kiri Docker 建立一次性 PostgreSQL 16 與 Redis 7 環境實跑整合測試：`go test -count=1 -tags integration ./...` 中除 `internal/app` 的 `TestSecurityHeadersOnEveryResponse` 因本機 AdGuard 改寫 CSP 標頭失敗外，其餘套件（`db/catalog`、`db/migrations`、`internal/catalog`、`internal/identity`、`internal/identity/discord`、`internal/platform/*` 等）與 `internal/app` 其餘測試（含 `TestUnsafeMethodsRequireOrigin`、`TestDiscordAPI_AuthorizeCallbackAndRateLimit`、`TestPhase1Flow_GuestUpgradeLogoutLoginMergeAndUnlink`）全數通過；測試後已移除所有一次性容器、volume 與網路。本機 `CGO_ENABLED=0` 無 `gcc`，`-race` 待 CI 補跑驗證。
- **未完成／已知限制**：
  - `ConfirmAccountMerge` 目前依 roadmap 僅處理 `identity` 本身資料；其餘模組（`party`、`guild`、`messaging`、`moderation`）的 `MergeParticipant` 合併鉤子留待對應 Phase 與 7.1 補齊。
  - 本機 `CGO_ENABLED=0` 無 `gcc`，`-race` 與未經 AdGuard 干擾的 `TestSecurityHeadersOnEveryResponse` 待 CI 驗證。
  - 合併至 `demo` 前需於 Render 環境變數設定 `DISCORD_CLIENT_ID` 與 `DISCORD_CLIENT_SECRET`，並於 Discord 開發者後台登記前端 callback URI。
- **做了哪些小型決定（已寫進文件）**：
  - 2026-12-06 Tian 確認：採方案 A，Discord OAuth `RedirectURL` 指向前端 `/auth/discord/callback`，由前端以 `fetch` 呼叫後端 `GET /auth/discord/callback`（登入）或 `POST /me/identities/discord`（綁定）取得 JSON；`DISCORD_CLIENT_ID` 與 `DISCORD_CLIENT_SECRET` 皆為必填環境變數；綁定衝突 409 沿用 RFC 9457 `application/problem+json` 並擴充 `merge_preview`（`design/02`、`design/08`、`framework/09`、`10`、`14`）。
- **下一步**：開 1.7 的 PR（由 CI 驗證整合測試與 `-race`），之後進行 1.8 排程清理。


## 2026-12-07 — 1.8 排程清理

- **分支／PR**：`feat/1.8-cleanup-jobs` → `develop`。
- **完成**：
  - `internal/kernel/gamecalendar`：依 YAGNI 建立最小版遊戲時區套件，提供固定 `Asia/Taipei` 的 `Timezone`、`Location`（內嵌 `time/tzdata` 確保 Windows 與 distroless 容器皆可載入）與單元測試；週期與 336 時段留待 5.4。
  - migration `20261206163000_identity_cleanup_indexes.sql`（含完整 `Down`）：建立清理查詢所需的 5 個索引（`accounts_active_guests_idx`、`accounts_expired_guests_idx`、`sessions_expires_at_idx`、`sessions_revoked_at_idx`、`merge_intents_expires_at_idx`）。
  - `db/queries/identity/cleanup.sql` 與 `sqlcgen`、`internal/identity/cleanup.go` 與 `jobs.go`：實作 `ExpireInactiveGuests`（`identity.guest-expiry`，每 5 分鐘以主鍵游標分批、每筆獨立交易 `FOR UPDATE SKIP LOCKED` 鎖定並重驗無有效 session 後標記過期）、`PurgeExpiredGuests`（`identity.guest-purge`，每小時刪除已標記過期的訪客帳號）、`PurgeInactiveSessions`（`identity.session-purge`，每日 04:00 遊戲時區、24 小時內補跑／重試，分批刪除已過期或已撤銷超過 7 天的 session）與 `CleanupExpiredMergeIntents`（`identity.auth-cleanup`，每小時分批刪除 `expires_at <= now` 的過期合併憑證）；並於 `internal/app/wiring.go` 的 `Container.Jobs()` 註冊 `c.Identity.Jobs()`。
  - 測試與文件：新增 `jobs_test.go`、`cleanup_integration_test.go`（涵蓋邊界條件、跨 100 筆游標分頁、冪等性與 `FOR UPDATE SKIP LOCKED`）與 `app_integration_test.go` 的 `TestContainer_JobsRegisterAndExecuteInScheduler`；同步更新 `design/02`、`framework/14` 與 `roadmap`。
  - **不影響前端契約**：本次無新增或修改 HTTP 端點、請求／回應欄位、錯誤碼或即時事件。
- **測試結果**：`sqlc generate` 無額外差異、`go run ./scripts/archcheck`（`ok`）、`golangci-lint run --new-from-rev=develop ./...`（`0 issues`）、`go vet -tags integration ./...`、`go test -count=1 ./...` 單元測試與 `go build ./cmd/oneshort` 全數通過。透過 Kiri Docker 建立一次性 PostgreSQL 16 與 Redis 7 環境實跑整合測試：`db/migrations`（含 `TestMigrator_DownAndUpAgain`）、`internal/identity`、`internal/identity/discord`、`internal/platform/scheduler`、`db/catalog`、`internal/catalog` 與 `internal/platform/*` 全數通過；`internal/app` 除既有環境干擾的 `TestSecurityHeadersOnEveryResponse`（本機 AdGuard 改寫 CSP）外其餘測試（含 `TestContainer_JobsRegisterAndExecuteInScheduler`）全數通過；於 5,000 筆資料對 5 條清理 SQL 執行 `EXPLAIN (COSTS OFF)` 確認皆命中對應索引；測試後已清除容器與網路。本機 `CGO_ENABLED=0` 無 `gcc`，`-race` 待 CI 補跑驗證。
- **未完成／已知限制**：
  - `guest-expiry` 與 `guest-purge` 目前僅處理 `identity` 本身資料；隊伍過期移出、關閉與 72 小時清除條件的 `GuestLifecycleHook` 依 roadmap 留待 3.9 補接。
  - 本機 `CGO_ENABLED=0` 無 `gcc`，`-race` 與未經 AdGuard 干擾的 `TestSecurityHeadersOnEveryResponse` 待 CI 驗證。
- **做了哪些小型決定（已寫進文件）**：
  - 將 `framework/06 §4.3` 已登記的 `identity.auth-cleanup` 一併納入 1.8 實作，並於 1.8 先建立只含 `Timezone`/`Location` 的最小版 `kernel/gamecalendar`（`roadmap.md`、`framework/14`）。
  - `identity.session-purge` 刪除已過期或已撤銷超過 7 天的 session，避免與訪客過期／登出競態並保留短期除錯紀錄；`CatchUp` 設為 24 小時內補跑（`design/02 §3`）。
- **下一步**：開 1.8 的 PR（由 CI 驗證整合測試與 `-race`），之後進行 1.9（`POST /dev/sessions` 與 `oneshort seed`）。


## 2026-12-07 — 1.9 開發端點與示範資料（Phase 1 完成）

- **分支／PR**：`feat/1.9-dev-and-seed` → `develop`。
- **完成**：
  - `internal/platform/config`：新增 `SeedConfig` 與 `LoadSeed()`，只驗證 `APP_ENV`（限定 `local`／`demo`，`production` 一律拒絕）、`DB_URL` 與 `PIN_PEPPER`，實作機密遮蔽並補齊單元測試。
  - `internal/identity` 與 `db/queries/identity/dev.sql`、`seed.sql`：
    - `CreateDevSession`（`dev.go`）與 `DevRoutes`（`http_dev.go`）：實作 `POST /api/v3/dev/sessions`（`AccessPublic`，預設 `write` 限流），免 PIN 登入既有帳號或自動建立新會員與主角色，支援 `is_admin` 設定與切換並廣播 `account.sessions_invalidated`、撤銷呼叫端舊 session（訪客同步標記 `guest_expired_at`）並廣播、檢查封禁與軟刪除，組裝根僅於 `APP_ENV=local` 掛載且 `identity.Module` 內另以 `AllowDevSessions` 防護。
    - `SeedDemo`（`seed.go`）與 `DefaultDemoAccounts`：在單一交易內冪等建立三種身分示範帳號與角色——管理員（`ADMIN01`，`is_admin=true`，PIN `1234`）、一般會員（雙角色 `DEMO01`／`DEMO01B`，`is_admin=false`，PIN `1234`）與訪客（無 PIN、無角色代碼，僅於首次建立帳號時附帶 24 小時有效 session，避免立刻被 `identity.guest-expiry` 標記過期）；會員代碼已被占用時整組略過、缺少職業時提示先執行 `oneshort seed-catalog`。
  - `internal/app` 與 `.github/workflows/deploy-demo.yml`：組裝根依 `AppEnv.IsLocal()` 接上 `AllowDevSessions` 與 `DevRoutes()`；`commands.go` 新增 `oneshort seed` 子指令；`deploy-demo.yml` 在 `seed-catalog` 後加入 `1c. Seed demo data (oneshort seed)`。
  - 測試與文件：補齊 `domain_test.go` 單元測試、`dev_integration_test.go`、`seed_integration_test.go` 與 `internal/app/identity_integration_test.go`（`APP_ENV=demo`/`production` 下 `POST /dev/sessions` 回 404、`local` 端到端與 CORS Origin 檢查、`oneshort seed` CLI 於 `local`/`demo`/`production` 行為）；同步更新 `design/02`、`framework/09`、`10`、`14`、`roadmap.md`。
  - **影響前端契約**：僅本機（`APP_ENV=local`）新增 `POST /api/v3/dev/sessions`（request `{code, name?, job_class_id?, level?, is_admin?}`，200 `{account{id,kind,is_admin}, character{id,code,name,job_class_id,level}}`，設定會員 session cookie 與 `X-Oneshort-Session: changed`）；`demo` 與 `production` 不掛載此路由（404）。
- **測試結果**：`sqlc generate` 無額外差異、`go run ./scripts/archcheck`（`ok`）、`golangci-lint run --new-from-rev=develop ./...`（`0 issues`）、`go vet -tags integration ./...`、`go test -count=1 ./...` 單元測試與 `go build ./cmd/oneshort` 全數通過。透過 Kiri Docker 建立一次性 PostgreSQL 16 與 Redis 7 環境以 `-p 1` 實跑 `go test -count=1 -tags integration ./...`：`db/catalog`、`db/migrations`、`internal/catalog`、`internal/identity`、`internal/identity/discord`、`internal/platform/*`、`internal/testkit`、`scripts/archcheck` 全數通過；`internal/app` 除既有環境干擾的 `TestSecurityHeadersOnEveryResponse`（本機 AdGuard 改寫 CSP）外其餘測試（含 `TestDevSessionsAPI_*`、`TestSeedCLI_*`、`TestPhase1Flow_*`）全數通過；測試後已移除所有一次性容器。本機 `CGO_ENABLED=0` 無 `gcc`，`-race` 與未經 AdGuard 干擾的 `TestSecurityHeadersOnEveryResponse` 待 CI 驗證。
- **未完成／已知限制**：
  - 合併至 `demo` 前需於 GitHub `demo` environment secrets 補上 `PIN_PEPPER`（與 Render 上的 `PIN_PEPPER` 相同），否則 `deploy-demo.yml` 的 `1c. Seed demo data` 會因缺少 `PIN_PEPPER` 失敗。
  - 本機 `CGO_ENABLED=0` 無 `gcc`，`-race` 待 CI 補跑驗證。
- **做了哪些小型決定（已寫進文件）**：
  - 2026-12-07 Tian 確認：`POST /dev/sessions` 支援不存在時自動建立測試帳號與設定 `is_admin`；`oneshort seed` 於 `local` 與 `demo` 皆建立管理員、一般會員與訪客三種身分（訪客僅首次建立時寫入 24 小時有效 session，取代原 `framework/10 §2.3` 不建管理員規範），並於 `deploy-demo.yml` 自動執行；`LoadSeed` 獨立於 `LoadDB`／`Load`，只驗證 `APP_ENV`、`DB_URL` 與 `PIN_PEPPER`。
- **下一步**：檢視變更並開 1.9 的 PR（CI 驗證整合測試與 `-race`），之後進入 Phase 2 項目 2.1（`platform/outbox`）。


## 2026-12-07 — 全專案 Code Review 補強（資安、交易、記憶體上限與規範同步）

- **分支／PR**：`fix/code-review-hardening` → `develop`。
- **完成**：
  - 資安與交易：`UnlinkDiscord` 交易內補上封禁檢查並撤銷遭封禁帳號所有 session（附濫用整合測試）；`db.Runner.once` 改用 `committed` 旗標與 5 秒回滾逾時防止 panic 洩漏交易（附整合測試）；`httpx.Mount` 對 `AccessPublic && ByIP` 路由先限流再解析 session，並以有界 LRU `invalidSessionGuard` 防護隨機無效 cookie 洪水直打資料庫。
  - 穩定性與工具鏈：`oauthStateGuard`、`ratelimit/memory`、`pinThrottle.mem` 補齊容量上限與節流清理；`RunWorker`／`RunAll` 連動取消與 `startWatchers` 關閉等待；`scheduler` 補齊 leader ping／close／finish 5 秒逾時與 `PrevFire` 零值保護；新增 `20261207034000_identity_merge_intents_indexes.sql`；`Makefile` 釘選 `sqlc@v1.31.1` 並修正 `db-start`/`db-stop`；`deploy/compose.yaml` 補 Redis `cap_drop: [ALL]` 與 healthcheck；強化 `scripts/archcheck` 的 SQL 大小寫／引號／區塊註解、import alias 與業務模組錯誤碼前綴檢查；修正 `GetMe` 快取清除、`ConfirmAccountMerge` 清理目標帳號憑證、`discord.HTTPClient` 禁自動 redirect 與 400 分類、`BindJSON` 中文型別訊息、`CORS` `Vary: Origin`、`catalogdata` `DisallowUnknownFields`、`deploy-demo.yml` curl 逾時。
  - 規範同步：將重複出現的系統性問題沉澱至 `.github/security-review/custom-scan.txt`、`docs/framework/04`、`docs/framework/13`、`oneshort-architecture` skill，並同步 `docs/design/02` 的 `LockGuestForExpiry` 敘述。
  - **不影響前端契約**：無新增或修改 API 路徑與欄位結構。
- **測試結果**：`sqlc@v1.31.1 generate` 無差異、`go run ./scripts/archcheck`（`ok`）、`go vet -tags integration ./...`、`go test -count=1 ./...`、`go test -run=^$ -tags integration ./...` 與 `go build ./cmd/oneshort` 全數通過；需真實 PostgreSQL／Redis 的整合測試與 `-race` 由 CI 補跑驗證。
- **下一步**：合併本 PR 後進入 Phase 2 項目 2.1（`platform/outbox`）。


## 2026-12-07 — 2.1 platform/outbox

- **分支／PR**：`feat/2.1-outbox` → `develop`，尚未開 PR。
- **完成**：
  - migration `20261207053000_platform_outbox.sql`：建立 `platform.outbox_events`（具名約束 `_pk`／`_ck`，禁止同時設定 `published_at` 與 `failed_at`）、待派送部分索引 `outbox_events_pending_idx` 與保留清除部分索引 `outbox_events_finished_idx`（`COALESCE(published_at, failed_at)`）。
  - `db/queries/platform/outbox.sql` 與 `sqlc.yaml`：拆分 `platform/scheduler` 與 `platform/outbox` 各自的 sqlc 輸出，產生 `internal/platform/outbox/sqlcgen`。
  - `internal/platform/scheduler`：新增常駐工作類型 `Job.Continuous`（與 `Every`、`Cron` 三擇一），成為 leader 後持續執行、異常返回或 panic 時記錄錯誤指標並退避重啟、失去 leader 或關機時隨 context 取消安全結束。
  - `internal/platform/realtime`：新增 `event.go`（`EventsChannel`、`EventSubscriptionRevoked`、`Event`、`WireEvent`）並在 `control.go` 補齊 `ControlSystemResync`（`PublishSystemResync`、`MarshalControl`、`ControlHandlers.SystemResync`）。
  - `internal/platform/observability`：新增 `outbox_unpublished`、`outbox_oldest_unpublished_seconds`、`outbox_failed_total` 三個 Prometheus 指標與對應更新方法。
  - `internal/platform/outbox`：實作 `Writer.Enqueue`（交易內批次寫入並 `pg_notify('outbox', '')`）、`Dispatcher`（獨立連線 `LISTEN outbox` + 1 秒輪詢、無鎖批次讀取、交易外 Redis pipeline 依 `id` 順序發布、單一短交易回寫狀態、超過 2 分鐘的一般積壓事件先成功發布 `system.resync` 再標記 `failed_at`、`subscription.revoked` 不受過期丟棄限制、定期更新 pending 指標並於失去 leader 時歸零）與 `Jobs()`（`platform.outbox-dispatch` 常駐工作與 `platform.outbox-retention` 每日 04:15 遊戲時區分批清除 3 天前已完成事件）。
  - `internal/app/wiring.go`：組裝根建立 `Outbox` 與 `OutboxDispatcher`，並於 `Container.Jobs()` 註冊兩個 outbox 排程工作。
  - 測試與文件：補齊 `outbox_test.go`、`outbox_integration_test.go`、`scheduler_test.go`、`scheduler_integration_test.go`、`control_test.go`、`control_integration_test.go` 與 `app_integration_test.go`；同步更新 `design/05`（修正為無鎖讀取）、`framework/06`、`framework/14` 與 `roadmap.md`。
  - **不影響前端契約**：本次僅建立後端平台元件，無新增或修改 HTTP 端點與外部 WebSocket 介面。
- **測試結果**：`sqlc@v1.31.1 generate` 無差異、`golangci-lint run --new-from-rev=develop ./...`（`0 issues`）、`go run ./scripts/archcheck`（`ok`）、`go test -count=1 ./...` 單元測試全數通過、`go vet -tags integration ./...` 與 `go test -run=^$ -tags integration ./...` 編譯／檢查全數通過。本機未啟動 Docker／PostgreSQL／Redis（且無 `make`），需真實 PostgreSQL／Redis 的整合測試與 `-race` 待有服務環境或 CI 補跑驗證。
- **未完成／已知限制**：
  - 本機未啟動 PostgreSQL／Redis，整合測試尚未實跑（待本機啟動資料庫／Redis 或 CI 驗證）。
- **做了哪些小型決定（已寫進文件）**：
  - 補上保留清除部分索引 `outbox_events_finished_idx`，讓每日 04:15（遊戲時區，錯開 04:00 `identity.session-purge`）的 `platform.outbox-retention` 分批刪除能命中索引（`framework/06 §2.1、§4.3`）。
  - 過期積壓事件先確認 `rt:control` 的 `system.resync` 發布成功才標記 `failed_at`；Redis 斷線時保留在 pending 並遞增 `attempts`／`last_error`，避免過早清空 pending 指標與遺漏 `system.resync`。
- **下一步**：確認整合測試與資安審查後 commit／開 2.1 的 PR，接著進入 Phase 2 項目 2.2（`platform/realtime` WebSocket gateway）。


## 2026-12-07 — 2.2 platform/realtime

- **分支／PR**：`feat/2.2-realtime` → `develop`，尚未開 PR。
- **完成**：
  - 依賴：新增 `github.com/coder/websocket` v1.8.15（依 `framework/01`）。
  - `internal/platform/db`：新增 `db.AfterCommit(ctx, fn)`，在讀寫交易 `Commit` 成功後才脫離交易 context 依序執行回呼；交易回滾或重試時自動丟棄，交易外呼叫回傳 `db.ErrNotInTx`。
  - `internal/platform/observability` 與 `internal/platform/apperr`：新增 `ws_connections`、`ws_closed_total{code}`、`ws_send_buffer_full_total`、`realtime_direct_publish_failed_total` 指標與 `CodeAccessForbidden`／`ErrForbidden`。
  - `internal/platform/realtime`：
    - `event.go`：補齊房間名稱輔助函式（`broadcast`、`lobby`、`parties:public`、`account:{id}`、`party:{id}`、`party:{id}:chat`、`guild:{id}`、`guild:{id}:officers`）、`EventSystemResync`、`SubscriptionRevoked`（支援 `room`、`rooms`、`room_prefixes` 單一與範圍撤銷）與 `RevokeSubscriptions`。
    - `publisher.go`：實作 `Publisher.PublishDirect`（禁止在交易內呼叫，失敗只記 log 與指標），供系統訊息、聊天快速通道與撤銷快速通道使用。
    - `conn_limit.go`：跨實例同時連線數限制（每帳號上限 10、匿名同 IP 上限 50），採 Redis ZSET 搭配連線租約與心跳續租避免實例異常終止造成計數洩漏，Redis 不可用時自動退回有界單機記憶體計數器。
    - `gateway.go`：實作 `coder/websocket` Gateway（Origin 白名單、`oneshort_session` 解析、自動訂閱 `broadcast` 與 `account:{id}`、`RoomAuthorizer`、`ClientOpHandler` 含 session 檢查與限流、30 秒 ping / 60 秒 pong 並呼叫 `Resolver.Touch` 與 `PresenceTracker.Renew`、單連線 8 KiB frame 上限與 256 送出緩衝背壓 4429、`CloseSession` 4401、`subscription.revoked` 先同步移除私密訂閱再僅轉送給目標帳號、`HandleResync` 收回私密訂閱／清 session 快取／限流並發重驗 session／送 `system.resync`、`Close` 1001 優雅關閉）。
  - `internal/platform/outbox` 與 `internal/app`：`outbox.WithDirectPublisher` 在寫入 `subscription.revoked` 時自動透過 `db.AfterCommit` 走撤銷快速通道；組裝根建立 `Publisher` 與 `Gateway`，於 `/ws` 掛載並於 `RunAPI` 串接 `rt:control`（`session.revoked` 關閉連線、`system.resync` 觸發收回私密訂閱）與 `rt:events`，關機時先送 1001 優雅關閉 WebSocket。
  - 測試與文件：新增 `gateway_test.go`、`gateway_integration_test.go` 並補齊 `tx_integration_test.go`、`outbox_integration_test.go`；同步更新 `framework/06`、`framework/14` 與 `roadmap.md`。
  - **影響前端契約**：新增 WebSocket 端點 `GET /ws`（驗證 `Origin` 白名單與 `oneshort_session` cookie；自動訂閱 `broadcast` 與 `account:{id}`；客戶端協定 `subscribe`／`unsubscribe`／`ack`／`error`，close code `4401`、`4429`、`1001`，以及 `system.resync` 與 `subscription.revoked`）。
- **測試結果**：`golangci-lint run --new-from-rev=develop ./...`（`0 issues`）、`go run ./scripts/archcheck`（`ok`）、`go test -count=1 ./...` 單元測試全數通過、`go vet -tags integration ./...` 與 `go test -run=^$ -tags integration ./...` 編譯檢查全數通過、`go build ./cmd/oneshort` 成功。本機未啟動 Docker／PostgreSQL／Redis，需真實資料庫與 Redis 的整合測試與 `-race` 待有服務環境或 CI 補跑驗證。
- **未完成／已知限制**：
  - 本機未啟動 PostgreSQL／Redis，整合測試尚未實跑（待本機啟動服務或 CI 驗證）。
  - 目前尚無業務模組註冊 `RoomAuthorizer`、`ClientOpHandler` 與 `PresenceTracker`（將於 2.3 stats、2.5 messaging 與 Phase 3/5 依序接上）。
- **做了哪些小型決定（已寫進文件）**：
  - `ClientOpHandler.RateLimitClass` 改為接收 `req json.RawMessage` 並回傳強型別 `ratelimit.Class`，讓同一 op（如 `chat.send`）能依目標房間套用不同限流類別（`framework/06 §3.1.1`）。
  - 撤銷快速通道改由 `db.AfterCommit` 搭配 `outbox.WithDirectPublisher` 自動銜接，業務模組只需在交易內 `outbox.Enqueue` 即可同時保證 outbox 持久與 commit 後直接發布（`framework/06 §2.5`）。
- **下一步**：確認整合測試與 commit／開 2.2 的 PR，之後進入 Phase 2 項目 2.3（stats 最小版：`PresenceTracker`、`GET /stats/online`、`stats.online-broadcast`）。

## 2026-12-07 — 2.2 WebSocket 審查修正

- **分支／PR**：`feat/2.2-realtime`，本次未 commit、push 或開 PR。
- **完成**：
  - 心跳先重新解析 session；失效、解析錯誤或帳號／session ID 不符時以 4401 關閉，有效時更新 Principal 再延展活動。
  - 私密訂閱加入版本檢查，撤銷與 resync 都會使先前開始的授權結果失效；關閉中的連線停止排入事件與接受新操作。
  - 將 HTTP 原有無效 cookie 防洪集中至 `principal.SessionParser`，HTTP 與 WebSocket 共用同一套實作；`/ws` 在解析前依 IP 套用 query 限流，無效 cookie 超過額度後回 429 與 Retry-After。
  - Redis 取得／續租時補登記本機存活連線，原子檢查跨實例上限，恢復後超限者以 4429 關閉；本機活躍 bucket 滿載時拒絕新增，保留已有連線計數。補登記被拒絕時仍保留 key TTL。
  - 新增 session 重驗、Principal 更新、撤銷／resync 與訂閱競態、普通 GET／升級防洪及連線容量測試；新增四個真 Redis 恢復測試。既有跨實例事件測試改為先接收初始 resync，再訂閱私密房間。
- **測試結果**：session、訂閱競態與 cookie 防洪均先重現失敗後通過；舊租約邏輯經 overlay 重現錯誤接受額外連線，修正後四個真 Redis 恢復案例通過。全專案單元測試、lint（0 issues）、archcheck、含整合測試的 go vet 通過；sqlc v1.31.1 重新產生後 21 個產生檔雜湊一致。使用 Kiri 一次性 PostgreSQL 16、Redis 7 與專案釘選 Go Linux 容器執行 `go test -race -count=1 -tags integration ./...`，全數通過（含 app 安全標頭測試）。
- **未完成／已知限制**：本機 Windows 缺少 make，`make check` 回 spawn make ENOENT；其各項檢查分別執行，race 整合測試於一次性 Linux 容器補跑。未驗證遠端部署。
- **前端契約**：路由與訊息欄位不變；429 會在 session 解析前擋下過量請求，4401 用於失效或無法驗證 session，4429 同時涵蓋 Redis 恢復後連線超限，前端沿用既有重連處理。
- **做了哪些小型決定（已寫進文件）**：共用解析防洪、長存連線重驗、撤銷版本與活躍計數不可淘汰等約束已同步至 design/05、framework/07、13、14。
- **下一步**：由使用者檢視修正；roadmap 下一項仍為 2.3 stats 最小版。
- **複審補強**：獨立複審另外確認同一連線生命週期的兩項 P2，均先補會失敗的測試再修正：連線登記與 WaitGroup 計數移至同一把鎖，避免 Close 漏等已登記連線；resync 改為最多四個執行中查詢並保留服務取消，停止排隊查詢，避免拖延 API 關機。`TestGateway_CloseWaitsForRegisteredConnectionCleanup` 與 `TestGateway_ResyncStopsQueuedLookupsOnCancellation` 修正後通過。


## 2026-12-07 — 2.2 Code Review 修正與整理

- **分支／PR**：`feat/2.2-realtime` → `develop`。
- **完成**：
  - `internal/platform/ratelimit`：新增獨立 WebSocket 握手限流類別 `WSConnect`（每分鐘 120 次／IP，與 HTTP `Query` 隔離，避免共用 IP 下多人重連與 HTTP GET 互相消耗額度），並補上 `TestClass_Table` 驗證。
  - `internal/platform/realtime/conn_limit.go`：修正 `acquireConnScript` Lua 腳本在補登記本機既有存活租約時只在 `count < limit` 且尚未登記時寫入，避免多實例降級恢復時撐爆 ZSET 而誤踢其他實例連線；`localAdd` 補上防禦性 map 初始化。
  - `internal/platform/realtime/gateway.go`：
    - 移除對 `platform/httpx` 的依賴，改用標準庫提供預設 `clientIPKey`（IPv6 `/64`）與 `problem+json`（含 `Retry-After`）錯誤回應，消除 `platform/outbox` 與非 HTTP 層對 Gin 的傳遞依賴。
    - 將 `GatewayConfig.Limiter` 改為必填，避免組裝漏掛限流指標；`/ws` 握手限流改用 `ratelimit.WSConnect`。
    - 新增 `closingCh` 與 `finishAfterRead()`，使 `closeWith` 標記關閉後 `writeLoop`/`pingLoop` 立即退出、已撤銷連線不再送出佇列殘留訊息，且正常斷線收尾不等待 5 秒 Close handshake。
    - 區分暫時性 session 解析錯誤（1013 `StatusTryAgainLater`）、關機取消（留給 `Gateway.Close` 送 1001）與明確失效／身分不符（4401 `CloseSessionRevoked`），並於 `HandleResync` 補上 `AccountID`/`SessionID` 一致性檢查。
    - 新增 `DefaultSessionVerifyInterval`（2 分鐘，可由 `GatewayConfig.SessionVerifyInterval` 覆寫），將定期重驗與 30 秒心跳解耦，避免每次 pong 因對齊 30 秒快取 TTL 而直打資料庫。
  - 測試與文件：新增 `internal/platform/principal/session_parser_test.go`，補齊 `TestPublisher_PublishDirectBlocksInsideTxAndCountsFailure`、`TestGateway_HeartbeatSessionVerifyRespectsInterval`、`TestPublisher_BlocksInsideRealTx`，並更新 `gateway_test.go`、`gateway_security_test.go`、`gateway_integration_test.go`、`conn_limit_integration_test.go`、`design/05`、`framework/07`。
  - **影響前端契約**：`/ws` 握手改用獨立的 `ws_connect` 限流；心跳或 resync 遇到暫時性伺服器無法驗證工作階段時改回 WebSocket close code `1013`（建議重連），明確失效或帳號不符才回 `4401`。
- **測試結果**：`golangci-lint run --new-from-rev=develop ./...`（`0 issues`）、`go run ./scripts/archcheck`（`ok`）、`go list` 確認 `outbox` 與 `realtime` 無傳遞依賴 `gin`/`httpx`、`go test -count=1 ./...` 全數通過、`go vet -tags integration ./...` 與 `go test -run=^$ -tags integration ./...` 通過、`go build ./cmd/oneshort` 成功。資安複核（對照 `.github/security-review/custom-scan.txt` 13 條規則）無發現。本輪未於本機執行需真實 PostgreSQL／Redis 的整合測試，待 CI 驗證。
- **未完成／已知限制**：
  - 本機工作區保留與 2.2 無關的既有本機文件修改（`README.md`、`docs/catalog/*`、`docs/design/00`、`docs/framework/01`、`02`），未納入本次 commit 與 PR。
- **下一步**：推播審查與合併 2.2 PR 後，進入 Phase 2 項目 2.3（stats 最小版：`PresenceTracker`、`GET /stats/online`、`stats.online-broadcast`）。

## 2026-12-07 — 2.3 stats 最小版與即時事件契約（internal/events、character.updated）

- **分支／PR**：`feat/2.3-stats-and-events` → `develop`。
- **完成**：
  - `internal/events`：建立即時事件契約唯一來源（`events.All`），定義 `system.online_count`（`{online_count}`）與 `character.updated`（`{character_id, code, name, job_class_id, level, is_active}`），並以反射單元測試驗證事件命名與 `snake_case` JSON tag。
  - `internal/stats`：實作扁平模組，`realtime.PresenceTracker` 以 Redis ZSET（`stats:presence:conns`，2 分鐘租約、2 分 30 秒保護 TTL）追蹤連線；新增 `GET /api/v3/stats/online`（`public`，唯讀查詢未過期租約數，Redis 異常時記錄 warn log 並降級回傳 `200 {"online_count": 0}`）；新增排程工作 `stats.online-broadcast`（每 10 秒清理過期租約並計數，數字不變不送，變更時直接發布 `system.online_count` 到 `broadcast`；Redis 失敗回傳錯誤且不覆寫先前基準）。
  - `internal/identity`：於 `Deps` 注入 `*outbox.Writer`，在 `UpdateCharacter`（實際變更時）與 `DeleteCharacter`（首次停用時）同交易內寫入 `character.updated` 至 `account:{id}` 個人房間（失敗回滾或無變更不寫入 outbox）。
  - `internal/app`：組裝根接線 `Container.Stats`、`GatewayConfig.Presence`、`Identity` `Outbox`、`APIRoutes()` 與 `Jobs()`，補齊 `internal/stats` 單元／整合測試、`internal/identity` outbox 整合測試與 `internal/app` HTTP＋WebSocket 端到端整合測試；同步更新 `design/02`、`05`、`06`、`07`、`framework/14` 與 `roadmap.md`。
  - **影響前端契約**：
    - 新增路由：`GET /api/v3/stats/online`（`public`，回傳 `200 {"online_count": <int>}`，`Cache-Control: no-store`）。
    - 新增即時事件：`system.online_count`（`broadcast` 房間，`data: {"online_count": <int>}`，`id: ""`）與 `character.updated`（`account:{account_id}` 房間，`data: {"character_id", "code", "name", "job_class_id", "level", "is_active"}`，訪客 `code` 為 `null`）。
- **測試結果**：`go run ./scripts/archcheck`（`ok`）、`golangci-lint run --new-from-rev=develop ./...`（`0 issues`）、`go vet -tags integration ./...`、`go test -count=1 ./...` 單元測試與 `go build ./cmd/oneshort` 全數通過；透過 WSL Docker（`deploy/compose.local.yaml`）啟動真實 PostgreSQL 16 與 Redis 7 執行 `go test -count=1 -p 1 -tags integration ./internal/stats ./internal/identity ./internal/app` 全數通過，測試後已清理容器與 volume。本機 `CGO_ENABLED=0` 無 `gcc`，`-race` 與其餘未變更套件的整合測試待 CI 補跑驗證。
- **未完成／已知限制**：
  - `identity.MergeParticipant` 註冊機制、`messaging.MergeGuest` 與 2.4／2.5 通知聊天事件仍留在 2.6（`messaging` 建立後收尾）。
- **複審修正**：修正 `SwitchSessionCharacter` 誤發 `character.updated`（補上不發事件的整合測試斷言）、`BroadcastOnlineCount` 取得鎖更新基準前檢查 `ctx.Err()`，以及 `stats_integration_test.go` 的 `badRDB` 快速失敗選項與同實例失敗不覆寫基準測試。
- **做了哪些小型決定（已寫進文件）**：
  - `GET /stats/online` 與 `system.online_count` 統一使用 `{"online_count": <int>}`；`GET /stats/online` 在 Redis 暫時不可用時記錄 warn log 並降級回傳 `200 {"online_count": 0}`（`design/06 §4`）。
  - `character.updated` 帶完整顯示欄位 `{character_id, code, name, job_class_id, level, is_active}`，讓前端收到即可更新畫面（`design/02 §7`、`design/05 §5`）。
- **下一步**：執行 `/security-review` 與開 PR，接著進行 Phase 2 項目 2.4（messaging 通知 + `platform/page`）。

## 2026-12-07 — 四項審查問題修正

- 分支：codex/fix-review-hardening → develop。
- 完成：解綁交易清除合併憑證、Redis 非 root 啟動、outbox 派送中更新監控、限制 Redis 測試重試與等待。
- 前端契約：無變更。
- 驗證：結果列於 PR；真實服務以一次性容器隔離。
- 下一步：審查並合併修正，再進行 roadmap 2.4。

## 2026-12-07 — 整理文件與決策來源

- **分支／PR**：文件整理分支 → `develop`。
- **完成**：將設計、ADR、規範與技能文件改為自足敘述；design/08 改為「已確認的設計決策」，移除 API 對照、資料匯入與切換計畫；同步更新 README、roadmap、ADR 索引與文件連結。
- **測試結果**：未跑測試（純文件異動）；全文搜尋無外部專案參照命中，`git diff --check` 通過。
- **前端契約**：不影響。
- **未完成／已知限制**：無。
- **做了哪些小型決定（已寫進文件）**：業務行為以 repo 內 design 文件與 design/08 已確認決策為準；ADR 編號與索引由本 repo 管理。
- **下一步**：Phase 2 項目 2.4（messaging 通知 + `platform/page`）。

## 2026-12-07 — 2.4 messaging 通知 + platform/page

- **分支／PR**：`feat/2.4-messaging-notifications` → #36（`develop`）。
- **完成**：
  - `internal/platform/page`：實作通用 keyset 分頁（`Request[K]`、`NewRequest`、`Page[T]`、`Build`、`Validator`），預設 20 筆、上限 100 筆、`cursor` 限制 512 字元且拒絕未知欄位／多餘內容與無效鍵值，空結果正規化為 `[]`（含單元測試）。
  - migration `20261207090000_messaging_notifications.sql`（含 `Up`／`Down`）：建立 `messaging` schema、`messaging.notifications`（含可為 NULL 的 `actor_character_id` 外鍵與部分索引、`(account_id, created_at DESC, id DESC)`、未讀部分索引、`(created_at)` 清理索引與單點類型／JSON 物件 CHECK 約束）與 `messaging.notification_preferences`。
  - `db/queries/messaging/notifications.sql` 與 `sqlc.yaml`：產生 `internal/messaging/sqlcgen`。
  - `internal/events`：定義並於 `events.All` 登記 `notification.created`（含 `NotificationActor` 欄位）。
  - `internal/messaging` 扁平模組：實作 `Notify(ctx, tx, []Notification)`（交易內依偏好過濾、批次查 `character_profiles_v` 並同交易寫入 `notification.created` outbox）、8 條通知與偏好 HTTP 端點（`/me/notifications*`、`/me/notification-preferences`）、`messaging.notification-retention` 每小時 7 天分批清理工作，以及單元／整合測試。
  - `internal/app`：組裝根接線 `Container.Messaging`、路由與排程工作，並補齊 HTTP 與 WebSocket 端到端整合測試。
  - **影響前端契約**：
    - 新增 8 條 `/api/v3` 路由（皆為 `session` 權限與 `Cache-Control: no-store`）：`GET /me/notifications`（keyset 分頁 `{items, next_cursor}`）、`GET /me/notifications/unread-count`（`{unread_count}`）、`PATCH /me/notifications/{notificationId}`（`{"read": true}` 回通知物件）、`PATCH /me/notifications`（`{"read": true}` 回 `{"updated_count"}`）、`DELETE /me/notifications/{notificationId}`（`204`）、`DELETE /me/notifications?status=read`（`204`）、`GET /me/notification-preferences`、`PUT /me/notification-preferences`。
    - 新增即時事件：`notification.created`（`account:{id}` 房間，`{notification_id, type, data, actor, created_at}`）。
    - 新增錯誤碼：`MESSAGING_NOTIFICATION_NOT_FOUND`（404）、`MESSAGING_NOTIFICATION_STATUS_INVALID`（400）。
- **測試結果**：`sqlc generate` 無差異、`go run ./scripts/archcheck`（`ok`）、`golangci-lint run --new-from-rev=develop ./...`（`0 issues`）、`go vet -tags integration ./...`、`go build ./cmd/oneshort`、`go test -count=1 ./...` 單元測試全數通過；透過 WSL Docker（`deploy/compose.local.yaml`）啟動真實 PostgreSQL 16 與 Redis 7 執行 `db/migrations`、`internal/messaging`、`internal/platform/outbox`、`internal/platform/realtime`、`internal/stats` 與 `internal/app` 相關整合測試全數通過；`EXPLAIN (COSTS OFF)`（4,000 筆資料）確認 `ListNotificationsFirstPage`／`ListNotificationsAfterCursor` 命中 `notifications_account_created_id_idx`、`CountUnreadNotifications` 命中 `notifications_account_unread_idx`、`DeleteExpiredNotificationsBatch` 命中 `notifications_created_at_idx`。本機 `CGO_ENABLED=0` 無 `gcc`，`-race` 待 CI 補跑驗證。
- **做了哪些小型決定（已寫進文件）**：
  - 採讀時 JOIN 方案：`messaging.notifications` 新增可為 NULL 的 `actor_character_id`（`ON DELETE SET NULL`），讀取與 `PATCH` 時 `LEFT JOIN identity.character_profiles_v` 回傳 `actor` 物件（`design/05 §3`）。
  - 通知類型收斂為 11 個單點 `<聚合>.<過去式動作>` 類型，隊伍關閉統一為 `party.closed`；`discord_dm`／`marketing` 預設 `false`（`design/05 §3`）。
  - `internal/events` 直接於 2.4 登記 `notification.created`；`2.6` 只需補齊 `MergeGuest` 搬移通知與 `actor_character_id`（`roadmap.md`）。
- **下一步**：完成 PR #36 整合，之後進入 Phase 2 項目 2.5（大廳聊天）。

## 2026-12-07 — 清理通知設計文件來源參照

- **分支／PR**：`feat/2.4-messaging-notifications` → #36。
- **完成**：清理通知設計、roadmap 與工作紀錄中的來源與識別資料，保留目前採用的業務規則。
- **測試結果**：未跑測試（純文件異動）；`git diff --check` 通過。
- **前端契約**：不影響。
- **未完成／已知限制**：無。
- **做了哪些小型決定（已寫進文件）**：以本 repo 的設計文件與已確認決策作為規則來源。
- **下一步**：完成 PR #36 整合後進入 Phase 2 項目 2.5（大廳聊天）。

## 2026-12-07 — 2.5 大廳聊天

- **分支／PR**：`feat/2.5-lobby-chat` → `develop`。
- **完成**：WebSocket `chat.send` 在同一交易內重驗 session 與目前角色，依角色與 `client_msg_id` 去重。提交新訊息後直接發布 `chat.message_created`。公開歷史即時讀取角色資料；`messaging.chat-retention` 每 10 分鐘清理建立滿 24 小時的訊息。
- **已確認的規則**：會員發言前須建立或選擇目前角色。全空白訊息只回 `ack`，不扣發言額度。歷史固定提供最近 24 小時內最新 100 則。
- **前端契約**：新增 `GET /api/v3/lobby/messages`、`chat.send` 與 `chat.message_created`。限流錯誤帶 `retry_after` 秒數；歷史回傳 `{items, next_cursor: null}`。
- **驗證**：大廳 HTTP、WebSocket、PostgreSQL、Redis 及並發重送整合測試於 Linux 通過 `-race`。在 6,000 筆資料執行 `EXPLAIN`，歷史查詢與清理的候選選取均使用 `chat_messages_retention_idx`。
- **下一步**：2.6 訪客合併時搬移通知、通知觸發角色與大廳聊天發送者。

## 2026-12-07 — 通知偏好與全域聊天去重

- **分支／PR**：`codex/fix-messaging-preferences-dedup`，由最新 `develop`（`293f59a`）建立；本次未 commit、push 或開 PR。
- **完成**：通知偏好 GET／PUT 限會員，寫入交易透過 `identity.LockSession` 重驗 session 與最新身分，允許沒有目前角色的會員設定；訪客偏好由瀏覽器保存，通知仍照常留存。聊天改用全域 `client_msg_id` 唯一約束，只有角色、房間與原文一致的重送回原 ack，其他重用遭拒且不回傳原訊息資料。新增 migration、角色外鍵索引與正反向遷移測試。
- **前端契約**：偏好 API 訪客改回 403 `ACCESS_MEMBER_REQUIRED`；每則聊天使用新 UUID，合法重送維持鍵與原文，切換帳號清除舊身分待送佇列；重用衝突回 `MESSAGING_CHAT_CLIENT_ID_CONFLICT`。
- **測試結果**：先以測試重現訪客可讀寫、不同本文仍獲 ack、跨角色並發重複寫入及缺少全域約束，再確認修正後通過；單元、偏好、聊天與 migration 重點整合測試通過。隔離 Linux 容器以真實 PostgreSQL／Redis 執行 `go test -race -count=1 -p 1 -tags integration ./...` 全數通過；完整收尾檢查結果保存於本次任務驗證紀錄。
- **未完成／已知限制**：Windows 沒有 make，以分項指令執行品質檢查；既有 CRLF 影響全量 formatter 檢查，使用僅正規化換行的驗證快照。Windows 完整整合測試的 CSP 被 AdGuard 改為含 `local.adguard.org`，安全標頭測試失敗；同一測試已於上述 Linux 完整測試通過，未修改測試或防護軟體設定。未部署或操作遠端資料；本次不清除既有訪客偏好列。新舊聊天 SQL 的約束名不相容，部署與回退須暫停寫入並協調版本；重複舊鍵使 migration 原子失敗，不能自動刪訊息。
- **已確認決定**：design/08 C52、C53 與 ADR-DRAFT-16；同步 design/01、02、05、07 及 framework/14。
- **下一步**：2.6 訪客合併與跨模組連動；此工作階段未實作該項。

## 2026-12-07 — 2.6 訪客合併與 messaging 連動

- **分支／PR**：`codex/fix-messaging-preferences-dedup`／#38，接續前置調整補齊原訂 2.6 範圍。
- **完成**：建立 `identity.MergeParticipant.MergeGuest` 與組裝期 `Wire` 註冊。快速登入與 Discord 登入依序鎖定雙方帳號及角色，在刪除訪客帳號前於同一交易搬移 messaging 通知收件帳號、所有通知中的觸發角色及大廳聊天發送者；收養時角色 ID 不變，仍搬移通知帳號。保留識別碼、原文、時間、已讀狀態，不重套偏好、不重播事件。
- **測試結果**：先重現來源帳號刪除造成通知／聊天遺失，再通過 HTTP 快速登入、Discord 有角色／無角色／僅停用角色、並行合併、錯誤 PIN、原地升級，以及真實資料庫觸發器造成中途失敗與提交失敗的回滾測試。完整收尾檢查保存於本次任務驗證紀錄。
- **前端契約**：未新增路由、事件或欄位；既有快速登入與 Discord 登入成功後會保留訪客通知與聊天，前端登入後重讀即可取得最新角色顯示資料。
- **未完成／已知限制**：未驗證遠端部署與真實 Discord OAuth；Discord 外部 API 使用既有 fake，登入、資料庫、HTTP 與 messaging 均為真實實作。Windows 缺 make，且安全標頭受 AdGuard 改寫；完整 race 測試於隔離 Linux 環境執行。會員合併與隊伍／公會資料連動依其項目擴充，不預建空方法。
- **小型決定**：依 YAGNI 僅建立有呼叫者的訪客合併能力；設計與參照同步於 design/02、05、framework/14。
- **下一步**：Phase 3 項目 3.1；開始隊伍功能前先補 design/03 的事件收件者對照與 PartyPolicy 規則表。

## 2026-12-08 — 架構審查修正與流程檢查整理

- **分支／PR**：`fix/architecture-audit-hardening` → `develop`
- **完成**：通知異動交易內重驗 session；帳號合併使用最新目前角色；私密事件佇列以房間訂閱版本阻止撤銷後送出；重新同步由單一可取消工作處理，心跳與恢復查詢使用身分版本防止舊結果覆寫。Gateway 與 Discord 按職責分檔，共用登入 session 與訪客搬移收尾；Seeder 縮小依賴，完整服務檢查必要依賴與 Wire。產生碼以空白暫存輸出比較及同步，包含新增、修改與刪除；修正 Git 備份授權、資安誤判範圍及本機啟動文件。
- **測試結果**：新增回歸案例先重現再修正。隔離 Linux 環境使用真 PostgreSQL／Redis，完整 `make check`（產生碼、lint、archcheck、單元與 race 整合測試）通過；未弱化既有斷言。
- **前端契約**：路由、HTTP／WebSocket 欄位、事件與資料表無異動。
- **未完成／已知限制**：未驗證遠端部署或真實 Discord OAuth；已開始寫入網路的 frame 無法撤回。測試環境僅使用本次建立的一次性容器。
- **小型決定**：沿用扁平 package 與現有交易模型；相關設計、品質關卡與參照索引同步。歷史顯示大檔案首次實作時即已形成，現有規範已有責任切分與最新資料授權要求，因此以共用流程、啟動驗證與具體失敗時序測試補防線。
- **複審收斂**：補上較新驗證尚未完成、取消無後繼批次、重設 session 期間取消恢復、私密房間訂閱等待背景驗證與握手後時鐘推進的受控案例；握手前記錄驗證時間，於重設期間取消 `HandleResync` 時亦釋放未完成驗證連線，私密房間訂閱前等待背景身分驗證完成並於提交點拒絕未完成驗證的訂閱，`UpdatePreferences` 統一改用交易內最新 `fresh.AccountID`，並清理 `testkit` 過時註解。撤銷以最後版本檢查作為發送准入，單一 writer 保證撤銷通知後無舊事件；釐清在途界線，不新增沒有可觀察差異的鎖或 worker。
- **下一步**：Phase 3 項目 3.1；本次未實作隊伍功能。

## 2026-12-09 — CI 加入 Claude PR 審查

- **分支／PR**：`fix/architecture-audit-hardening`／#39（同一時間只開一個 PR，併入此分支）
- **完成**：新增 `claude-pr-review.yml`，目標分支為 develop、demo、master、main 的 PR 開啟或更新時由 Claude 審查並留言。
- **做法**：`scripts/claudereview` 直接呼叫 Claude API；`claude-code-action` 屬 Claude Code，無法使用訂閱附贈的 API 額度。
- **測試結果**：`scripts/claudereview` 單元測試與 actionlint 通過；實際留言需看 PR 上的執行結果。
- **前端契約**：無。
- **未完成／已知限制**：需先在 repo 設定 secret `ANTHROPIC_API_KEY`；fork 與 Dependabot 的 PR 不執行；每次推送都會消耗 API 費用。
- **小型決定**：推翻 2026-12-02「CI 不呼叫 Claude API」的部分決定；本機 security-review 仍必做（AGENTS.md §10、framework/12、ADR-DRAFT-11 已同步；另立 ADR-DRAFT-17）。
- **前端契約補充**：2026-12-08 的 realtime 修正中，私密房間訂閱等待身分驗證逾時會回 `ACCESS_SESSION_REQUIRED`；是否改用可重試的錯誤碼待決定。
- **下一步**：Phase 3 項目 3.1。

## 2026-12-09 — WebSocket 握手期間的撤銷

- **分支／PR**：`fix/architecture-audit-hardening`／#39
- **完成**：握手期間撤銷 session 或發生 resync 時，連線不再維持有效；resync 改為先清 session 快取再收回訂閱（design/05）。
- **測試結果**：realtime 單元測試、lint、archcheck 通過；整合與 race 測試未在本機執行，由 CI 驗證。
- **前端契約**：握手後可能立即收到既有的關閉碼 4401 或 1013；沒有新欄位或事件。
- **未完成／已知限制**：撤銷訊息遺失且沒有觸發 resync 時，仍靠心跳重驗收斂。
- **下一步**：Phase 3 項目 3.1。

## 2026-12-09 — 訂閱重驗逾時的錯誤碼與審查觸發時機

- **分支／PR**：`fix/architecture-audit-hardening`／#39
- **完成**：Tian 決定私密房間訂閱等待重驗逾時改回可重試的 `SYSTEM_SESSION_VERIFYING`；Claude PR 審查改為只在 PR 開啟時執行（ADR-DRAFT-17）。
- **測試結果**：realtime、apperr 單元測試與 actionlint、archcheck 通過；整合與 race 測試由 CI 驗證。
- **前端契約**：**本次變更影響前端契約**：WebSocket 訂閱錯誤新增 `SYSTEM_SESSION_VERIFYING`（`retry_after: 1`），取代逾時情境的 `ACCESS_SESSION_REQUIRED`。
- **下一步**：Phase 3 項目 3.1。

## 2026-12-09 — 依 PR #39 審查意見調整工具、測試與文件

- **分支／PR**：`fix/architecture-audit-hardening`／#39
- **完成**：逐項核對 PR #39 兩則 Claude PR 審查留言，修正仍成立的 5 項：
  - `scripts/checkgenerate`：僅在路徑落於 `sqlcgen` 範圍或其上層時拒絕符號連結，並於同步失敗時標明檔名與重試指令。
  - `scripts/claudereview`：非 200 且非 JSON 回應時附帶截斷後的可讀狀態摘要（不含金鑰），並限制回應讀取大小。
  - `realtime`：`HandleResync` 註解寫明呼叫端 `ctx` 須與服務同生命週期，並補上呼叫端取消關閉 1013 的測試。
  - `identity`：`Validate` 測試移至 `validation_test.go` 作為單元測試。
  - 文件清理：移除四份設計與框架文件多餘的英文樣板段落與無規範依據的 `doc_type`／frontmatter，補齊設計文件 `description` 欄位。
- **測試結果**：單元測試、lint、archcheck 與隔離產生碼檢查通過；完整 `-race -tags integration` 由 CI 執行。
- **前端契約**：無變動。
- **下一步**：合併 PR #39 後進入 Phase 3 項目 3.1。

## 2026-12-10 — 3.1 party schema 與冪等

- **分支／PR**：`feat/3.1-party-schema-idempotency` → `develop`（尚未 commit、推送或開 PR）。
- **完成**：
  - 設計修正（開工前檢查發現）：冪等原設計的 `BeforeCommitHook` 拿不到用例回傳值，且與「重放儲存的回應」矛盾。改成 `BeginHook` 在業務交易內登記 `(account_id, key, 請求雜湊)`，唯一鍵保證最多執行一次；回應在 commit 之後由中介層補寫並重放。framework/04、05 同步改寫，並移除沒有呼叫端的 `db.BeforeCommitHook`。
  - `db/migrations/20261210090000_party.sql`：`party` schema 的 `parties`、`party_slots`、`party_members`、`party_applications`、`party_visitors`、`party_password_grants`。一格一人是可延遲的 `EXCLUDE USING btree`，活動排他、每隊一位隊長、同隊同角色、待審申請唯一都是部分唯一索引；成員與申請的席位以複合外鍵限制屬於同一支隊伍；所有連帶刪除的外鍵都有索引。`party_integration_test.go` 逐條驗證約束、可延遲行為與外鍵連帶刪除。
  - `db/migrations/20261210070000_platform_idempotency.sql`、`internal/platform/idempotency`（`BeginHook`、`Store`、`platform.idempotency-retention` 每小時清除）、`internal/platform/httpx/idempotency.go`（中介層，掛在限流之後，只處理有 session 的寫入請求）與組裝根接線。錯誤碼：`IDEMPOTENCY_KEY_INVALID`、`IDEMPOTENCY_KEY_MISMATCH`、`REQUEST_IN_PROGRESS`。
  - design/03：補 `PartyPolicy` 規則矩陣（§1.3）與離隊／關閉原因對照表（§3.2）；改掉過期的 `internal/party/app`、`domain/policy.go` 路徑；`EXPIRED` 不是任何流程會產生的關閉原因，已移除；§11 訪客通知「不保存」與 design/05 矛盾，改依 design/05。
  - roadmap：`kernel/jobclass` 與 `platform/crypto` 的 AEAD keyring（含 `PARTY_PASSWORD_KEYS`）依 YAGNI 移到 3.2（2026-12-10 Tian 確認）。
  - 既有測試 `TestChatClientIDMigration` 假設「最新 migration 就是聊天那一支」，改為明確降到該 migration 之前的版本。
- **影響前端契約**：新增 `Idempotency-Key` 請求標頭（UUID，有 session 的 POST／PUT／PATCH／DELETE 可帶）與回應標頭 `Idempotent-Replayed: true`；新增錯誤碼 `IDEMPOTENCY_KEY_INVALID`（400）、`IDEMPOTENCY_KEY_MISMATCH`（409）、`REQUEST_IN_PROGRESS`（409）。沒有新增路由或事件。
- **測試結果**：見 PR；本機以 Docker 一次性 PostgreSQL 16 與 Redis 7 執行。
- **未完成／已知限制**：
  - commit 之後、回應存入之前程序當掉，或回應超過 1 MiB 時，該鍵的重送回 `REQUEST_IN_PROGRESS` 直到 24 小時後清除；業務不會重複執行。
  - 帶鍵的請求只能有一個寫入交易；既有路由是否都符合，待前端開始送鍵時逐一確認。
  - design/03 §3.2 標「待確認」的格子（接任隊長的事件、`MERGE_CONFLICT`、`REMOVED_BY_EDIT` 的被移出者通知）文件尚未定義，實作對應用例前先問使用者。
  - `party_applications` 沒有申請訊息欄位、`cancel_reason` 的七個值與 `placeholder_label` 1–20 字元是依文件情境推導，請確認；效能索引（列表、閒置掃描）隨 3.2、3.8 的查詢與 `EXPLAIN` 加入。
- **做了哪些小型決定（已寫進文件）**：`party_applications.decided_by` 用審核者的 `character_id`；`generated_by_match_run_id` 與 `guild_id` 外鍵留到 5.6、5.1。
- **下一步**：3.2 建立、詳情、列表（含 `kernel/jobclass`、AEAD keyring 與 `PARTY_PASSWORD_KEYS`、`party_password` 限流）。

## 2026-12-10 — 3.2 隊伍建立、詳情、列表與密碼驗證

- **分支／PR**：`feat/3.2-party-create-detail-list` → `develop`（尚未 commit、推送或開 PR）。
- **完成**：
  - 設計檢查：開工前找出四個需要決定的缺口並經 Tian 確認——`party_password` 限流改成「先扣、成功退還」（現有 Limiter 只能先扣，改成先檢查會讓平行猜測全部通過）、隊長永遠佔第一格、公會隊伍整批移到 5.x、新增 `identity.LockOwnedCharacter`（design 寫的 `LockCharacterForAction` 並不存在）。`kernel/jobclass` 在 3.2 沒有呼叫端（列表的職業與等級篩選在 SQL 做），依 YAGNI 移到 3.3。
  - `internal/party/domain`：聚合（欄位不匯出，`New` 驗證並建構、`Snapshot` 深層複本）與 PartyPolicy（只實作有呼叫端的規則，表格測試的預期值抄自 design/03 §1.3）。
  - `internal/party`：`CreateParty`（交易外驗證與加密、交易內鎖定與授權、寫入、`parties.changed`）、`GetParty`（檢視資格、密碼與頻道遮罩）、`ListParties`（公開／我的隊伍、可選篩選、keyset）、`VerifyPassword`（24 小時檢視授權）、`party.password-grant-retention`。四個端點與回應結構見 design/03 §10。
  - `platform/crypto` 的 AEAD keyring（輪替、AAD 綁定）、`PARTY_PASSWORD_KEYS` 設定（啟動時驗證）、`ratelimit.Limiter.Refund`（Redis Lua 與記憶體版本）與 `party_password`、`party_password_ip` 兩個類別。
  - `db/migrations/20261210120000_party_list_index.sql`：公開列表的部分索引；2 萬筆資料的 `EXPLAIN` 顯示 Index Only Scan、4 個 buffer。
  - `identity.LockOwnedCharacter`、`events.PartiesChanged`。
- **影響前端契約**：新增 `POST /parties`（201）、`GET /parties`、`GET /parties/{id}`、`POST /parties/{id}/password-checks`（204）；新增事件 `parties.changed { party_id, revision }`（`parties:public`）；新增錯誤碼 `PARTY_INVALID`、`PARTY_NOT_FOUND`、`PARTY_GUEST_NOT_ALLOWED`、`PARTY_ACTIVITY_CONFLICT`、`PARTY_PASSWORD_REQUIRED`、`PARTY_PASSWORD_INCORRECT`、`PARTY_PASSWORD_NOT_REQUIRED`。
- **需要使用者在真實環境處理**：Render 的 Demo 服務必須先設定 `PARTY_PASSWORD_KEYS`（Secret，`<keyId>:<base64 的 32 位元組>`），否則新版程式啟動失敗；步驟見 framework/10。
- **測試結果**：單元測試、lint、archcheck、sqlc 產生碼比對通過；`go test -tags integration ./...` 在本機 Docker PostgreSQL 16 與 Redis 7 全數通過（本機沒有 cgo，未加 `-race`，由 CI 執行）。
- **未完成／已知限制**：
  - 密碼長度 1–20 字、頻道在快速隊伍開放房間對所有人可見（附錄 §10 與 design §1.1 的「訪客進入後可見」不一致，以附錄為準）、`time_scope` 只有 `now` 是依文件情境推導，請確認。
  - 公會隊伍的建立、檢視與列表、申請／加入時比對密碼的限流接線，分別隨 5.x 與 3.3、3.4 加入。
  - 密碼金鑰輪替只有「新金鑰放最前面」，沒有重新加密舊密文的工作。
- **下一步**：3.3 申請、審核、取消（含 `kernel/jobclass`）。

## 2026-12-12 — claudefix 修正大檔案時被 max_tokens 截斷

- **分支／PR**：`claude/fix-claudefix-max-tokens-90859c` → `develop`（尚未 push 或開 PR；#48 開著，依同時只開一個 PR 的規則等使用者指示）。
- **完成**：
  - `scripts/claudefix` 新增 `edit_file`：取代檔案中恰好出現一次的文字，與 `write_file` 共用同一個寫入關卡（路徑與符號連結、白名單、單檔與數量上限、不弱化測試）；寫入總量以新文字計。系統提示要求修改既有檔案優先用它。
  - 單次回應因 `max_tokens` 被截斷時，丟棄整個回應並請模型改用 `edit_file`，連續超過 2 次才失敗；`maxTokens` 由 16,000 調到 32,000。
  - 更新 ADR-DRAFT-18 的修正 agent 工具與限制。
- **起因**：PR 的審查意見落在約 700 行以上的檔案，整檔覆寫加上推理超過單次輸出上限，自動修正整個中止。
- **測試結果**：`go test ./scripts/...` 通過；新測試先確認失敗再實作。
- **未完成／已知限制**：實際效果要在下一次 CI 的自動修正才能驗證；模型仍可能選擇 `write_file` 重寫大檔，此時只能靠截斷後的重試修正。
- **影響前端契約**：無。
- **下一步**：使用者決定何時 push 與開 PR。

## 2026-12-12 — 3.3 申請、審核、取消

- **分支／PR**：`feat/3.3-party-applications` → `develop`（尚未 commit、推送或開 PR）。
- **完成**：
  - 開工前檢查出七個規格缺口並經 Tian 確認（照建議）：接受時排他衝突回 409 且申請維持待審、接受後對本隊所有待審申請重新判斷、申請與審核的事件與通知對照、待審列表併入 3.3、快速隊伍申請範圍、新錯誤碼與回應、`party_applications.message` 欄位文件矛盾。結論寫在 design/03 §11；`message` 欄位已從文件移除（資料表本來就沒有）。
  - `kernel/jobclass`；`internal/party/domain/application.go`：席位接受條件、`BestSlot`（明確職業、區間較窄、必要、席位順序）、`StatusAfterOccupancy`、`ReviewAction`；`PartyPolicy.ApplicationAllowed`。
  - `internal/party/application.go`：`Apply`（免審核時同交易自動接受）、`ReviewApplication`、`CancelApplication`；`application_query.go`：`ListApplications`。受影響隊伍集合先無鎖算出、依 id 升序單一語句鎖住、上鎖後重查（變大回 409 `PARTY_CONCURRENT_CHANGE`）。
  - `identity.LockCharacterShared`（審核時共享鎖申請角色）與 `identity.HasDiscordIdentity`（`allow_unlinked`）；party 新增 `messaging` 依賴（design/01 §4 原本就列在相依表）。
  - 事件 `party.application_created`、`party.application_cancelled`、`party.member_joined`、`party.status_changed`；申請與審核 SQL 在 `db/queries/party/application.sql`。
  - 順手修正 3.2 遺留：`viewer.has_pending_application` 原本只在隊伍有密碼時才查，現在對所有非成員都查。
- **影響前端契約**：新增 `POST／GET /parties/{id}/applications`、`PATCH／DELETE /parties/{id}/applications/{applicationId}`（欄位見 design/03 §11）；新增事件 `party.application_created`、`party.application_cancelled`、`party.member_joined`、`party.status_changed`；新增錯誤碼 `PARTY_JOIN_METHOD_INVALID`、`PARTY_UNLINKED_NOT_ALLOWED`、`PARTY_ALREADY_MEMBER`、`PARTY_APPLICATION_EXISTS`、`PARTY_NO_COMPATIBLE_SLOT`、`PARTY_APPLICATION_NOT_FOUND`、`PARTY_APPLICATION_NOT_PENDING`、`PARTY_APPLICANT_UNAVAILABLE`、`PARTY_CONCURRENT_CHANGE`；`GET /parties/{id}` 的 `viewer.has_pending_application` 現在對無密碼隊伍也正確。
- **測試結果**：單元測試（`jobclass`、`domain/application_test.go`）先確認失敗再實作；整合測試在本機 Docker PostgreSQL 16 與 Redis 7 執行，涵蓋申請、接受、拒絕、取消、席位挑選與重新判斷、排他（含免審核）、預約隊伍不佔用、密碼與 Discord 資格、快速隊伍，以及兩個並發情境（六人搶一個空位只成功一人；同一角色被四個即時隊伍同時接受只成功一次）。整合測試是寫在實作之後才第一次執行，過程中測出兩個錯誤（預約隊伍接受時誤判集合變大、`has_pending_application` 的遺漏）並已修正。
- **未完成／已知限制**：
  - 本機沒有 cgo，整合測試未加 `-race`，由 CI 執行；Windows 沒有 make，改以分項指令執行。
  - 被踢次數上限隨 3.6、visitor 狀態回復隨 3.6、額滿時 `party.status_changed` 的留存通知隨 3.4 定義；公會隊伍的申請隨 5.x。
  - 待審申請列表沒有設上限以外的保護：每頁最多 100 筆，申請總量由「同角色同隊一筆待審」與限流間接約束，沒有另外設單隊申請上限。
- **做了哪些小型決定**：偏好席位只是紀錄、不參與挑選（附錄 §6.2 的優先順序沒有它）；隊長帳號的其他角色申請自己的隊伍免密碼；`decided_by` 用審核者目前角色（沒有目前角色時為 NULL）。皆寫進 design/03 §11。
- **下一步**：3.4 直接加入（快速隊伍）、離隊、踢人；席位 CRUD；`PATCH`。

## 2026-12-13 — 3.4 成員、席位與隊伍設定

- **分支／PR**：`feat/3.4-party-members-slots`，尚未提交或開 PR。
- **完成**：公開快速隊伍直接加入、指定角色或全部非隊長角色離隊、踢人與帳號累計三次上限、席位管理、手動佔位、隊長放入自己角色、隊伍設定部分更新。隊長放入角色仍受活動排他約束。額滿與恢復招募僅送即時事件。
- **影響前端契約**：七個端點與錯誤碼見 design/03 §12，新增 `party.member_left`、`party.updated` 與取消原因 `SETTINGS_CHANGED`。回退 migration 會將該原因歸為 `REMOVED_BY_EDIT`。
- **測試**：新增領域與 HTTP 整合測試，涵蓋多人搶位、最後一角離隊撤銷、佔位與活動排他回滾、轉即時前成員異動、隱藏隊伍授權、改密碼與申請連動。修正舊申請流程在鎖定後隊長身分改變時須保留 409 的回歸。詳情讀取改用一致快照，補測時間超界、被踢上限阻擋既有申請、其他隊伍申請異動與隊長放入角色的申請連動。
- **決定**：見 design/08 C57–C60。全部離隊保留隊長，隊長的其他角色走自行離隊。快速加入重送回 204。
- **未完成／已知限制**：visitor 進房及離隊後回復隨 3.6，隊長主動解散和隱藏隨 3.8，公會隊伍隨 5.x。
- **下一步**：3.5 整包編輯。

## 2026-12-13 — 3.4 離隊與踢人的訂閱撤銷驗證

- **分支／PR**：`feat/3.4-party-members-slots`，[#51](https://github.com/tian841224/oneshort-backend/pull/51)。
- **完成**：補上 design/08 C57–C60 的確認日期與 design/03 §12 的撤銷流程說明。只補文件與測試，業務邏輯與前端契約不變。
- **測試**：不啟動背景派送器，從 HTTP 操作驗證最後一個角色離隊或被踢時，outbox 留存一筆，玩家的 WebSocket 也立即收到一次隊伍與聊天訂閱撤銷。仍有角色在隊或請求被拒時不發送。離隊、踢人與 outbox 提交及回滾測試開啟競態偵測各通過三次。
- **決定**：沿用共用 `outbox.Writer` 在交易提交後直接發布的機制，隊伍用例只需在交易內寫入撤銷事件。
- **本機驗證**：Tian 確認只改測試或同時改測試與文件時，只跑新增或修改的案例。純文件免跑測試。已同步至 AGENTS.md、framework/08 §1.1、framework/13 §8 與專案技能，CI 關卡維持不變。
- **未完成／已知限制**：本次補測範圍限於自行離隊與踢人，PR 待自動合併。
- **下一步**：合併至 `develop` 後進入 3.5 整包編輯。

## 2026-12-13 — 3.5 編輯隊伍

- **分支**　`feat/3.5-party-replace`，PR 以 `develop` 為目標。
- **完成**　新增 `PUT /parties/{partyId}`。鎖定角色與隊伍後比對編輯前的版本和名單，一次調整席位、換格、手動佔位與明確移出。房間設定仍由 `PATCH` 儲存。
- **決定**　design/08 C61–C65 記錄 Tian 確認的通知、編輯範圍、刪格、換格與手動佔位規則。design/03 §13 說明傳入欄位與兩種衝突，design/05 §3 記錄不可關閉的 `party.member_removed` 通知。
- **測試**　以 PostgreSQL、Redis 與 HTTP 驗證換格、縮編、資格、版本衝突、同時儲存、偏好席位重判及回滾。從 WebSocket 驗證最後一個角色離開後才撤銷訂閱。
- **未完成／已知限制**　僅支援已開放的公開隊伍。公會管理權隨公會功能實作。
- **下一步**　自動合併至 `develop` 後進入 3.6 快速隊伍 visitor。

## 2026-12-13 — 3.6 快速隊伍看房

- **分支**　`feat/3.6-party-visitors`，PR 以 `develop` 為目標。
- **完成**　新增 `PUT /parties/{partyId}/visitors/me`、詳情 `viewer.is_visitor` 與 `party:{id}` 狀態訂閱授權。進房檢查帳號累計被踢次數，自行離隊或取消申請時恢復看房，資格消失時撤銷訂閱。
- **決定**　Tian 在 design/08 C66–C70 確認開放房頻道、未綁 Discord 看房、同帳號密碼共用，以及離隊和移出後的看房規則。詳見 design/03 §14。
- **即時事件**　`subscription.revoked` 的直接發布與 outbox 副本共用事件 ID。gateway 依 ID 忽略重複撤銷，讓玩家離隊後以看房者身分取得的新訂閱繼續生效。
- **測試**　以 PostgreSQL、Redis、HTTP 和 WebSocket 驗證帳號與隊伍隔離、密碼變更、訪客限制、角色轉換、並發進房、交易回滾與訂閱撤銷。進房重送、等待期間改密碼、入隊失敗與撤銷案例開啟競態偵測各通過三次。
- **未完成／已知限制**　隊伍聊天隨 3.7 啟用。關團清理與訪客帳號生命週期分別隨 3.8、3.9。
- **下一步**　自動合併至 `develop` 後進入 3.7 隊伍聊天與參與歷史。

## 2026-12-13 — 3.6 快速隊伍加入方式驗證

- **分支／PR**　`feat/3.6-party-visitors`，[#53](https://github.com/tian841224/oneshort-backend/pull/53)。
- **完成**　補充 design/03 §14 的密碼與審核互斥規則，以及兩種加入方式各自恢復看房的條件。建立與編輯都受領域規則和 `parties_quick_auth_ck` 約束，沿用既有業務邏輯與前端契約。
- **測試**　以 HTTP 驗證建立時同開密碼與審核、審核房加密碼、密碼房開審核都會失敗。確認自行取消、審核通過後主動離隊與直接加入後主動離隊都能回到看房狀態。
- **決定**　Tian 確認這輪 Roadmap 的 PR 若被標為 `needs-human`，有明確規格可依循時自行處理並交回自動審查。需要決定規格或商業邏輯才暫停詢問。
- **下一步**　等 PR 自動合併至 `develop` 後再進入 3.7。

## 2026-12-13 — 合併前追蹤未解決的審查意見

- **分支**　`feat/3.6-party-visitors` 工作樹，尚未提交這次 CI 調整。
- **完成**　自動合併前等待必要檢查通過，依最新審查報告逐項建立 Issue。重跑略過已開過的單，包含已關閉項目。
- **決定**　Tian 確認未解決的 Low、Suggestion 每個問題各一張，開單失敗暫停自動合併。流程與導入限制見 ADR-DRAFT-18。
- **測試**　以 Go 測試和模擬 GitHub CLI 驗證篩選、部分失敗與重跑，未在 GitHub 實際開單。
- **下一步**　首次導入需人工核對，待目標分支包含新版 `reviewverdict` 後，再由後續 PR 驗證自動開單與合併。

## 2026-12-13 — 提交 CI 開單流程

- **分支**　#53 合併後從最新的 `develop` 建立 `codex/ci-review-issues`，單獨提交審查意見開單流程。
- **驗證**　程式碼與資安複審通過。Linux 容器內的 `make check`、`actionlint` 和 `zizmor` 均通過。
- **下一步**　核對首次導入 PR 的必過檢查與最新報告，逐項確認未解決的意見都有對應的 Issue 後再合併。

## 2026-12-13 — PR #54 提交紀錄補正與審查意見追蹤

- **紀錄補正（#57）**　前兩筆分別記錄開發與提交時點。「尚未提交」僅指開發當時。CI 修改最初在 `feat/3.6-party-visitors` 工作樹中撰寫，未隨 #53 提交。#53 合併後才從 `develop` 建立 `codex/ci-review-issues`，以 `b634684` 提交，經 [#54](https://github.com/tian841224/oneshort-backend/pull/54) 合併至 `develop`（`3db5e89`）。
- **首次導入結果**　#54 的七項必要檢查與審查都通過。當時目標分支尚未支援 `-issues`，開單工作失敗並暫停自動合併。已在合併前手動建立及核對 #55～#58。
- **本次分支**　`codex/ci-review-followups`。補上 `ready_for_review` 的適用範圍，統一自動合併條件，並讓 Issue 摘要中的裸網址顯示為純文字。
- **驗證與下一步**　審查報告新增背景、問題與影響、建議作法和驗收條件，讓讀者能直接從 Issue 理解問題。開單請求測試涵蓋必填欄位、整批停止、敏感說明不公開和連結處理。開 PR 後比對最新審查報告、開單工作及 GitHub Issue。

## 2026-12-13 — 核對歷史 PR 的審查意見與修正

- **分支**　`codex/resolve-review-backlog`，從 `47e2015` 開始，核對 #59～#85 與 #87。#86 已實際在合併前開出 #87。
- **隊伍**　密碼驗證欄位限 1～20 字，超長輸入改回 400。補上兩種清單共用篩選、排序、分頁與已關閉隊伍不可編輯的整合測試，調整共用錯誤訊息與註解。
- **身分與即時通訊**　說明 Discord 在完整與部分組裝的差異，讓測試直接控制 WebSocket 寫入。#61 於 Linux 隔離容器以 `go test -race -tags integration ./internal/platform/realtime -run '^TestGateway_CloseSessionBackpressureResyncAndShutdown$' -count=10 -v` 量測。十次都在第 45 則 64 KiB 事件遇到緩衝區滿，迴圈耗時約 116～448 毫秒，中位數約 125 毫秒，整個案例每次 2.53～2.88 秒。保留 1,000 則上限，供不同環境的緩衝差異使用。這是本機量測，未取得 GitHub runner 的逐次耗時。
- **CI**　核對版本標記、報告分隔、測試覆蓋與重試訊息，補上停止原因與逐項解析測試。推送只要求內容寫入，兩次套用前比對 patch 摘要。清理分支前比對提交，刪除失敗時核對分支是否仍存在。#83 的連續訊息符合服務規格，保留原順序並加測。執行來源與首次啟用順序見 ADR-DRAFT-18。
- **待量測**　#62 以 #40～#54、#86 共 16 支 PR 最後一版的兩個合併父提交，依目前 CI 排除 sqlcgen 與 go.sum 重建差異，範圍為 5,388～200,117 位元組，0 支超過 800,000。未取得各次實際用量與費用。#82 查閱截至 #86 的 14 次 Claude PR Review 執行，5 次執行「Claude 修正」，全數成功，步驟各耗時 16、27、35、35、37 秒。步驟未區分單次請求、長回覆與成功重試，無法推算長回覆逾時比例。兩項均保留目前限制，待取得對應用量與耗時再評估。
- **驗證與下一步**　以隔離環境驗證隊伍案例、審查與自動修正腳本，並模擬分支清理、摘要比對及停止原因。新流程合併後追蹤第一次實際自動修正推送。

## 2026-12-13 — PR #88 分支清理工作流程檢查

- **原因與處理**　GitHub runner 的 actionlint 會呼叫 ShellCheck，將 GraphQL 變數判成未展開的 Shell 變數。只在該查詢標示 SC2016 例外，保留原查詢、提交比對及刪除條件。
- **驗證與下一步**　在有 ShellCheck 的環境重跑 actionlint，並核對 PR 最新提交的審查報告與自動建立的 Issue。

## 2026-12-13 — 3.6a 同帳號的即時隊伍限制

- **分支**　`feat/3.6a-party-account-exclusivity`，已同步合併 #88 後的 `develop`。
- **完成**　建隊、申請、審核、快速加入、隊長放入角色與預約改即時，均按帳號檢查即時席位。先加入的隊伍保留，其他即時隊伍的待審申請自動取消。會員合併預覽和確認也會檢查雙方隊伍與待審狀態。
- **決定**　Tian 確認同隊可有多個角色，必須全部離開才可佔用另一支即時隊伍。預約隊伍不受限。見 design/08 C71、design/03 §11 與 ADR-DRAFT-19。
- **登入合併**　Tian 確認會員登出後再以訪客加入別隊，登入原帳號時保留原會員席位。訪客移出後本人必收通知，隊長交接不另發接任通知，無人接任就關團（C72）。其餘訪客資料搬移與去重仍在 3.9。
- **驗證**　同帳號跨隊並發加入、兩隊長並發接受、預約轉即時期間成員離隊或申請取消，各開啟競態偵測通過三次。另驗證合併預覽後的資格變動與歷史保留。用 1 萬個角色、5 千支隊伍與 5 千筆申請執行 `EXPLAIN`，五條查詢皆使用既有索引。
- **複審後驗證**　等候帳號鎖時跨過預約時間、待審者同時在另一隊入隊、隊長放入角色時處理舊申請、收養訪客時原席位同時移除、隊長交接與關團事件、登入交易回滾、登入合併與審核交錯、離隊及取消申請歷史等案例均開啟競態偵測通過三次。補查訪客合併、關團取消和接任查詢的執行計畫，皆使用既有索引。
- **登入到期**　審核申請與預約改即時若在等待帳號鎖期間到期，回 401，名單與申請維持原狀，不增加通知或事件。兩項案例皆先重現問題，再開啟競態偵測通過三次。
- **限制**　保留既有成員紀錄，未在真實環境執行資料搬移。跨角色限制需要所有入隊寫入端使用新規則。
- **下一步**　自動合併後進入 3.7，實作隊伍聊天、參與歷史、我的申請和最近活動。

## 2026-12-13 — 調整 PR 自動審查的輸出上限

- **分支／PR**　`feat/3.6a-party-account-exclusivity`，#90。
- **原因與處理**　第一次審查因 `max_tokens` 沒有產生報告，重跑得到的報告仍被截斷。依 Tian 要求撤掉專案額外設定的 16,000 tokens 限制，改用 Sonnet 5.5 單次 128,000 tokens。保留留言篇幅與截斷判斷。見 ADR-DRAFT-17。
- **驗證與下一步**　假 API 測試先重現送出 16,000 的舊行為，改為 128,000 後，審查與報告判讀測試通過。推送後確認 #90 取得完整報告並由 GitHub 自動合併。

## 2026-12-13 — 3.7 隊伍聊天、參與歷史、我的申請與最近活動

- **分支／PR**　`feat/3.7-party-chat-history` → `develop`。
- **完成**　一般與快速隊伍的 `party:{id}:chat` 可訂閱及發言，提供聊天歷史、訪客訊息搬移、關團清除與活動 view。新增 `GET /parties/{partyId}/messages`、`GET /me/party-history`、`GET /me/applications`、`GET /activity/recent`。
- **決定**　依 Tian 確認的 C73–C76，發言使用目前選取的在隊角色。讀取從帳號本次連續在隊期間算起。離隊人數取整批離隊前的佔位數，隱藏房保留自己的待審摘要。見 [ADR-DRAFT-20](../adr/ADR-DRAFT-20-party-chat-visibility.md)。
- **驗證**　以一次性 PostgreSQL、Redis 驗證訊息重送、雙連線共用帳號額度、入隊和發言並行、通知外鍵與發言鎖相容、延遲推播、訪客歷史搬移、收養後的隊聊資格、兩種登入與取消申請並行、登入與升級等鎖期間到期時保留訪客原始資料、通知搬移時僅鎖定來源收件者、登入回滾、清理、升降版、分頁與不同主機時鐘偏差下的多批離隊。使用 5,000 支隊伍與 50,000 則聊天訊息確認查詢計畫。
- **限制**　舊紀錄缺少離隊人數時依在隊區間估算。升版須停用舊版寫入端，回滾不保留起點與人數快照。未在真實環境執行 migration。
- **下一步**　合併後進入 3.8。實作隊伍解散、閒置掃描、確認仍在、隱藏與取消隱藏。

## 2026-12-14 — 3.8 隊伍解散、隱藏與閒置生命週期

- **分支／PR**　`feat/3.8-party-lifecycle` → `develop`。
- **完成**　`DELETE /parties/{partyId}`、`POST /parties/{partyId}/liveness`、房間 `PATCH` 的 `hidden`，以及每分鐘的 `party.lifecycle-sweep`。共用關團交易結束席位、取消申請、清除看房、密碼驗證與隊聊、通知及撤銷訂閱，保留關團當下的名單供參與者查看 72 小時。
- **決定**　依 Tian 確認的 C77–C83，區分手動和閒置隱藏，快速隊伍只有房主能確認，全員聊天都算活動。最後提醒等通知寫入才起算 5 分鐘。看房者隱藏期間停收更新，原驗證有效時可在公開後重新訂閱。帳號驗證鎖與通知外鍵的相容方式見 [ADR-DRAFT-21](../adr/ADR-DRAFT-21-session-lock-and-party-notifications.md)。
- **驗證**　一次性 PostgreSQL、Redis 驗證 60、115、120 分鐘邊界，模擬排程遲到、通知等鎖、203 隊分批首筆失敗與整批失敗、候選選出後仍有人確認、撤銷先於關團事件送達、等待發言提交、解散與提醒並行、時鐘誤差、關團回滾、訪客過期清除、72 小時名單和 30 天歷史。以 5,000 支隊伍與 50,000 筆聊天檢查索引，另以 20,000 席位資料核對我的隊伍與詳情。新索引與 `party.character_participation_v` 升降版各兩次，隊伍筆數不變。
- **限制**　只在一次性資料庫驗證。實際環境建立索引會短暫阻擋隊伍寫入。先套用 migration，關團功能啟用前需停用舊的訪客清除工作。回滾前先停用依賴檢視表的新版工作。提醒以伺服器寫入時間起算，客戶端離線期間無法保證即時收到。
- **下一步**　合併後進入 3.9，處理訪客過期、合併與示範隊伍。

## 2026-12-14 — AI PR 自動化改用共用流程

- 分支／PR：`codex/shared-ai-pr-workflow`，基於 `develop`，尚未推送或開 PR。
- 完成：以 `ai-pr.yml` 呼叫 `ai-pr-workflow` 的 `v1` 對應提交 `3430a56`，移除兩份舊流程及其 Go 工具。五級判準移入 `AGENTS.md`，分支、可寫目錄、SQL 例外及 Go 驗證留在後端。CI、CodeQL、Demo 部署及前端契約不變。
- 驗證：隔離環境的 `make check`、修正後驗證指令、actionlint、16 組事件與模擬報告檢查通過。可用 Node.js 24 重跑 `.github/tests/ai-pr.mjs`。
- 未完成／已知限制：尚無實際 PR 的端到端結果。目標分支合併新版 `AGENTS.md` 後才會採用完整的專案分級補充。
- 決定：共用流程固定引用完整 SHA，專案設定與升版驗證見 [ADR-DRAFT-22](../adr/ADR-DRAFT-22-shared-ai-pr-workflow.md)。
- 下一步：待本分支進入 PR 階段，確認重審、修正、開單與合併後的分支清理。

## 2026-12-14 — 3.9 訪客生命週期與示範隊伍

- **分支／PR**　`feat/3.9-party-guest-lifecycle` → `develop`。
- **完成**　訪客登出、過期或登入既有會員時，在同一交易離隊、交接或關團、取消訪客申請並清除本人的看房資格。保留會員原有資料和其他看房者的驗證。過期排程補處理先前未釋放的資格。`oneshort seed` 依示範隊伍 ID 只補缺少的快速房或隔天的預約團。
- **決定**　依 Tian 確認的 C84–C87，註冊新會員原地升級，登入既有會員不移轉訪客資料。登入回應以 `guest_ended` 取代 `guest_merge`，只提示一次。訪客發言維持原名和原有期限。交易與清除條件見 [ADR-DRAFT-23](../adr/ADR-DRAFT-23-guest-lifecycle.md)。
- **驗證**　使用一次性 PostgreSQL、Redis 驗證 PIN 與 Discord 登入和註冊、登出、過期、開發用身分切換、已過期但仍待審的申請、隊長交接、舊隊伍補交接、手動佔位、無人接任、看房與聊天保留、多筆登入撤銷、單筆逾時、交易回滾及並行。驗證兩份 migration 升降版、示範資料重跑、同時建立、角色代碼被並行註冊、只補缺少的隊伍及避免影響玩家。以 1 萬個帳號、5 千支隊伍與 1 萬筆訊息核對查詢計畫。
- **限制**　只在一次性環境驗證。先套用 migration，切換登入流程前需停用仍會搬移訪客資料的舊程式。過去已完成的資料搬移無法自動還原。回滾示範隊伍對照前須先保存對照，見 [framework/10 §2.3](../framework/10-deployment-environments.md#23-示範資料)。
- **下一步**　合併後進入 4.1，確認攻略 HTML 清洗、資料表與模板驗證規格。

## 2026-12-14 — 5.1 公會核心與 HTML 清洗

- **分支／PR**　`feat/5.1-guild-core` → `develop`。
- **完成**　建立 `platform/sanitize`（bluemonday 公會富文字白名單、`VisibleRuneCount` 與 Fuzz 測試）與 `platform/crypto` 密碼雜湊（直接使用 `bcrypt` 並由領域層限制 72 位元組上限）；新增 `guild` 資料表與 `party.parties.guild_id` 外鍵、sqlc 查詢、`guild.created`/`guild.updated`/`guild.disbanded` 即時事件、`internal/guild`（建立、更新、解散、查詢、房間權限與解散撤銷快速通道）並掛載至應用程式組裝根，同步更新 `design/04`、`design/05`、`framework/07`、`framework/14` 與 `roadmap`。
- **決定**　移除 `guilds.slug` 全數改用 UUID 路徑；`guild` 採扁平主套件搭配 `domain/` 子套件保護聚合不變量與授權規則；`5.1` 先建 `guild.guilds`、`guild.guild_members` 與 `party.parties.guild_id` 外鍵，解散連動關閉公會隊伍於 `5.2` 串接。
- **驗證**　使用一次性 PostgreSQL 與 Redis 容器驗證結構約束與兩次升降版、用例交易回滾與並行衝突、HTTP 建立／更新／解散／搜尋／分頁與 `password_hash` 不外洩、WebSocket 房間授權與解散撤銷資格、以及 5,000 筆公會列表 `EXPLAIN` 查詢計畫；執行產生碼比對、`golangci-lint`、`archcheck`、`go build` 與單元測試。
- **限制**　僅於本機一次性容器與 `CGO_ENABLED=0` 環境驗證（未啟用 `-race`）。整合測試中既有的 `TestPartyPersonal_ApplicationsByAccount` 與 `TestPartyUpdate_TimeAfterAccountLock/清空預約從取得鎖後算起` 在 Windows 本地時區（`+0800 CST`）下呈現與主分支基準相同的時間物件時區比對差異，非本次變更引入。
- **下一步**　進入 `5.2 公會加入、審核、成員管理、交接與配對支援`。

## 2026-12-14 — 5.2 公會加入、審核、成員管理、會長交接與公會隊伍

- **分支／PR**　`feat/5.2-guild-membership`，從 5.1 的 [PR #101](https://github.com/tian841224/oneshort-backend/pull/101) 合併後的 `develop`（`8a21b5e`）開始。
- **完成**　新增九條公會會員 API、入會申請與審核通知、職務調整與會長轉讓。公會隊伍支援建立、列表、管理、申請、即時訂閱與隊聊資格。離會或被踢時，在同一交易將該帳號的所有角色移出公會內未關閉的隊伍，取消該帳號的待審入隊申請、撤銷其密碼檢視授權，並交接隊長或關團。公會解散時關閉所有未關閉隊伍。
- **決定**　[design/08 C88–C92](../design/08-confirmed-decisions.md) 記錄轉讓後原會長降為一般成員、改制後保留入會申請、隱藏隊伍依 ID 管理、關團唯讀、離會隱藏個人紀錄與隊長交接通知。公會歷史摘要須明確指定 `status=CLOSED`，詳情仍限關團時在隊且現為公會成員的帳號於 72 小時內查看。
- **驗證**　一次性 PostgreSQL 與 Redis、Linux Go 1.27.5。程式與資安複審通過。`go build ./...` 和 `GOFLAGS=-timeout=45m make check` 全數通過（產生碼比對、lint、架構檢查、單元與 `-race` 整合測試）。`internal/app` 耗時 700.187 秒，延長的逾時上限僅套用於本機檢查。已驗證幹部在隊與未入隊時代關隱藏隊伍的通知署名、收件人與關團唯讀限制。涵蓋分身、主機時間差、舊席位及 30 天保留期限。另將爭取最後一個名額、同時轉讓、重新驗證職務、保留原有席位與回滾五個案例打亂順序各跑三次。
- **查詢計畫**　PostgreSQL 16 的 `EXPLAIN (ANALYZE, BUFFERS)` 使用 20 萬筆會員及 20 萬筆待審申請。公會列表、我的公會、成員與待審申請的首頁和次頁分別使用 `guilds_active_list_idx`、`guild_members_mine_idx`、`guild_members_list_idx`、`guild_join_requests_pending_idx`。四個列表的次頁游標都由索引處理，公會人數統計按帳號主鍵查詢，避免逐筆重掃帳號表。另以公開、公會各 2 萬支隊伍驗證預設列表、關團及條件分頁均使用 `parties_guild_status_idx`，個人隊伍與參與歷史使用 `party_members_character_id_idx`，批次席位使用 `party_members_slot_id_idx`。資料含 4,000 筆未結束的舊關團席位。個人歷史缺少人數快照時，從 `party.member_periods_v` 依參與期間計數，使用 `party_members_party_id_idx` 與 `parties_pk`。以在隊、關團、提前離隊共 21 筆驗證人數皆正確。通用與自訂查詢計畫均未循序掃描隊伍或成員大表，各跑八次捨棄首輪後的執行時間中位數分別為 1.17 與 1.22 毫秒。
- **限制與下一步**　完成本機驗證，尚未開 PR 或執行遠端 CI。待 5.2 合併至 `develop` 後，進入 5.3 公告與公會聊天。

## 2026-12-14 — 5.2 公會密碼入會與審查修正

- **分支／PR**　`feat/5.2-guild-membership` → `develop`，[PR #102](https://github.com/tian841224/oneshort-backend/pull/102)。
- **完成**　保留 `6200262` 的訪客過期關團修正。密碼入會在交易外預留帳號與公會、來源 IP 兩層額度並比對密碼。取得鎖後重新確認登入狀態、成員資格與入會設定。設定改變時回 409，超過額度時回 429 與 `Retry-After`。
- **決定**　依 design/08 C93，公會額度獨立於隊伍，只計密碼錯誤。即使 Redis 狀態切換也退還至原始計數。若當時 Redis 無法退還，記錄警告並等額度按時間回補。
- **驗證**　獨立程式與資安複審通過。一次性 PostgreSQL 及 Redis 上的 `go build ./...`、`GOFLAGS=-timeout=45m make check` 通過，涵蓋設定變更、等待鎖時登入到期、額度回補邊界及 Redis 降級與恢復。
- **下一步**　待 GitHub 重審、必要檢查通過且 PR 合併到 `develop` 後再進入 5.3。

## 2026-12-14 — 5.2 減少整合測試重複登入

- **分支／PR**　`feat/5.2-guild-membership` → `develop`，[PR #102](https://github.com/tian841224/oneshort-backend/pull/102)。
- **完成**　公會與隊伍測試改由身分模組在獨立測試資料庫建立免 PIN 會員。登入、PIN、既有角色與示範帳號的驗證仍走 HTTP。保留所有原有案例，新驗證併入既有隊伍測試檔。同步更新 framework/13、14。
- **決定**　維持 Go 每套件 10 分鐘及 CI 工作 20 分鐘上限，保留 `-race`。不更動正式服務、路由或前端契約。
- **驗證**　程式與資安複審通過。單獨以 `-race -tags integration -count=1` 執行 `internal/app`，285 個頂層測試全數通過，耗時從 589.084 秒降至 238.794 秒。幹部代關隱藏隊伍仍涵蓋在隊與未在隊兩種情境。
- **下一步**　依使用者指示直接推送，由 GitHub CI 驗證全專案，合併到 `develop` 後進入 5.3。

## 2026-12-14 — 5.3 公告與公會聊天

- **分支／PR**　`feat/5.3-guild-content` → `develop`。確認 [PR #102](https://github.com/tian841224/oneshort-backend/pull/102) 合併至 `210610e` 後開始。
- **完成**　新增公會公告的查詢、建立、修改、刪除與三種房間事件。幹部只能修改或刪除自己的內容，能單獨置頂或取消置頂任何公告。公會聊天沿用 `chat.send` 與 `chat.message_created`，送出與重送時重驗目前角色和公會資格。
- **決定**　依 design/08 C94–C97，公告保留舊資料，先取最新 50 則再置頂排序。現任成員可讀最近 30 天內最新 100 則聊天，含入會前的訊息。只儲存清洗後 HTML 與原文雜湊。會員的公會發言可達 128 KiB。
- **驗證**　使用一次性 PostgreSQL 和 Redis 驗證公告授權與交易回滾、聊天分頁與去重、保留期限及 migration 升降版。各以 20000 筆測試資料確認公告與聊天歷史使用索引。完整檢查依使用者指示交給 GitHub CI。
- **下一步**　確認本次 PR 通過檢查並合併至 `develop` 後，檢視 5.4 遊戲週期與配對偏好的設計。

## 2026-12-14 — 5.3 測試精簡

- **分支／PR**　`feat/5.3-guild-content` → `develop`，[PR #103](https://github.com/tian841224/oneshort-backend/pull/103)。
- **完成**　合併服務組裝、訪客登入、公會隊伍、隊伍活動及通知的測試檔，從 149 份減為 144 份。重複的空字串登出、角色代碼格式和關團通知檢查沿用既有案例。保留各路由的錯誤碼、回應、通知、回滾和活動時間斷言。
- **決定**　同一用例優先擴充既有測試檔，見 framework/13、14。通知測試依三種登入失效狀態各自建立資料庫，四種異動使用不同帳號、通知及時鐘。正式服務、前端契約、`-race` 與 CI 時限均未變更。
- **驗證範圍**　針對合併與修改的案例打亂執行順序。全部套件由 GitHub CI 驗證。
- **下一步**　確認 #103 已合併至 `develop` 後，檢視 5.4 的遊戲週期、配對偏好、每週確認與 BOSS 設定。

## 2026-12-14 — 5.3 補齊內文驗證與精簡後的測試對照

- **分支／PR**　`feat/5.3-guild-content` → `develop`，[PR #103](https://github.com/tian841224/oneshort-backend/pull/103)。
- **完成**　公會公告新增、編輯和聊天發言都在清洗前檢查內文原文，含零字元時拒絕整筆異動。公會介紹維持既有清洗方式，行為見 design/08 C98。
- **測試對照**　`TestQuickLoginAPI_StatusAndFullLifecycle` 使用 `BAD-CODE` 驗證 HTTP 400、錯誤碼與欄位。`TestMalformedToken_SkipsDatabase/empty_token` 驗證空字串登出不查資料庫且不廣播。`TestPolicy_NotifyOnClose` 同表驗證隊長過期只通知其他成員，不通知隊長或未占隊長席的離隊訪客。移除上述三個重複檢查，不新增測試檔。
- **驗證**　修正前夾帶零字元的公告新增與編輯分別回 201、200，聊天也會發布事件。修正後拒絕異動，公告列表、事件數和聊天紀錄不變。六個套件共 20 個相關頂層測試以 `-race` 和隨機順序執行通過。
- **下一步**　由 GitHub 重審及執行完整 CI，確認合併後再開始 5.4。

## 2026-12-14 — 5.4 遊戲週期、公會 BOSS 設定、角色偏好與候選總覽

- **分支／PR**　`feat/5.4-guild-matching-setup` → `develop`，尚未開 PR。
- **完成**　擴充 `kernel/gamecalendar`（`NextCycle` 嚴格下週一、`Cycle.DisplayEnd`、`SlotTime`、`Contains`、`EncodeBitString`／`DecodeBitString`）；新增 `guild_boss_configs`、`guild_member_preferences`、`guild_weekly_participations` 資料表與 sqlc 查詢；實作 5 條路由（`GET/PUT /guilds/{guildId}/boss-configs`、`GET/PUT /guilds/{guildId}/me/preferences`、`GET /guilds/{guildId}/match-candidates`），並於離會、被踢與解散同交易清除 `guild_weekly_participations` 且保留角色偏好。
- **決定**　依 design/08 C99–C102，`PUT /me/preferences` 改以每角色一筆為單位，不允許空 `boss_ids` 或空 `time_slots`；停用角色於 `GET` 與候選總覽隱藏、編輯其他角色時仍保留資料列；`GET /boss-configs` 開放現任成員讀取、`PUT /boss-configs` 限會長與幹部並採整份取代；`GET /match-candidates` 的 `boss_id` 選填並併入 5.4 完成。
- **驗證**　透過本機 Kiri 啟動一次性 `postgres:16-alpine` 與 `redis:7-alpine` 容器，通過 migration 約束與兩次升降版測試、端到端 HTTP 權限／合併／跨週期／停用角色／離會清理／並發測試，以及 2,500 筆資料的 `EXPLAIN (ANALYZE, BUFFERS)` 查詢計畫驗證（無全表掃描）。另完成 `golangci-lint`、`archcheck`、`check-generated` 與全專案單元測試。本機 Windows 無 cgo 環境，未執行 `-race`。
- **下一步**　待本分支通過審查與合併至 `develop` 後，進入 5.5 配對演算法與黃金測試資料。

## 2026-12-15 — 隊伍、公會配對與共用 PR 流程的審查追蹤

- **分支／PR**　`codex/review-issues-91-107` → `develop`。
- **完成**　補上隊伍成員寫入入口的架構檢查（#95）。共用流程升版、調整設定或修改相容性測試時須在 PR 附手動驗證結果，工具需求見 framework/01 與 ADR-DRAFT-22（#98、#99）。移除無正式呼叫端的遊戲週期函式並釐清公會偏好測試註解（#105、#106）。
- **評估**　訪客登入已改用身分結束流程（#91、#94）。整隊編輯只會以 `REMOVED_BY_EDIT` 移出成員（#93）。保留完整的候選總覽與個人偏好（#107），不變更前端契約。
- **驗證與限制**　直接呼叫產生碼的範例在新增檢查前通過，新增後被攔下。單一公會 300 人各 5 角、每角選 28 或 336 個時段時，7 次本機 HTTP 請求的中位數分別是 23.7 和 30.6 毫秒，未涵蓋正式網路傳輸。
- **下一步**　確認審查修正合併，與 5.5 公會配對演算法核對時段換算的使用情形。

## 2026-12-15 — 5.5 公會配對規格確認

- **分支／PR**　`feat/5.5-guild-match-planner`，尚未開 PR。
- **完成**　同步公會配對規則、隊伍生成條件及 design/08 C103–C108。每週排程附錄改為引用既有 C15 與 design/04 §5.4。
- **決定**　公會共用 Discord 綁定要求，預設不要求。既有隊伍只排除已佔席角色，同日限制只計本次配對。職業上限只計指定席位。優先滿團，入選與隊長依志願、等級及角色 ID 決定。每個角色只列一次配對結果。
- **驗證範圍**　僅同步文件，未變更現行 API 或事件契約。
- **下一步**　5.5 演算法與黃金測試尚未完成。公會配對設定的儲存與建隊留在 5.6。

## 2026-12-15 — 5.5 公會 BOSS 配對演算法與黃金測試

- **分支／PR**　`feat/5.5-guild-match-planner` → `develop`，尚未開 PR。
- **完成**　新增純函式 `domain.BuildMatchPlan`，依時段與志願分配角色，選出隊長，逐角色列出跳過或未配對原因。未變更 API、資料表或事件。
- **決定**　依 design/08 C103–C108 實作。職業需求重疊時比較可行的整隊名單，必要席位都滿足後可用自由席補滿。輸入、輸出與組隊順序見 design/04 §5.2。
- **驗證**　13 組黃金測試正反排列結果一致，涵蓋跨 BOSS 共用候選、職業席位排序、空名冊及清空設定，另驗證無效輸入與四人選三人的 1,792 種職業、帳號組合。公會領域測試通過 `-race` 與隨機順序檢查。
- **下一步**　5.5 合併後進入 5.6，串接公會 Discord 綁定設定、試算與草案、建隊、每週排程及行事曆。

## 2026-12-15 — 5.6 公會配對紀錄、建隊、每週排程與行事曆

- **分支／PR**　`feat/5.6-guild-match-runs` → `develop`，接續已合併的 5.5（#109）。
- **完成**　公會共用的 Discord 綁定設定、配對試算、分週草案、確認建隊、每週四自動配對、生成歷史、個人行事曆與示範公會。
- **決定**　依 design/08 C109–C115 實作。幹部可跨偏好調整名單，確認時重驗資格，已佔席角色剔除後可在隊內調位。開放本週未開打場次補配，排程只重試失敗公會。
- **架構**　配對回應重放前重新檢查職務（ADR-DRAFT-24）。只有配對來源及隊伍對照的兩個跨模組外鍵，額外核對公會及配對批次歸屬（ADR-DRAFT-25）。
- **前端契約**　新增配對與行事曆五條路由，BOSS 設定增加 `require_discord`。新增公會 `guild.match.completed` 和帳號 `guild.match.assigned` 即時事件，欄位見 design/04、05、07。
- **驗證**　並行確認只建隊一次、鎖定後職務與資格異動、降職和離會後重送、同角色跨隊、通知收件範圍、建隊後失敗回滾、跨週補配、時鐘回撥、目錄並行更新、排程重試與示範公會重跑。另驗證整批格式錯誤時的回應大小與欄位位置、1,024 筆合法調整、2,500 筆生成紀錄與隊伍對照的索引，以及一萬支手動隊的升降版。
- **下一步**　5.6 合併後進入 6.1，實作系統公告、跑馬燈及示範公告。

## 2026-12-15 — 6.1 系統公告、跑馬燈及示範公告

- **分支／PR**　`feat/6.1-system-announcements` → `develop`，接續已合併的 5.6（#110）。
- **完成**　系統公告分頁、彈窗、管理端新增與編輯、主要公告覆寫、刪除與清空、跑馬燈替換與清除。`oneshort seed` 首次以示範管理員發布歡迎公告。
- **決定**　依 design/08 C116–C121，列表只把最新三則有效置頂排在最前面，其餘依建立時間排序。主要公告固定取最新有效公告。公開資料改變才通知重讀。
- **架構**　管理查詢與重放重驗目前資格，寫入在同一交易先鎖帳號、再依集合取交易鎖，首次寫入也適用（ADR-DRAFT-26）。公開內容的寫入採用 `BindStrictJSON` 檢查完整請求，避免歧義欄位造成草稿誤發（ADR-DRAFT-27）。
- **前端契約**　新增三條公開查詢、十條管理路由及 `system.announcements.changed`、`system.notice.updated` 事件。置頂使用 `pinned`，欄位與重讀時機見 design/05、06、07。
- **驗證**　跨頁排序、停用遞補、撤權與重放、並行首次覆寫、交易與事件回滾、示範公告重跑不復原、migration 升降版，以及各一萬筆合成資料的查詢計畫。
- **下一步**　6.1 合併後進入 6.2，核對公開問題回報、列表與管理端回覆規則。

## 2026-12-15 — 6.2 問題回報

- **分支／PR**　`feat/6.2-bug-reports` → `develop`，接續已合併的 6.1（#111）。
- **完成**　公開提交與最新 50 筆回報分頁。管理員可查全部歷史、依狀態篩選、讀取詳情及獨立更新狀態和回覆。
- **決定**　依 design/08 C122–C126，標題和描述公開，聯絡方式與回報者欄位只供管理查詢。回覆傳 `null` 清除，重送相同內容不刷新時間。匿名忽略冪等鍵，已登入的回報者可使用同一鍵重送，皆受 IP 限流。
- **架構**　依 IP 限流的公開寫入由路由選用登入者的冪等處理（ADR-DRAFT-28）。已登入者寫入與重放均重驗身分。管理寫入先鎖帳號再鎖單筆回報，管理讀取在同一份快照檢查權限。
- **前端契約**　新增兩條公開路由與三條管理路由，見 design/07。依 C127，這五條及後續待串接的新管理路由先只在整合測試掛載，前端接入時再一併開放。前端送出前須提醒勿在標題或描述填入個資，內容以純文字呈現。
- **驗證**　原文字數、嚴格 JSON、過期與偽造游標、跨身分限流、撤權與重放、失敗重試、同鍵並行提交、時鐘回撥、並行更新、清除帳號、兩次升降版及一萬筆合成資料的查詢計畫。
- **未完成／已知限制**　Telegram 指令在 6.4 實作。會員合併搬移回報屬 7.1，前端接入屬 7.4。
- **下一步**　6.2 合併後進入 6.3，核對封禁、隊伍及公會管理規則。

## 2026-12-15 — 6.3 封禁、隊伍與公會管理

- **分支／PR**　`feat/6.3-admin-actions` → `develop`，接續已合併的 6.2（#112）。
- **完成**　可預先封禁 Discord 身分、列出每輪歷史並解除指定輪次。管理員可查所有隊伍及公會，強制關團或解散。關團、通知、清除聊天及撤銷訂閱沿用既有流程。
- **決定**　依 design/08 C128–C133，禁止封禁管理員。封禁撤銷已綁定帳號的所有登入，保留公會、席位與申請。強制關團使用 `ADMIN`，通知每個在隊帳號且不署名。已關閉或查無回 404，公會已停用或查無仍回 204。
- **架構**　ADR-DRAFT-29 記錄 Discord 身分鎖和帳號鎖的順序。查詢與授權使用同一快照，寫入、重放分別重驗。升版新增 `bans_reason_ck` 與三個列表索引，若舊理由超長或全空白會回滾並保留原文。
- **前端契約**　新增管理路由七條，詳見 design/07。依 C127，只在整合測試掛載。開放前先確認所有 Discord 登入、綁定與合併實例均已支援身分鎖。
- **驗證**　真實 PostgreSQL 與 Redis 驗證身分綁定競爭、封禁及合併、兩裝置連線關閉、降權與重放、兩名管理員同時關團或解散、交易回滾和兩次升降版。並行重點案例以 `-race` 隨機順序重跑八輪。隔離副本移除管理員保護、撤銷廣播及重放驗權，對應測試均能攔下。
- **複審修正**　強制關團先鎖公會，確認並行升職的幹部收到撤銷事件。先移除整批已撤銷的本機登入快取，再逐一廣播。兩者均已重現原本的失敗並通過修正後的測試。另以獨立用戶端中斷及恢復 Redis 連線，確認漏收封禁通知時重連會關閉被撤銷的連線，並驗證管理員保護、提前解禁和等鎖期間到期的紀錄。
- **查詢計畫**　PostgreSQL 16 每類三萬筆合成資料，使用產生碼的 SQL 執行 `EXPLAIN (ANALYZE, BUFFERS)`。共用計畫測試後段游標取 21 筆，隊伍及公會各以 `Index Scan` 走 `parties_admin_list_idx`、`guilds_admin_list_idx`，游標值是 `Index Cond`。封禁歷史以 `Bitmap Index Scan` 走 `bans_created_idx`，單一 Discord 身分查詢的自訂計畫以 `Index Scan` 走 `bans_provider_subject_idx`。
- **未完成／已知限制**　管理操作的前端接入在 7.4 處理。封禁不會清除既有參與紀錄，解禁也不會恢復舊登入。
- **下一步**　6.3 合併後拉取 `develop`，進入 6.4 Telegram 機器人。

## 2026-12-16 — 6.4 Telegram 機器人

- **分支**　`feat/6.4-telegram-bot`，基底 `develop`。
- **完成**　新增 `POST /api/v3/webhooks/telegram`、獨立系統作者、更新編號及每日清理。支援公告、跑馬燈、回報列表、單筆詳情、更新狀態與開發者回覆。保留三個連字號別名。長訊息回覆至同一個人及話題。
- **決定**　design/08 C134–C139 以唯一管理員本人私訊取代群組。群組或他人一律不回覆。網站管理員權限不變。只有單筆回報查詢可使用至少四碼的唯一 UUID 前綴。編號保留七天，已提交的操作不因傳送失敗而重做。
- **架構**　ADR-DRAFT-30 記錄 Origin 的路由例外、驗證、固定系統作者與去重順序。先鎖帳號重驗權限，更新登記、內容異動及公開事件共用同一筆交易。降版若會遺失作者或移除已變更的帳號則中止。
- **前端契約**　新增伺服器專用 webhook。網站 API 和事件格式不變，6.2、6.3 路由依 C127 繼續只在整合測試掛載。
- **驗證**　獨立 PostgreSQL、Redis 與本機 HTTP 伺服器覆蓋升降版、權限、私訊來源、重送、回滾、分段及傳送失敗。指令與交易案例以 `-race` 隨機順序重跑五輪。隔離副本改錯收件人判斷、重送條件及保留天數，三組案例都能偵測差異。
- **複審修正**　補驗提交階段回滾與重試、回報同秒建立時的排序及狀態、已完成回報的回覆、清理時逐交易計數及略過鎖定列、背景回覆與 HTTP 逾時。更新去重明確指定具名主鍵。兩種開關狀態均以獨立測試資料庫啟動實際 API，確認網站回報及管理入口維持關閉。
- **查詢計畫**　PostgreSQL 16 各三萬筆合成資料。未完成回報依狀態用 `bug_reports_status_created_idx` 各取十筆，前綴查詢使用主鍵範圍。清理工作先以 `telegram_updates_received_idx` 選五百筆，再以 `telegram_updates_pk` 刪除。以 sqlc 產生的 SQL 驗證共用計畫。
- **未完成／已知限制**　測試使用替身，未登記正式 webhook，未傳送真實訊息。啟用時須另外設定機器人、密鑰與本人 ID，見 framework/09。
- **下一步**　6.4 合併後拉取 `develop`，進入 6.5 統計並排除 Telegram 系統作者。

## 2026-12-16 — 6.4 Telegram 機器人的 CI 複查

- **分支／PR**　`feat/6.4-telegram-bot`／[#116](https://github.com/tian841224/oneshort-backend/pull/116)。
- **完成**　以 gitleaks v8.30.1 重現 `internal/platform/httpx/webhook_test.go` 的 `generic-api-key` 誤判。該 UUID 供本機測試重複傳入 `Idempotency-Key`，不具登入或授權用途。依 framework/12，只有該規則、該路徑與該行固定測試內容同時符合才排除。
- **驗證**　原測試套用設定後通過。隔離副本分別替換 UUID、路徑及語句，三者各自仍能觸發檢查。未改動執行程式、前端契約或 CI 工作流程。
- **下一步**　確認 GitHub 重新檢查整個 PR 的提交範圍，合併後繼續 6.5。

## 2026-12-16 — 6.5 會員統計與每日在線峰值

- **分支／PR**　`feat/6.5-daily-stats` → `develop`。
- **完成**　公開摘要只計註冊會員，快取一分鐘。後台在唯讀交易內重驗權限並即時查詢會員與所有未關閉隊伍。隱藏及公會隊照算。統計排除 Telegram 系統作者，對應 [#118](https://github.com/tian841224/oneshort-backend/issues/118)。
- **決策**　C140–C144、[ADR-DRAFT-31](../adr/ADR-DRAFT-31-daily-online-peak.md)。不記每日請求數。Redis 只保留當日活動記號、峰值及其首次時間。每日 00:00:30 彙整前一日，只有請求時保存零峰值，沒有紀錄則保留缺日。兩條新路由僅在整合測試掛載。
- **驗證**　以 PostgreSQL、Redis 測試短暫高峰、跨午夜續租、會員合併與封禁、權限撤銷、活動記號降級、六個工作並行補跑、快照約束與兩輪升降版。 在一次性資料庫實測，套用統計 migration 後，直接執行功能更新前的版本，`/readyz` 回 503。以相同程式保留統計 migration 重新建置，則回 200。
- **複審修正**　租約異動、推播與公開唯讀查詢共用 Redis 的最後觀測時間，避免多個實例因時鐘差異重複計入到期租約，保留凌晨租約集合過期前的跨日在線數，補活動記號的跨日競爭。每個整合測試隔離並清理統計鍵。補混合六隊計五隊、八路摘要重新整理、首次與到期後查詢失敗、PostgreSQL 寫入失敗重試。修正 framework/09 的作者常數位置。 補驗同一會員兩個分頁的在線數由 2 降為 1 再降為 0，快照保留峰值 2。同步修正回退指引及 Redis 中斷影響。
- **查詢計畫**　在獨立交易以 PostgreSQL 16 測試十萬筆合成帳號、十萬支隊伍與四千個日期。快照使用 `daily_stats_pk`。兩個總數以全表掃描取得，約 13 及 6 毫秒。進行中隊伍加部分索引約 0.7 毫秒，考量只有管理員查詢，保留現有索引，避免為此增加建隊與關團的寫入成本。
- **未完成／已知限制**　Redis 重啟可能遺失暫存資料，首日只涵蓋啟用後的觀測。回退時保留新表與 migration，只回退功能並建置版本相符的程式，避免 `/readyz` 回 503。降版移除統計表前須先停寫、備份並驗證還原。
- **下一步**　6.5 合併後拉取 `develop`，繼續 7.1 會員帳號合併收尾。

## 2026-12-16 — 7.1 會員帳號合併收尾

- **分支／PR**　`feat/7.1-member-account-merge` → `develop`，基於已合併的 #120。
- **完成**　沿用 Discord 綁定預覽與確認。以同一交易合併會籍、年資與待審入會申請，移轉公會公告署名、通知與回報。保留角色配對偏好、聊天和組隊歷史，清除來源每週確認、快速隊伍看房紀錄及檢視授權，撤銷相關房間訂閱。
- **決策**　C145–C148、[ADR-DRAFT-32](../adr/ADR-DRAFT-32-member-merge-locks.md)。審核等鎖期間申請人改變時，幹部須重新讀取待審單。合併等鎖期間隊伍重新開放而形成阻擋，整筆交易回滾，有效憑證可重試。
- **複審修正**　補齊公會附錄的待審取消規則，會籍寫入指定 `guild_members_pk`。沿用原測試的資料庫，核對聊天發言角色、待審送件時間、已結案的申請及審核人，以及僅目標帳號有隱藏席位時的重新招募與重試。
- **驗證**　使用 PostgreSQL 16、Redis 與 `-race` 驗證會長唯一、待審衝突、公告權限、通知偏好、回報移轉、隊伍重新招募、入會審核與通知並行。強制在移轉回報時失敗，核對資料、登入、事件與憑證全部回滾。產生碼、lint、架構與相關回歸測試通過，完整檢查由 PR 的 CI 執行。
- **查詢計畫**　在一次性資料庫各建 2 萬筆合成帳號、角色、公會、會員、待審申請、公告、隊伍、席位、隊員、看房與授權。以 sqlc 查詢執行 `EXPLAIN (ANALYZE, BUFFERS)`。鎖定公會使用 `guild_members_mine_idx`、申請帳號和公告作者索引，單次約 0.17 毫秒。鎖定隊伍使用角色帳號、成員角色、看房角色與授權帳號索引，單次約 0.26 毫秒。測量不含其他合併步驟。
- **未完成／已知限制**　只適用於新確認的會員合併，不回填過去的合併紀錄。沒有新增路由或事件型別。
- **下一步**　7.1 合併後拉取 `develop`，接續 7.3 監控。

## 2026-12-16 — 7.3 後端監控

- **分支／PR**　`feat/7.3-backend-observability` → `develop`，基於已合併的 #122。
- **完成**　伺服器驗證 OTLP 端點與標頭，追蹤一般 API 與 PostgreSQL 耗時。Demo 另送經篩選的日誌，正式保留 stdout。未設定與 local 都不外送。停機時在獨立期限內送出剩餘批次。
- **決策**　C149、[ADR-DRAFT-33](../adr/ADR-DRAFT-33-backend-telemetry.md)。兩個部署環境取樣 100%，排除健康檢查、指標與 WebSocket。外送路由樣板與追蹤識別碼，省略實際網址、SQL、參數及錯誤原文。
- **複審修正**　固定必要欄位的數量及長度上限。三個套件共用測試追蹤記錄器，接收端逐批解碼日誌。以虛擬時鐘讓兩個佇列同時滿載，重現追蹤用盡期限後日誌處理器無法關閉的問題。改成同時關閉，兩者仍共用 5 秒期限。
- **驗證**　用 `-race`、PostgreSQL 16、Redis 和本機 HTTPS 接收端核對設定、HTTP、資料庫與 OTLP 內容。以 `oneshort all` 驗證八種情境，含設定缺項、重新導向、收集端回 503 及回應延遲。Demo 與正式各 10 次一般請求都收到 10 筆追蹤與對應查詢，只有 Demo 收到日誌。完整檢查由 PR 的 CI 執行。
- **未完成／已知限制**　未接入線上 Grafana Cloud，沒有變更部署、前端 API 或即時事件。取樣率不保證送達率，佇列滿或逾時可能遺失資料。
- **下一步**　7.3a 另案處理監控平台設定、儀表板、Alloy、外部檢查與 Telegram 告警。

## 2026-12-16 — 處理既有 PR 的審查建議

- **分支／PR**　`codex/review-issues-113-125` → `develop`。
- **完成**　拒絕不適用的路由冪等設定（#113），記錄 Telegram 指令交易失敗（#117），讓等待統計摘要的請求可提前取消（#121），以實際 HTTP 日誌驗證 Demo 外送欄位（#125）。
- **無須修改**　分頁轉型的 lint 檢查通過（#115），會員計數已排除系統帳號（#118），Telegram 設定的既有邊界測試通過（#119），回滾測試的資料庫與其他案例隔離（#123）。
- **決策**　路由設定限制見 framework/05，指令失敗日誌與摘要快取行為見 design/06。前端契約不變。
- **驗證**　在隔離環境阻塞會員計數、讓 outbox 寫入失敗，確認等待者可逾時、交易可重送且日誌不含指令。另用副本驗證回滾測試中斷後其他測試仍可寫入，並確認改動存取日誌文字會使外送測試失敗。
- **未完成／已知限制**　#119 未提供具體情境，僅核對所指設定與既有測試。
- **下一步**　追蹤修正 PR 的檢查結果。Demo 部署仍由 #126 另外決定。

## 2026-12-16 — 大廳房間卡、線上成員及私訊（OS-25～OS-28）

- **分支／PR**　`codex/os-25-party-preview`，尚未開 PR。四項 YouTrack 任務已認領。
- **完成**　公開列表與近期活動批次提供房間預覽。線上角色名單先篩選再分頁，租約與有效身分交叉核對。私訊依帳號配對、按初次角色署名，支援清單、已讀、七天歷史、離開與跨分頁同步。
- **決定**　C150–C154、ADR-DRAFT-34。任一方離開就永久禁止。訪客結束、最後角色停用及合併來源退出，合併目標繼承禁止關係，私訊不移轉。
- **驗證**　以隔離的 PostgreSQL 和 Redis 測試房間預覽、租約、私訊收送及身分異動。驗證升降版與已有禁止關係時的降版保護。以合成資料量測批次預覽、在線角色和私訊清單、歷史的查詢計畫。
- **查詢計畫**　`EXPLAIN ANALYZE` 在 6 萬席中以隊伍與席位索引取 20 隊 120 席約 1.17 ms，5 萬個工作階段中以 `sessions_pk` 核對 100 筆及篩選約 1.27 ms。1 萬房、10 萬訊息以 `direct_rooms_low_idx`、`direct_rooms_high_idx` 及 `chat_messages_channel_history_idx` 取清單 21 筆約 0.94 ms，取單房歷史 10 筆約 0.17 ms。均為隔離環境單次量測。
- **未完成／已知限制**　尚未部署或接入前端。需先更新資料庫及所有服務，已有私訊房間時不能直接降版。
- **下一步**　前端依 design/07、design/05 接入，驗收密碼房、重連、唯讀狀態及離開前的永久停止提示。 前端接入時由 `APIRoutes()` 掛載 `Stats.OnlineCharacterRoutes()` 和 `Messaging.DirectRoutes()`，同步更新預設掛載測試。

## 2026-12-17 — 建房時放入房主其他角色（OS-29）

- **分支／PR**　`feat/os-29-party-create-with-characters`，基於 `develop`，尚未開 PR。
- **完成**　`POST /parties` 的 `slots[i].character_id`（選填）可在建房時把房主名下其他啟用角色放進第 2 席起的席位。建房、席位與初始成員在同一交易寫入，第一次讀取為完整名單，列表失效事件只發一次。
- **決策**　C155。分身免職業與等級條件，第一席不能指定，角色不可重複，仍受同帳號即時隊伍排他與六席上限約束。不發入隊事件與個人通知。
- **驗證**　領域單元測試涵蓋指定席位、全員滿席、條件豁免與四種不合法輸入。整合測試涵蓋 2 / 6、六席全滿、八種整筆失敗且不留隊伍、成員或列表事件、即時隊伍衝突、預約不受排他、重送冪等鍵與並行建房只成功一次。
- **影響前端契約**　`POST /parties` 的 `slots[]` 項目新增選填 `character_id`，沒帶時行為不變。
- **下一步**　OS-30 至 OS-34 尚未開始。

## 2026-12-17 — 看房者隊聊（OS-30）

- **分支／PR**　`feat/os-30-visitor-party-chat`，基於 `develop`，尚未開 PR。
- **完成**　公開隊伍（一般與快速）可進房看房。開放房與進房時已通過密碼的房間，看房者可收發隊聊，起點是進房當下最新的訊息編號。新增 `DELETE /parties/{id}/visitors/me` 離房。離房、換密碼、改成需審核、隱藏、關團或身分結束都收回資格並撤銷隊聊訂閱，隱藏與改審核只收回聊天，需重新進房。轉為成員時沿用看房起點。
- **決策**　C156。審核房與公會隊伍只給在隊者，單純驗密碼或送出申請不產生聊天資格。
- **驗證**　領域單元測試涵蓋看房範圍與聊天判斷。整合測試涵蓋起點、密碼房、審核房、離房與重新進房、設定變更撤銷、轉為成員。migration 約束測試涵蓋聊天起點欄位。
- **影響前端契約**　`PUT /parties/{id}/visitors/me` 擴充到一般隊伍；新增 `DELETE /parties/{id}/visitors/me`；`GET /parties/{id}/messages` 與 `party:{id}:chat` 開放給有資格的看房者；撤銷事件在有隊聊資格時用 `rooms` 同時撤銷狀態與聊天。
- **未完成**　OS-31 的加入方式尚未處理，這次以既有 `requires_password`、`requires_approval` 判斷。

## 2026-12-17 — 同步 YouTrack A.4 後端需求至專案文件（OS-31～OS-34、OS-37）

- **分支／PR**　`develop`（直接更新文件）。
- **完成**　透過 YouTrack MCP 核對最新 `develop` 與 `OS-A-1` 及各需求單（`OS-25`–`OS-30` 已隨 PR 合併收錄），將尚未實作的 `OS-31`、`OS-32`、`OS-33`、`OS-34`、`OS-37` 設計草稿同步至 `docs/roadmap.md`、`docs/design/00-overview.md`（Q27–Q31）、`02`、`03`、`04`、`05` 與 `07`。
- **未完成／已知限制**　`OS-31`–`OS-34`、`OS-37` 在 YouTrack 上仍為設計草稿／待討論，需待確認後再寫入 `design/08` 並進入實作。
- **下一步**　確認 Q27（`OS-31` 加入方式三選一）後開始實作。

## 2026-12-17 — 加入方式三選一（OS-31）

- **分支／PR**　`feat/os-31-join-mode-exclusive` → `develop`，尚未 commit、尚未開 PR。
- **完成**　一般與快速隊伍皆強制開放、密碼、審核三選一，禁止密碼與審核並存。移除 `Policy.PasswordAndApprovalMayCoexist`，改於領域層統一驗證建立與局部編輯的合併後最終狀態；新增 migration `20261217133000_party_join_mode_exclusive.sql`，將 `parties_quick_auth_ck` 替換為 `parties_join_mode_ck`。同步調整原並用密碼與審核的既有整合測試，並補齊建立、局部編輯衝突、原子切換與隱藏獨立性測試。
- **決策**　C157。確認 Q27–Q31 方向；OS-31 不轉換開發期舊資料。
- **影響前端契約**　`POST /parties` 與 `PATCH /parties/{partyId}` 不再接受一般隊伍同時開啟 `requires_password` 與 `requires_approval`（回 400 `PARTY_INVALID`，欄位 `requires_approval`）；由密碼切為審核或由審核切為密碼須於同一 `PATCH` 明確關閉原方式。
- **下一步**　完成 `OS-31` commit／PR 合併後，依序進入 `OS-33` → `OS-32` → `OS-34` → `OS-37`。

## 2026-12-17 — 單一位置開關與指定位置直接加入（OS-33）

- **分支／PR**　`feat/os-33-slot-toggle-and-direct-join` → `develop`，尚未 commit、尚未開 PR。
- **完成**　`party.party_slots` 新增 `is_open` 招募開關（migration `20261217145000_party_slot_is_open.sql`），只有房主可切換未佔用席位，保留順序與條件且全關不解散；已關閉席位不計入公開預覽缺額、列表篩選與可申請位置，切換同步更新版本並重判待審申請。一般房建立、增修席位與整隊編輯不再採用 `is_required`，`BestSlot` 移除 `is_required` 優先權（公會自動配對規則不變）。`POST /parties/{partyId}/members` 擴充支援一般與快速開放房及密碼房（沿用 `party_password_grants` 或進房驗證授權）與選填 `slot_id` 指定席位直入，目標席位不可用時拒絕且不改配其他席位。
- **決策**　C158。新增錯誤碼 `PARTY_SLOT_CLOSED`（409）。
- **影響前端契約**　席位與公會席位摘要新增 `is_open`；`POST /parties`、`POST /parties/{partyId}/slots`、`PATCH /parties/{partyId}/slots/{slotId}`、`PUT /parties/{partyId}` 支援 `is_open` 並忽略一般房 `is_required`；`POST /parties/{partyId}/members` 開放一般免審核房使用並新增選填 `slot_id`（目標席位已關閉回 409 `PARTY_SLOT_CLOSED`）。
- **下一步**　`OS-33` 合併後接續 `OS-32` → `OS-34` → `OS-37`。

## 2026-12-17 — 契約匯出（7.2a，ADR-DRAFT-35 第一個 PR）

- **分支／PR**　`feat/contract-export` → `develop`，尚未 commit、尚未開 PR。
- **完成**　`httpx.Route` 新增 `Request`、`Query`、`URI`、`Response`、`Status`／`Statuses`、`Errors` 與 `httpx.NoBody`、`httpx.NoContent`，117 條路由全部補齊（Telegram webhook 是伺服器對伺服器，不輸出到契約）。`realtime` 匯出 `ClientFrame`、`AckFrame`、`ErrorFrame`，`ClientOpHandler` 新增 `Contract()`。新增 `scripts/contractexport` 以反射輸出 `api/openapi.json`（OpenAPI 3.1），路由缺宣告、型別無法對應或名稱衝突時失敗；錯誤碼掃描抽成 `scripts/internal/errcodes` 與 archcheck 共用。`make contract`、`make check-contract` 納入 `make check` 與 CI。
- **決策**　使用者確認 ADR-DRAFT-35 分兩個 PR：本 PR 做宣告、匯出與靜態檢查，執行期核對列為 7.2b；列舉性的 `string` 欄位列為 7.2c。使用者另確認兩項規格調整：`Errors` 宣告的錯誤回應改輸出 `anyOf`（多帶欄位的回應也符合 `Problem`，`oneOf` 會判為不合格）；可 null 規則細分為回應的指標、請求中非必填的指標與 `opt.Optional` 可為 null，請求中必填的指標及查詢、路徑參數不可為 null。
- **驗證**　匯出器單元測試以 fixture 涵蓋命名、必填、可 null、binding、列舉、錯誤回應與即時事件規則，並以專案實際輸出抽查 ADR 驗證方式列出的例子；openapi-typescript 7.13.0 轉換成功，`RealtimeEvent` 可依 `type` 縮小型別。
- **影響前端契約**　新增 `api/openapi.json` 作為 API 使用端的契約來源；API 行為不變。
- **下一步**　7.2b 執行期核對。

## 2026-12-18 — 處理審查建議 Issue（#129–#146）

- **分支／PR**　`claude/magical-maxwell-ksb92u` → `develop`。
- **完成**　整隊編輯「已佔用席位不能關閉招募」的檢查抽成共用函式（#138）。看房者隊聊的換密碼、改審核與隱藏三條路徑，補上重新進房後不補發資格失效期間訊息的斷言（#134）。契約匯出器的檔頭與測試註解移除 ADR 編號，改寫成描述行為（#145）。
- **補記 2026-12-17 的前後端文件分離（#139，#143）**　前端改由獨立 repo 維護架構、決策與部署文件，本 repo 只保留 API 契約事實與共用資源（網域、Origin 白名單、監控 stack）。受影響文件：ADR-DRAFT-10（前端監控移出範圍）、ADR-DRAFT-35（交付對象改為 API 使用端）、ADR 索引、framework/05、07 §5.1（改寫為回應內容契約）、08（E2E 不在本 repo）、10、11（移除 Faro、`@vercel/otel` 與 Vercel 額度）、roadmap（移除「前端並行」，改寫 7.4、7.7）。
- **無須修改**　回報送出前的個資提醒仍記錄在 design/06、design/07 與 C122，且 design/06 把它列為回報路由開放的條件（#141）。framework/10 開頭已註明前端欄位只記錄平台與網域、前端部署不在範圍，7.7 只列後端元件，兩者一致（#142）。framework/07 §5.1 刪除的是前端自身的渲染規則，後端安全標頭與回應內容契約保留（#140）。progress log 只能在檔尾追加，既有紀錄的分支狀態是撰寫當下的快照（#146）。migration 失敗會在部署第一步中止、不上線新版，C157 已決定不轉換開發期資料（#136）。線上角色名單的成本屬待量測的推測，路由尚未掛載（#129）。
- **驗證**　`make check` 通過；並以 PostgreSQL 16 與 Redis 個別確認 `TestReplacement_IsOpen` 與 `TestPartyVisitorChat_*` 通過。
- **未完成／已知限制**　下次 `develop` → `demo` 部署前，先在 Demo 資料庫確認 `party.parties` 沒有 `requires_password` 與 `requires_approval` 同時為 true 的資料，否則 `parties_join_mode_ck` 的 migration 會失敗。7.5 壓力測試目前未列線上角色名單。
- **下一步**　追蹤本 PR 的 CI 與審查結果。

## 2026-12-19 — 大廳快速加入、站內通知與看房契約說明

- **分支／PR**　`docs/lobby-join-notifications`，基於 `develop` 的 `ea9b3ef`，尚未開 PR。
- **完成**　核對已合併的看房隊聊（OS-30）、加入方式三選一（OS-31）、逐席招募與指定入席（OS-33）。修正一般房看房、進房驗證、隊聊起點、撤銷範圍與空位全關的說明。現有 `partyEnterQuickParty` 也適用公開一般隊伍。
- **決策**　Q28、Q30 已確認。快速加入記入 C159，站內通知的 C160 與 ADR-DRAFT-36 隨 OS-34 分支提交。快速加入沿用大廳篩選，搶位失敗改試下一間合格房。站內通知依原收件資格送達，移除偏好篩選與偏好 API。
- **驗證**　核對 Go 路由、權限、相關整合測試案例、OpenAPI 與前端流程，檢查文件連結及差異。純文件免跑程式測試。
- **未完成／已知限制**　OS-32、OS-34 尚待實作，現行程式與匯出契約未變更。YouTrack 尚未同步。
- **下一步**　實作 OS-32 時補齊跨房加入契約與並行搶位測試。OS-34 另案驗證舊會員、訪客及合併後的收件結果，再同步匯出契約。

## 2026-12-19 — B-008／OS-32 公開開放房頻道與跨房快速加入

- **分支／PR**　`feat/os-32-lobby-quick-join`，基於 `develop` 的 `ea9b3ef`，尚未開 PR。
- **完成**　公開列表的開放房卡片顯示遊戲頻道，詳情維持原權限。大廳快速加入在單一交易內鎖定帳號與目前角色，選房後重驗原篩選，搶位失敗釋放該輪隊伍鎖再試下一間。成功時沿用直接入席、取消失效申請及事件流程。
- **影響前端契約**　新增 `POST /parties/quick-join`，回傳 `party_id` 與 `slot_id`。建立、編輯與詳情移除 `show_channel_on_card`，保留舊資料庫欄位。見 design/03 §15、design/07、C159。
- **驗證**　精準整合測試涵蓋公開卡片、篩選排序、訪客連點、等鎖期間切換目前角色和最後一席被搶走。完整 `make check` 通過。PostgreSQL 17 模擬 1,000 間公開招募房與 6,000 個席位，指定目標的候選查詢回傳 250 間，單次 EXPLAIN ANALYZE 執行時間為 9.406 ms。
- **下一步**　合併後同步前端契約與串接驗收。B-010 在獨立分支 `feat/os-34-in-app-notifications` 實作。

## 2026-12-19 — 站內通知全部接收（B-010／OS-34）

- **分支／PR**　`feat/os-34-in-app-notifications`，B-008 的 PR #148 合併後，已整合 `develop` 的 `77333f4`。
- **完成**　`messaging.Notify` 依事件指定的收件人直接寫入通知與 outbox。移除通知偏好查詢、篩選、設定讀寫及 HTTP 路由。登入與合併不讀取或移轉偏好，原通知的已讀狀態和七天期限不變。
- **決策**　C160 與 ADR-DRAFT-36。保留原偏好資料表，無須 migration。Discord 私訊及行銷通知不在調整範圍。
- **影響前端契約**　移除 `GET`、`PUT /me/notification-preferences`，舊請求回 `404 REQUEST_NOT_FOUND`。原通知 API 與 `notification.created` 欄位不變。前端須移除偏好入口與訪客本機篩選。
- **驗證**　先以舊偏好關閉的帳號重現漏收及舊端點仍可用。通知、訪客登入、會員合併、隊伍申請與離隊、公會審核、WebSocket 與閒置提醒的指定整合測試已通過，已核對產生碼、契約與 lint。整合 #148 後另以隔離副本驗證兩方都曾關閉通知時，快速入隊及重送後，隊長的入隊通知和申請人的自動取消通知都只有一筆，各自的帳號房也各收到一筆通知事件。
- **下一步**　使用端更新契約並驗收，確認收件清單與未讀數符合後端結果。

## 2026-12-19 — 大廳後端需求與 YouTrack 對照

- **分支／PR**　`feat/os-34-in-app-notifications`，以 `develop` 的 `77333f4` 核對。
- **完成**　B-001～B-004（OS-25～OS-28）見 [#128](https://github.com/tian841224/oneshort-backend/pull/128)，B-005（OS-29）見 [#132](https://github.com/tian841224/oneshort-backend/pull/132)。B-006～B-009 依序見 [#133](https://github.com/tian841224/oneshort-backend/pull/133)、[#135](https://github.com/tian841224/oneshort-backend/pull/135)、[#148](https://github.com/tian841224/oneshort-backend/pull/148)、[#137](https://github.com/tian841224/oneshort-backend/pull/137)。B-010（[OS-34](https://tian.youtrack.cloud/issue/OS-34)）的站內通知調整在本分支完成。
- **契約**　一般房與快速房共用進房端點。密碼驗證授權適用檢視詳情及直接入席，看房與隊聊另須進房。已同步隊伍流程表與 roadmap。
- **驗證與範圍**　逐項核對後端合併紀錄與文件。前端串接、畫面驗收及部署另計。

## 2026-12-19 — 契約列舉補齊（7.2c）

- **分支／PR**　依使用者指示與 7.2b 合併為 `feat/7.2-contract-enums-and-runtime-check` → `develop`，同一個 PR。基於 `develop` 的 `77333f4`，已合併 OS-34 之後的 `develop`（`ed216cc`）。
- **完成**　roadmap 列出的請求、查詢與回應欄位由 `string` 改為具名型別，契約輸出 `enum`；handler 仍以 `Parse*(string(v))` 驗證，錯誤碼與大小寫處理不變。新增 party `MemberRole`、`ApplicationStatus`、`HiddenReason`、`IdleStage`，guild `MatchMode`、`MatchStatus`、`JoinRequestDecision`，identity `AccountKind`，以及只有 `now` 的列表時間範圍型別；moderation 透過 `party.Status` 別名引用隊伍狀態。匯出器新增 `contract` tag（`nonnull`、`pattern=…`）與即時事件欄位的列舉登記表（`scripts/contractexport/enums.go`），登記失效時匯出失敗。頻道格式改由 `domain.ChannelPattern` 提供，並以測試確認契約宣告一致。
- **決策**　沿用 ADR-DRAFT-35，不使用 `binding:"oneof"`，避免改變錯誤碼；事件 payload 不能引用業務模組型別，所以在匯出器登記列舉來源。規則補記於 ADR-DRAFT-35 決策第 3 點與 framework/05。
- **影響前端契約**　只影響產生的型別：列舉欄位改為字面值聯集，`contract:"nonnull"` 的欄位不再可為 null，遊戲頻道加上 `pattern`。API 行為不變。
- **未完成／已知限制**　請求列舉列出型別的全部值，用例可能再縮小：`changeGuildRoleRequest.role` 不接受 `LEADER`，`GET /guilds/{guildId}/match-runs` 的 `status` 只接受 `GENERATED`，`GET /parties` 公開模式的 `status` 只接受招募中與已滿員（伺服器另外不分大小寫）。已寫進 ADR-DRAFT-35。除 roadmap 列出的欄位外，隊伍設定與席位編輯、公會公告、配對設定與配對覆寫中拒絕 null 的欄位也一併標示。
- **下一步**　同一個分支接著做 7.2b 執行期核對。

## 2026-12-19 — 契約執行期核對（7.2b）

- **分支／PR**　與 7.2c 同一個分支 `feat/7.2-contract-enums-and-runtime-check` → `develop`、同一個 PR（使用者指定合併處理）。
- **完成**　`httpx.MountOptions` 新增只在測試設定的 `Contract`：開啟時記錄 `Bind*` 實際綁定的型別、handler 是否執行與回應，比對路由宣告，重放前的權限檢查不列入。`internal/testkit` 新增契約核對器，以 `api/openapi.json` 驗證回應的狀態碼、必填欄位、型別、列舉、格式與未宣告的欄位，只支援匯出器產生的關鍵字。`internal/app` 的整合測試組裝一律開啟，設定 `ONESHORT_CONTRACT_COVERAGE` 時輸出沒有測試打到的路由。開啟後修正一處不一致：配對生成重放前的權限檢查綁定 `guildURI`，被誤計為 handler 的綁定。補上 `password-checks` 帶不合法隊伍 ID 在路徑參數就回 400 的整合測試。
- **決策**　不符時呼叫該測試的 `t.Errorf`，不改變回應本身。補測清單由環境變數產生，不常駐輸出。
- **補測清單**　契約中 115 條路由都有 HTTP 整合測試打到（含測試自行掛載的未掛載路由與開發路由），目前沒有缺少測試的路由。
- **影響前端契約**　無。
- **下一步**　追蹤本 PR 的 CI 與審查結果。

## 2026-12-19 — 契約宣告標頭（B-011／OS-38）

- **分支／PR**　`feat/os-38-contract-headers`，基於 `develop` 的 `fa77001`，尚未 commit 或開 PR。
- **完成**　`api/openapi.json` 宣告 `Idempotency-Key`（選填 UUID）、`X-Oneshort-Session`、`Idempotent-Replayed` 與 `Retry-After`。`httpx.Route` 新增 `AcceptsIdempotencyKey()`，`Mount` 與匯出器共用同一個判斷；新增 `SessionChanged` 欄位，標在建立訪客、登出、快速登入、Discord 登入回呼、確認帳號合併與開發用登入。每條路由的 429、503 引用共用回應並宣告選填的 `Retry-After`。testkit 契約核對器檢查回應帶的這三個回應標頭在對應狀態碼都有宣告。CORS 另開放 `Idempotent-Replayed`。
- **決策**　補記於 ADR-DRAFT-35 決策第 1、2、4 點。冪等中介層只要交易 commit 就存下回應、不看狀態碼，所以接受冪等鍵的路由每個回應都宣告選填的重放標頭（綁定 Discord 時先寫入合併確認憑證再回 409）。framework/05 §8 同步修正「錯誤不快取」的說法。
- **影響前端契約**　只新增標頭宣告，API 行為不變。66 條寫入路由中，64 條接受 `Idempotency-Key`，依 IP 限流的 `POST /auth/quick-login`、`POST /guest-sessions` 不接受。
- **驗證**　`final-check` 通過：產生碼、契約、lint（以 LF 換行的副本執行，避開 Windows 工作樹 CRLF 造成的 gofumpt 誤報）、單元測試與完整整合測試。拿掉建立訪客的 `SessionChanged` 後，整合測試回報未宣告的標頭；以同一個鍵重送綁定 Discord 拿到重放的 409，契約核對通過。
- **未完成／已知限制**　本機沒有 gcc，整合測試未加 `-race`。整合測試略過 `TestSecurityHeadersOnEveryResponse`（本機 AdGuard 改寫 CSP）與 `TestPartyPersonal_ApplicationsByAccount`、`TestPartyUpdate_TimeAfterAccountLock`（Windows 時區），三者在乾淨的 `develop` 上同樣失敗。`/ws` 握手不在 `paths`，它的 `Retry-After` 不在契約中。
- **下一步**　commit、開 PR，合併後依序處理 OS-39、OS-40。

## 2026-12-19 — 契約補齊欄位限制（B-012／OS-39）

- **分支／PR**　`feat/os-39-contract-field-limits`，基於 `develop` 的 `7db6073`（OS-38 的 PR #155 合併後）。
- **完成**　`contract` tag 改為以逗號分隔多個鍵，新增 `minLength`／`maxLength`／`minimum`／`maximum`／`minItems`／`maxItems`，`pattern` 必須放最後；新增 `doc` tag 輸出為欄位說明。identity、party、guild、messaging（含 WebSocket `chat.send`）、moderation 與 stats 的請求欄位都宣告了後端實際驗證的限制，分頁 `limit` 為 1–100、`cursor` 最多 512 字；角色代碼以去掉前後空白後的 1–8 碼宣告。`testkit.ContractLimitTags` 列出帶限制的欄位，各模組的 `http_contract_test.go` 以領域常數核對。驗證程式中寫死的數字抽成具名常數（公會公告、審核理由、席位暫代名稱、問題回報、封禁），`page.MaxCursorLen`、party 與 guild domain 的 `MaxJobClassIDs` 改為匯出，guild 根套件新增 `MaxNameLen`，identity 的角色名稱上限改為匯出的 `MaxCharacterNameLen`。保留在 `binding` 的界線另由 `testkit.BindingLimitTags` 核對。
- **決策**　使用者確認：清理 HTML 後才計算長度的欄位以清理後 HTML 的上限宣告原文 `maxLength` 當近似值，可見字數寫在說明；範圍包含所有有限制的請求欄位；置頂公告與跑馬燈拆成 `putAnnouncementRequest`、`putNoticeRequest`。宣告原則補記於 ADR-DRAFT-35 決策第 3 點與 framework/05。
- **影響前端契約**　請求 schema 新增上下限與 `description`，API 行為不變。`ModerationPutContentRequest` 拆成 `ModerationPutAnnouncementRequest`（4000 字）與 `ModerationPutNoticeRequest`（240 字）。`PUT /admin/announcements/primary` 與 `PUT /admin/notice` 已掛載，使用端要改用新的 schema 名稱。
- **未宣告數字、只寫說明**　隊伍與公會密碼的下限（未啟用密碼時接受空字串）、取決於其他欄位或狀態的規則（最低不高於最高等級、count 總和、公會容量、草稿隊伍數）、陣列元素的數值範圍（配對時段 0–335）。
- **範圍外的發現**　大廳篩選（`GET /parties` 與 `POST /parties/quick-join`）的 `level`、`job_class_id`、`target` 沒有驗證，補上會改變 API 行為，待使用者決定是否另開卡。
- **下一步**　開 PR，合併後處理 OS-40。

## 2026-12-19 — 席位條件語意寫進契約（B-013／OS-40）

- **分支／PR**　`feat/os-40-slot-condition-docs`，基於 `develop` 的 `7af5486`（OS-39 的 PR #156 合併後）。
- **完成**　隊伍席位的建立與編輯請求（`slotRequest`、`slotEditRequest`），以及席位、公會列表席位與空缺回應（`slotResponse`、`SlotSummary`、`Vacancy`）的 `job_class_ids`、`min_level`、`max_level` 以 `doc` tag 寫明語意：職業是 OR 條件、只比對 ID 完全相同、不依轉職線，空陣列代表不限職業；等級含邊界，`null` 代表該側不限；只在申請、加入或換到其他席位時檢查，隊長席位與隊長放入自己的角色不受此限。請求欄位保留 OS-39 的驗證說明。補上席位資格的下限邊界與同一條轉職線不符合的單元測試。
- **決策**　C161（使用者確認維持只比對職業 ID，房主多勾職業即可達到同樣效果）。design/03 席位條件同步。
- **影響前端契約**　只新增欄位說明，API 行為不變。前端選角以職業 ID 完全相符與含邊界的等級預檢，不需要後端另外提供逐角色入席資格。
- **下一步**　開 PR。OS-38～OS-40 三張卡至此完成。

## 2026-12-19 — 大廳篩選驗證（B-014／OS-41）

- **分支／PR**　`feat/os-41-lobby-filter-validation`，基於 `develop` 的 `3dd3e24`（OS-40 的 PR #157 合併後）。
- **完成**　大廳列表 `GET /parties` 與快速加入 `POST /parties/quick-join` 共用的篩選新增三項驗證：`job_class_id` 必須是存在的職業，`target` 去掉前後空白後最多 64 字，只有空白的 `target` 視為沒有篩選目標（原本會用空字串比對而回空列表）。契約補上 `level`（1–200）、`job_class_id`（≥0）、`target`（≤64）的限制與說明。
- **更正**　OS-39 盤點與 OS-41 卡片誤寫這三個欄位完全沒有驗證；實際上 `validateFilter` 早已拒絕 `level` 超出 1–200 與負數 `job_class_id`。
- **決策**　C162（使用者確認：不合法回 400、職業要檢查存在、目標上限 64 字、只有空白不篩選）。design/03 列表篩選同步。
- **影響前端契約**　`GET /parties` 查詢參數與快速加入請求的三個欄位新增限制與說明；不存在的職業、超過 64 字的目標改回 400，只有空白的目標改為不篩選。
- **下一步**　開 PR。

## 2026-12-20 — 角色頭像與公會圖示代理驗證（B-015／OS-42，OS-37 的後端部分）

- **分支／PR**　`feat/os-42-image-proxy`，基於 `develop` 的 `6adc16e`（OS-41 的 PR #158 合併後）。
- **完成**　新增 `internal/platform/imagefetch`：撥號時只允許公開位址，每次重新導向重新檢查（最多 3 次），不使用環境變數代理、不帶 cookie，總逾時 5 秒，容量上限 524,288 位元組，以檔頭判斷 PNG、JPEG、GIF、WebP 與長寬（各最多 4096）。角色新增 `avatar_url`（migration `20261219120000`），角色與公會圖示在建立、更新前於交易外實際讀取。新增 `GET /characters/{characterId}/avatar`、`GET /guilds/{guildId}/icon`（公開，`media_image` 限流，成功快取 1 小時，失敗 404 `MEDIA_IMAGE_NOT_AVAILABLE`）與 `POST /media/previews`（session，`media_preview` 依 IP 限流，儲存新連結時也扣同一份額度；重送與已存值相同的連結不重新讀取）。契約新增 `httpx.Image` 圖片回應，testkit 核對器不把圖片當 JSON 解碼；錯誤碼新增 `MEDIA` 範圍。整合測試預設注入 `imagefetch.Fake`。
- **決策**　Q31 確認（C163、ADR-DRAFT-37）：後端代理讀取、支援四種格式（新增 `golang.org/x/image`，連帶升級 `x/sys`、`x/text` 小版本）、預覽路由、前端一律請求代理路由不加 `has_avatar`、瀏覽器快取 1 小時。
- **影響前端契約**　新增三條路由與 `MEDIA_IMAGE_*` 三個錯誤碼；角色的建立、更新請求與回應新增 `avatar_url`；公會 `icon_url` 儲存前會實際讀取，不可讀或超過容量改回 400。
- **已知限制**　Discord 附件連結會到期，到期後改顯示預設圖；原圖變更最多 1 小時後反映；讀取失敗的 404 不快取，每次顯示都會重新連外。讀取在交易外、權限與擁有者檢查在交易內，所以權限不足的更新仍可能先連外讀取一次；儲存新連結與預覽共用 `media_preview` 的 IP 額度（每分鐘 10 次）。使用者自己改圖後，前端以 `?v=<updated_at>` 避開快取。只解析檔頭不完整解碼。
- **下一步**　開 PR，合併後把 OS-42 改成 Complete，並在 OS-37 註明後端已就緒。

## 2026-12-20 — 架構審查修正第一批：安全與登入

- **分支／PR**　`fix/architecture-review-security`，基於 `develop` 的 `7aac8ff`。架構審查報告（工作目錄未提交的 `docs/architecture-review.md`）逐項核對後，確定成立的問題分三批修正，這是第一批。
- **完成**　session 防洪改為同一個已知無效 token 只計一次（C-3）；WebSocket 私密房間訂閱新增 `ws_subscribe` 限流（H-8）；關機時 `/readyz` 先下線，HTTP 與 WebSocket 並行收尾（H-6）；拒絕 Supabase Transaction Pooler（H-5）；Telegram 陌生人訊息在限流前忽略（H-12）；快速登入看帳號不看角色（H-13）；變更既有 PIN 須驗證舊 PIN 並重新登入，第一次設定不撤銷 session（場景 #5）；第一個角色自動成為目前角色（場景 #6）；撤銷 session 的實例直接關閉自己的連線（M-1）；公開查詢改依 IP 限流（M-6）；換發 session 的路由不處理冪等鍵（M-7）；對方離開私訊後仍可標記已讀（M-10）；移除未使用的通知類型（M-13）；`/me` 帶角色 `updated_at`；三個外鍵索引與頭像 `https://` 約束；session 查詢補帳號狀態過濾；SSRF 封鎖網段、cookie `Max-Age` 進位、CORS `Vary: Origin` 等低風險修正與文件同步。
- **未完成／已知限制**　本機沒有 cgo，整合測試未加 `-race`；`TestSecurityHeadersOnEveryResponse`、`TestPartyPersonal_ApplicationsByAccount`、`TestPartyUpdate_TimeAfterAccountLock` 因本機 AdGuard 改寫 CSP 與 +08:00 時區，在未修改的 base 上也失敗。
- **做了哪些小型決定**　C164–C168、C170、C171，C135 更新（design/08）；私訊分身可被推知為已知取捨（design/05）。
- **下一步**　第二批（隊伍：C-1、C-2、H-14、H-15、H-17、H-18、H-19、M-18、C169）與第三批（公會與資料庫）依序開 PR；另規劃移除帳號合併（H-9）、歷史資料只保留七天、頭像代理改版（H-1）。

## 2026-12-20 — 架構審查修正第二批：隊伍

- **分支／PR**　`fix/architecture-review-party`，基於第一批 `fix/architecture-review-security`（PR #161，已合併），開 PR 前合併 `develop` 的 `d20aece`。另併入 #161 審查後的 PIN 修正與 framework/10 的 CDN 快取前提。
- **完成**　建隊時隊長與同行角色依 ID 升序上鎖，不再與替換隊伍互相死鎖（C-1）；閒置掃描關閉公會隊伍先鎖公會（C-2）；免審核密碼房以密碼申請自動入隊時記下密碼已驗證（H-14）；入隊與閒置掃描一併鎖定看房發言者，看房者隊聊算隊伍活動（H-15、C80）；替換隊伍時未改變的 `is_open` 不要求隊長權限（H-17）；快速加入最多嘗試 10 支並排除已被踢達上限的隊伍（C172）（H-18）；移除手動佔位時離開時間不早於加入時間（H-19）；預約時間在現在之前 1 分鐘內視為立即開始，交易在比對密碼前失敗時退回密碼錯誤額度（M-18、C169）；清除過期密碼授權改用 `SKIP LOCKED` 並重驗過期（M-21）。
- **未完成／已知限制**　與第一批相同：本機整合測試未加 `-race`，三個環境相關測試略過。
- **其他**　並發設定 PIN 時，交易外讀到沒有 PIN、取得帳號鎖時已被設定的請求改為重跑一次並先預扣節流，錯誤的舊 PIN 會計入 PIN 錯誤節流（#161 的 Claude 審查 F1）。framework/10 的頭像與公會圖示 CDN 快取補上前端只用不帶 `crossorigin` 的 `<img>` 載入的前提與驗收步驟。
- **做了哪些小型決定**　C80 補上看房者、C169、C172（design/08）；design/03、framework/04 同步。
- **下一步**　本批 PR（#164）合併後開第三批（公會與資料庫）。

## 2026-12-20 — 移除帳號合併（H-9，C173）
- **分支／PR**：`feat/remove-account-merge`，開 PR 前合併 `develop` 的 `b124df9`
- **完成**：
  - 一個 Discord 只能綁在一個帳號。綁定已被其他帳號綁定的 Discord 回 409 `IDENTITY_DISCORD_TAKEN`，封禁先於衝突判斷，衝突不撤銷任何 session。
  - 移除合併預覽、`merge_token`、`POST /me/account-merges`、`identity.auth-cleanup` 與各模組的 `MergeAccounts`；新 migration `20261220120000_identity_drop_merge_intents.sql` 刪除 `identity.merge_intents`。`identity.Wire` 改為 `(parties, messaging)`。
  - 保留 `accounts.merged_into` 與所有未合併過濾，既有已合併帳號維持原狀。
- **未完成／已知限制**：`identity.direct_peers_v` 已沒有查詢使用，依決定保留。
- **做了哪些小型決定**：C173（design/08）；`/me/identities/discord` 不再宣告 409 的 `Errors`，改由 `ErrorCode` 列舉涵蓋；ADR-DRAFT-32 標記取代。
- **下一步**：其餘架構審查項目依序處理。

## 2026-12-20 — 架構審查修正第三批：公會

- **分支／PR**　`fix/architecture-review-guild`，基於 `develop` 的 `b124df9`（第二批 PR #164 合併後），開 PR 前合併 `develop` 的 `13edeea`（#166 移除帳號合併）。
- **完成**　排程週配對時，預讀名冊之後才送出偏好的帳號不參與這次配對，公會不再整個失敗（H-4）；公會簡介與公告的原始 HTML 超過契約上限（4000、20000 字）時在清洗與讀取圖示前回 400（H-10）；建立與編輯公告的冪等重放先確認仍是有效成員（H-11）；每週偏好的 `items`、`boss_ids`、`time_slots` 加上數量上限（M-19）。另併入 #164 審查後的修正：整隊編輯新增一開始就關閉招募的席位視同切換開關，限隊長（C158 補充）。
- **未完成／已知限制**　本機整合測試未加 `-race`，三個環境相關測試略過。大公會配對批次化（H-3）、歷史資料只保留七天、頭像代理改版（H-1）另案處理。
- **做了哪些小型決定**　C158 補充（design/08）；design/03、design/04、design/07、ADR-DRAFT-24 同步。
- **下一步**　開本批 PR；之後依序處理歷史資料保留、H-1、H-3。

## 2026-12-20 — 歷史資料只保留七天（架構審查 H-20 保留期部分）

- **分支／PR**　`feat/history-retention-7d`，基於 `develop` 的 `d20aece`，開 PR 前改接到 `develop` 的 `13edeea`（含 #164、#166），再合併 `develop` 的 `9a5eb57`（#169）。
- **完成**　新增 `party.closed-retention`（04:45，每批 100 支，先刪公會配對對照再整隊刪除）、`guild.match-run-retention`（05:00）、`identity.ban-retention`（05:15）、`platform.job-runs-retention`（05:30，由 `scheduler.RetentionJobs` 提供）；公會聊天保留與參與歷史讀取期限改為 7 天，公會配對歷史列出仍存在的批次，只含未刪除的隊伍；migration `20261220130000_history_retention_indexes.sql` 補五個部分索引（`CREATE INDEX CONCURRENTLY`）。
- **未完成／已知限制**　索引 migration 使用 `CREATE INDEX CONCURRENTLY`；`migrate` 子指令改用 `db.OpenMigration`（不設 `statement_timeout`），上線前需在 Demo 量測耗時，重跑只對暫時的鎖等待有幫助（見 framework/09）。第一次清理會不可逆地刪除所有超過 7 天的舊資料，真實資料量下的執行時間需在 Demo 實測。配對紀錄的保留規則來自使用者 2026-12-20 的決定（從「關團」起算）：已生成者沒有隊伍指向才刪，草案與取消者在週期結束滿 7 天後刪；「沒有隊伍指向」改以 `guild_match_run_parties` 判斷（guild 的 SQL 不能讀 `party.parties`，隊伍刪除前一定先刪對照，且 `parties_generated_by_match_run_id_fk` 為 RESTRICT）。
- **回滾風險**　新版 `party.closed-retention` 第一次執行後不要回滾到舊版（舊版 match-runs 在對照少於計畫隊數時回 500，也沒有批次清理）；不得不回滾時須先清掉對照不完整的已生成批次，SQL 見 framework/09 的升級須知。
- **升級順序**　這個版本須先更新 api 再更新 worker（舊 api 遇到隊伍數少於計畫的配對批次會讓 match-runs 回 500），Demo 的 `oneshort all` 不受影響，見 framework/09。
- **做了哪些小型決定**　C174（design/08；C172 已被 PR #164 的快速加入上限使用、C173 已被移除帳號合併使用，故取 C174），修訂 C75、C83、C90、C96、C131；新增 ADR-DRAFT-39（鎖順序例外：先刪公會配對對照再由 CASCADE 刪子表，並說明與訪客清除可能死鎖、由中止與重試處理）；鎖法另寫進 framework/04 §5.1。
- **下一步**　開 PR；頭像代理改版（H-1）與 Cloudflare 部署設定依使用者決定先不處理，大公會配對批次化（H-3）另案處理。

## 2026-12-21 — 公會配對批次建隊的隊伍規則

- **分支／PR**　`fix/guild-match-batch`，#172。
- **完成**　批次建隊直接以各隊快照的種類、範圍與時間類型建立規則，移除另一份需同步索引的規則清單。新增公開隊伍帶公會 ID 時必須拒絕寫入的測試。批次建隊、關團與交易測試已通過競態檢查。
- **未完成／已知限制**　仍須核對遠端 CI 與合併結果。
- **做了哪些小型決定**　沿用既有的隊伍規則判斷排他與列表事件房間，維持批次寫入與 API 契約。
- **下一步**　確認 #172 合併至 `develop`。

## 2026-12-21 — 本機前後端 HTTPS 整合

- **分支／PR**　`feat/F0.6-local-https`，基於 `develop` 的 `84c6a19`。
- **完成**　本機伺服器可從 repo 外載入配對的憑證與私鑰，直接在 8080 提供 HTTPS 與 WSS。CORS、寫入請求與 WebSocket 共用 HTTPS 前端來源，Discord 回呼使用相同協定。API 契約與 session cookie 屬性不變。設定及真實連線測試已通過 `-race`。
- **未完成／已知限制**　本機用戶端需信任簽發憑證的 CA。未驗證外部 Discord 授權流程。
- **做了哪些小型決定**　TLS 路徑皆空時保留 HTTP，缺一、讀取失敗、格式錯誤或配對失敗均拒絕啟動。僅允許 `APP_ENV=local` 使用本機憑證，維持本機不送 HSTS。詳見 framework/07、09、10 與本機啟動說明。
- **下一步**　使用前後端共用的本機 TLS 設定執行登入與 WebSocket 整合驗證。

## 2026-12-21 — 本機 HTTPS 整合驗收與 WSS 測試

- **分支／PR**　`feat/F0.6-local-https`。
- **完成**　設定載入測試確認有效但不配對的私鑰會被拒絕，錯誤訊息不含檔案路徑或金鑰。實際 gateway 的 WSS 握手測試使用本機 TLS 設定，來源為 `https://localhost:3000` 時回 101，來源為 `http://localhost:3000` 時回 403。兩項測試均通過 `-race`。前後端整合環境實測 WSS 也得到 101／403，前端三種裝置的 `pnpm test:e2e` 共 27 項全數通過。
- **未完成／已知限制**　未驗證外部 Discord 授權流程。
- **做了哪些小型決定**　以 `testkit.SetLocalTLSEnv` 共用暫存測試憑證與環境設定，詳見 framework/08。
- **下一步**　測試真實 Discord 登入前，先登記本機 HTTPS 回呼網址。

## 2026-12-21 — GitHub 審查追蹤項目覆核

- **分支／PR**　`fix/review-issue-followups`，基於 `develop` 的 `1084102`。
- **完成**　#167 在首次與重複綁定 Discord 後直接驗證綁定狀態。隔離副本略過首次寫入時，舊測試通過，新測試在首次讀回時失敗。正常寫入通過競態檢查。#168 補記移除帳號合併的 ADR-DRAFT-40，更新 ADR-DRAFT-32 與索引。#151 統一 ADR-DRAFT-36 欄位格式。
- **未完成／已知限制**　#171 在一次性 PostgreSQL 讓兩個清理工作爭用同一筆成員資料，完成後重跑仍一致。未重現死鎖，保留 ADR-DRAFT-39 已記錄的風險。
- **做了哪些小型決定**　沿用 C173，未改業務規則與前端契約。#149、#162、#165 已有對應修正與測試。#152 保留舊通知偏好資料，#154、#160 維持現有回應處理。
- **下一步**　確認送往 `develop` 的 PR 通過 CI。

## 2026-12-21 — 7.6 部署與回滾演練準備

- **分支／PR**　`feat/7.6-rollback-runbook`，基於 `develop` 的 `2e18c98`。
- **完成**　補上正式環境回滾步驟、資料相容性檢查與驗收方式。roadmap 保留原編號，將 7.6 排在 7.8 部署後、對外開放前。
- **未完成／已知限制**　尚未實際部署或回滾，7.6 保持未完成。
- **做了哪些小型決定**　正式環境以 API 建立演練資料，清理範圍限本次演練。未變更程式或前端契約。
- **下一步**　完成 7.8 後依 framework/09 §6.1 演練並記錄結果。

## 2026-12-21 — 架構審查修正與角色、公會 ICON

- **分支／PR**　`codex/review-14-91c8`，基於 `develop` 的 `f049e83`。未提交、未開 PR。
- **完成**　建隊一次鎖定本人所有指定角色。最後一名角色主動離隊時清掉該帳號在房內的隊聊起點，保留看房與密碼驗證。空席開關同值更新和整隊編輯採相同權限。只有密碼錯誤保留扣次。重放公會個人偏好前重驗會籍。訪客用遭預封禁且未綁定的 Discord 升級失敗時立即釋放資格。新增平台會員封禁與回報隱藏、恢復及操作紀錄。修正 SameSite 與無效 token 快取說明。
- **契約與資料**　角色與公會提供公開的本機上傳圖示，取消網址與代理預覽。上傳用 `icon_base64`，清除傳 `null`，顯示依 `icon_version`。跨版重送的五條寫入路由以 409 阻止舊回應及重複寫入。新增三項 migration，降版限制見 framework/09 §6.1。
- **驗證**　隔離 PostgreSQL 17 與 Redis 7 完成 `make generate`、`make contract`、`make check`（含競態整合測試）、獨立程式碼與資安複審、`agent-workflow final-check`。各用一萬筆合成回報與會員封禁執行 `EXPLAIN ANALYZE`，公開回報依建立時間及 ID 取前 50 筆後分頁採 `Index Scan using bug_reports_public_created_idx`，以帳號篩選封禁採 `Index Scan using bans_account_id_idx`。驗證後回滾合成資料。
- **未完成／已知限制**　未變更共用 IP 防洪、部署重疊連線預算與管理路由的開放時機。未改前端或部署。公開上傳保留原檔中繼資料，已快取的舊圖最長可能再顯示一小時。
- **做了哪些小型決定**　C175–C177、ADR-DRAFT-41 與 framework/05、07 記錄上傳、冪等重放與資料權限。每個程序同時解碼一張，最多四個請求等候。
- **下一步**　前端依 design/07 與 `api/openapi.json` 接入內建圖示、檔案預覽、上傳及清除。管理路由仍依 C127、C141 另案開放。

## 2026-12-22 — PR #179 訪客封禁測試的 Gitleaks 誤判

- **分支／PR**　`codex/review-14-91c8`，PR #179。
- **完成**　封禁資料與模擬登入共用符合 C128 的十進位測試 ID，SQL 改用參數。原有拒絕登入與隊伍資格斷言不變。
- **做了哪些小型決定**　依 framework/12 在 `.gitleaks.toml` 限定原提交、測試檔、偵測規則與測試值。逐一更換其中一項，四次均重新偵測到警示。
- **驗證**　Gitleaks v8.30.1 掃描 PR 原提交範圍由一筆降為零，新增內容掃描通過。程式碼複審、資安審查及 `agent-workflow final-check` 通過。首次 `make check` 的 `internal/app` 達到 600 秒上限，僅在隔離容器以 `GOFLAGS=-timeout=25m` 重跑全套通過，該套件耗時 607 秒。
- **未完成／已知限制**　未變更 CI 時限、正式程式或前端契約。
- **下一步**　推送後核對 PR #179 的 Gitleaks 與必要檢查結果。

## 2026-12-22 — 架構審查後續修正與看房者隊聊

- **分支／PR**　`codex/party-chat-continuity`，基於合併 #179 後的 `develop`（`91f2be6`）。
- **完成**　主動離隊仍留在可聊天房間時延續隊聊，最後離房後拒絕讀取、訂閱及發言。公會隊伍由隊長、會長及幹部調整席位與招募狀態，一般與快速隊伍限隊長。重送編輯請求時重驗管理權。合併重疊的無效 Cookie 解析，批次撤銷登入時先關閉本機連線，修正 PIN 並行退額與重試，重新匯出聊天契約。
- **驗證**　程式及資安審查通過。隔離環境執行 `make generate`、`make contract`，以 `GOMAXPROCS=4`、`GOFLAGS=-timeout=20m` 執行完整 `make check` 通過，含 PostgreSQL 17、Redis 7 與競態檢查。
- **未完成／已知限制**　未驗證前端串接。PIN 預扣標記逾期或被淘汰時不退額，保留該筆計數至原視窗結束。
- **做了哪些小型決定**　C57、C73、C156、C158 與 ADR-DRAFT-42 記錄隊聊起點及席位權限。ADR-DRAFT-43 記錄 PIN 預扣與退額重試。
- **下一步**　前端區分離隊與離房。依 `chat.send` 的 `body` 去除頭尾空白後長度及 `body_html` 清洗後長度驗證訊息。

## 2026-12-22 — 1.6、1.7 會員玩家代碼與訪客升級確認

- **分支／PR**　`codex/game-player-code`，基於 `develop` 的 `f049e83`。
- **完成**　會員建角、編輯與兩種訪客升級支援玩家代碼，只有本人可查看或修改。資料庫保證唯一，切角及停用保留，改碼或刪除釋放。更新 OpenAPI、sqlc 及文件，隔離 PostgreSQL 16 與 Redis 7 的 `make check` 通過。
- **未完成／已知限制**　既有角色不回填，切換、重新啟用或編輯時才補填。有玩家代碼時資料庫拒絕降版。Discord 以測試替身驗證，未連線到正式環境。
- **做了哪些小型決定**　C178、C179 與 ADR-DRAFT-44 記錄 Discord 先辨認、再確認的流程。回呼 202 保留訪客，五分鐘內可修改玩家代碼重送。完成升級後才換發會員 session。ADR-DRAFT-45 記錄玩家代碼交易鎖，撞碼時避免 PostgreSQL 錯誤日誌洩漏鍵值。
- **下一步**　前端同步契約，確認登入既有帳號、角色補填及兩種升級流程。

## 2026-12-22 — 1.5 快速註冊撞號保留訪客

- **分支／PR**　`codex/game-player-code`。
- **完成**　快速註冊與登入可用 `intent` 分開指定。註冊被搶先時不比對既有會員的 PIN、不換發身分，保留訪客以便換碼重送。更新 OpenAPI，完成 PostgreSQL 16 和 Redis 7 隔離環境的 `make check`。
- **未完成／已知限制**　查詢角色代碼顯示可用不代表已保留。舊版曾用完整角色資料登入既有會員的呼叫端，須改成明示登入或僅傳角色代碼和 PIN。
- **做了哪些小型決定**　C180 及身分與登入 §4.2 記載相容規則。舊版完整提供名稱、職業與等級就視為註冊，職業 0 也適用。
- **下一步**　前端同步契約，註冊撞號時留在原視窗提示更換角色代碼，需要登入既有會員時另行返回登入。

## 2026-12-22 — 1.7 訪客確認升級時套用封禁規則

- **分支／PR**　`codex/game-player-code`，整合 `develop` 的 #179。
- **完成**　Discord 回呼及確認升級都重查封禁。仍未綁定且遭封禁時使授權失效，立即結束訪客並釋放隊伍資格。回應 403 時只有實際結束原訪客才通知其他分頁更新身分。升級時撤銷全部舊訪客 session，角色寫入不重放缺少玩家代碼的舊版回應。保留角色圖示版本、獨立帳號封禁與問題回報公開範圍。隔離 PostgreSQL 16 與 Redis 7 的 `make check` 通過。
- **未完成／已知限制**　確認前取消會保留訪客與席位，暫存授權到期失效。OAuth 使用假資料，未連線至正式服務。
- **做了哪些小型決定**　依 C176 與 C179，封禁優先於一般玩家代碼撞碼。Discord 被其他帳號搶先綁定時，無論該帳號是否遭封禁都只消耗授權，保留原訪客。重送舊 cookie 無法繼續升級。帳號與主角色均用 `FOR NO KEY UPDATE`，避免封禁和隊伍通知的外鍵檢查互等。
- **下一步**　整合 #183，再核對 PIN 嘗試次數、工作階段撤銷及聊天契約。

## 2026-12-22 — 玩家代碼與登入併發調整整合

- **分支／PR**　`codex/game-player-code`，整合 `develop` 的 #183（`bac0ac9`）。
- **完成**　保留 PIN 預扣及退額重試、撤銷時先關閉所有本機連線，以及離隊後仍留在房內時延續隊聊的規則。同一訪客並行送出相同註冊資料時，只有一筆換發身分，另一筆回 409。快速登入、Discord 回呼和確認升級只在伺服器端延展 session。等待確認、撞碼與限流不回寫舊 cookie，避免覆蓋已換發的憑證。隔離環境的 `make generate`、`make contract`、`make build` 與完整 `make check` 通過。
- **未完成／已知限制**　Discord 以測試替身驗證。前端須先同步合併後的 OpenAPI，跨版重送角色寫入若收到 409 `IDEMPOTENCY_KEY_MISMATCH`，先重新查詢狀態。
- **做了哪些小型決定**　保留既有 ADR-DRAFT-42、43。Discord 確認升級與玩家代碼交易鎖分別改編為 ADR-DRAFT-44、45，C178 至 C180 內容不變。
- **下一步**　開立正式 PR，將固定版本的契約交給前端同步。

## 2026-12-22 — 會員註冊與遊戲建角分開

- **分支／PR**　`feat/os-43-account-login`，基於 `develop` 的 `bac0ac9`。
- **完成**　快速登入改用註冊帳號與 PIN，未登入者註冊只建立會員，登入後選用主角色。移除登入用角色代碼，凡顯示角色名稱處都附公開的玩家代碼。只用 Discord 的會員首次設定 PIN 時一併設定註冊帳號。更新 migration、sqlc、OpenAPI、示範資料、整合測試及文件。
- **未完成／已知限制**　已有 PIN 帳號的資料庫會中止升版，Demo 須先清空重建。Discord 以測試替身驗證。管理員功能移除另案處理。
- **做了哪些小型決定**　C181 與 ADR-DRAFT-46 記錄註冊帳號與 PIN 成對存在、申領鎖序及不搬移舊代碼。非訪客註冊若帶升級欄位回 400，避免訪客失效後送出的角色資料被丟棄。
- **下一步**　前端同步契約：`intent` 必填、`code` 改為 `account_name`、顯示角色改讀 `player_code`、首次設定 PIN 須帶 `account_name`，並更新錯誤碼名稱。

## 2026-12-22 — OS-44 移除管理員功能，改由獨立後台管理

- **分支／PR**　`claude/os-44-remove-admin-1c2e24`，已整合 `develop` 的 `4f6d451`（含 OS-43）。
- **完成**　移除 21 個 `/admin/*`、Telegram 管理機器人、`is_admin`、固定系統帳號與 `admin` 存取等級，以及只供後台使用的封禁、關隊、解散公會用例。`ADMIN01` 改為一般會員，不再建立示範公告。公開公告、跑馬燈、問題回報、公會職務權限與登入時的封禁檢查不變。新增 migration `20261222151221`，已在一次性 PostgreSQL 驗證升級與降版。
- **未完成／已知限制**　獨立後台上線前無法發布公告、處理回報、封禁或強制關閉隊伍。只寫入封禁紀錄不會中斷既有登入，獨立後台須自行撤銷 session 並廣播。系統帳號仍被回報隱藏紀錄引用時，migration 會中止。降版無法還原管理員名單、更新編號、作者與已刪除的示範公告。`TestPartyPersonal_ApplicationsByAccount` 與 `TestPartyUpdate_TimeAfterAccountLock` 在 UTC+8 的 Windows 本機會失敗，`develop` 相同，UTC 環境通過。
- **做了哪些小型決定**　C182 與 ADR-DRAFT-47 記錄管理功能移出本服務。`system.announcements.changed`、`system.notice.updated` 的事件型別保留，目前沒有發送端。`ADMIN01` 的示範角色改名為「示範會長」。
- **驗證**　程式審查與資安複審通過。`agent-workflow final-check` 通過，內容與 `make check` 逐項等價。整合測試在 Linux 容器內以 `-race` 執行，`internal/app` 507 個與 `internal/identity` 150 個測試全數實跑。
- **下一步**　前端同步契約。OS-45 精簡排程並改為離線 30 分鐘釋放訪客席位，OS-46 將 session 改存 Redis 並讓封禁立刻登出。獨立後台另行決定直接寫資料庫或呼叫內部 API。

## 2026-12-23 — OS-45 精簡排程與訪客離線釋放

- **分支／PR**　`feat/os-45-simplify-schedules`，由 `develop` 的 `3df7fcb` 建立。
- **完成**　訪客 session 改為最後活動後 30 分鐘，活動時間最多每分鐘寫入一次，會員期限與 10 分鐘間隔不變。`identity.guest-purge` 併入 `identity.guest-expiry`，同一輪先釋放席位再清除帳號。移除 `identity.ban-retention`、`party.closed-retention`、`guild.match-run-retention`、`guild.weekly-match` 及只供它們使用的程式、SQL 與測試。新增 migration `20261223020000` 移除四個索引。
- **未完成／已知限制**　手機切到背景或鎖屏超過 30 分鐘會失去訪客身分與席位。公會已關閉隊伍列表與配對紀錄會持續增加。回滾到舊版時，舊 worker 會補跑清理並刪除超過 7 天的資料。
- **做了哪些小型決定**　更新 C4、C15、C113、C174 等決策，ADR-DRAFT-39 標為不再適用。配對紀錄的 `SCHEDULED` 來源與唯一索引保留，供既有紀錄使用。訪客過期步驟失敗時仍執行帳號清除，並回報部分失敗。資安複審提出已關閉隊伍的加密密碼會永久留存，使用者確認密碼關團後沒有用途，不另外清除（C174）。
- **驗證**　新測試在實作前確認失敗。整合測試在 Linux 容器（UTC）以 `-race` 執行，已在一次性 PostgreSQL 驗證 migration 升級與降版。API 契約檔沒有變動。
- **下一步**　前端確認訪客 30 分鐘期限的提示。OS-46 將 session 改存 Redis 並讓封禁立刻登出。

## 2026-12-23 — 契約交接與整合測試排查

- **分支／PR**　`codex/docs-regression-checks`，基於 `develop` 的 `3df7fcb`。
- **完成**　補上[前端串接時的契約核對](../framework/05-api-conventions.md)、[整合測試逾時排查](../framework/08-testing-and-quality.md#12-整合測試逾時排查)與[快速加入和通知的組合案例](../framework/08-testing-and-quality.md#13-合併後的跨功能迴歸範例)。純文件，未執行程式測試。
- **未完成／已知限制**　快速加入後兩位收件人的通知筆數及重送結果仍需手動補驗。未變更 CI、API 或前端契約。
- **做了哪些小型決定**　將套件累計耗時、單一案例阻塞及環境錯誤分開說明，保留原有的本機驗證範圍。
- **下一步**　交接含 OS-44 的契約時核對使用端固定版本，列出移除的管理端操作與 `is_admin` 欄位。

## 2026-12-23 — OS-46 登入 session 改存 Redis，封禁後立刻登出

- **分支／PR**　`feat/os-46-redis-session`，由 `develop` 的 `f3ef5bf` 建立。
- **完成**　Redis 成為 session 唯一來源，每個請求直接查詢，移除 `identity.sessions`、主機快取與 `identity.session-purge`。獨立後台封禁後刪除 `identity:account-sessions:<帳號ID>` 並發布 `account.sessions_revoked`，所有裝置立刻登出、WebSocket 斷線。Redis 連不上時回 503 `SYSTEM_SESSION_VERIFYING`，公開 GET 以未登入身分回應，訪客過期排程跳過整輪。寫入功能在交易前檢查 session，交易內只重驗帳號狀態、種類與角色歸屬。正式環境的 Redis 開啟 AOF、設為 `noeviction` 並要求密碼（新增 `REDIS_PASSWORD`）。新增 migration `20261223063000`。
- **未完成／已知限制**　上線時所有人須重新登入，且必須先停止全部舊版執行個體。Demo 的免費 Redis 不存檔，重啟後所有人須重新登入。Redis 當機最多約遺失最後 1 秒的變更。獨立後台如何連到 Redis 尚未規劃。訪客離線後最多延遲約 5 分鐘才從可私訊對象中排除。
- **做了哪些小型決定**　C183 與 ADR-DRAFT-48 記錄儲存格式、撤銷順序與後台約定。變更 PIN 改為先撤銷 session 再寫入新 PIN，提交後再撤銷一次，失敗時回 503。進行中的請求沿用送出當下的目前角色。不限制每個帳號的登入數，改以記憶體告警處理，session 保存的 User-Agent 縮短為 256 字。
- **測試調整**　等鎖期間 session 到期或撤銷的案例，改為驗證等鎖期間帳號結束。移除主機快取、每日清理與 session 資料表約束的測試，因為對應功能已不存在。
- **驗證**　程式審查與資安審查通過。`agent-workflow final-check` 通過，內容與 `make check` 逐項等價。整合測試在 Linux 容器內以 `-race` 執行，`internal/app` 503 個與 `internal/identity` 150 個測試全數執行，其中 Redis 重啟與記憶體用完兩個測試需要 Docker，改在 Windows 本機執行並通過。
- **下一步**　前端確認 503 `SYSTEM_SESSION_VERIFYING` 不可當成登出處理，變更 PIN 收到時須提示新 PIN 可能已生效。獨立後台依約定接入封禁登出。

## 2026-12-25 — OS-74（B-021）房間詳情與大廳卡片頻道規則一致

- **分支／PR**　`feat/os-74-party-detail-channel`，由 `develop` 的 `5c537a2` 建立。
- **完成**　將 `domain.Policy` 的 `OpenRoomChannelPublic` 移除，並將 `CardChannelPublic` 更名為 `PublicChannelVisible(status, requiresPassword, requiresApproval)`，讓 `GET /parties/{partyId}` 詳情與公開列表卡片共用同一條規則（`scope == PUBLIC && status IN (RECRUITING, ACTIVE) && !requires_password && !requires_approval`），`QuickJoinAllowed` 亦改呼叫 `PublicChannelVisible`。涵蓋一般公開即時、一般公開預約與快速開放房；公會開放房、密碼房與審核房不對隊外公開，已關閉房（含 72 小時唯讀詳情）連原成員與管理者亦不回傳頻道。同步更新 `docs/design/00-overview.md`（D21）、`docs/design/03-party.md`、`docs/design/08-confirmed-decisions.md`（新增 C184 並互參 C66／C159）與 `docs/roadmap.md`。
- **驗證**　先寫失敗測試確認紅燈，實作並通過獨立 code／security review 與 findings 修正後，於 Linux UTC 容器（LF 副本）執行完整 `final-check`：`golangci-lint v2.15.0`（0 issues）、`checkgenerate`、`contractexport -check`、`archcheck`、全部單元測試與全部 `-race -tags integration` 整合測試皆通過。
- **未完成／已知限制**　無。API 結構與 `api/openapi.json` 不變。
- **做了哪些小型決定**　`C184` 記錄詳情對齊大廳卡片的統一頻道可見規則。
- **下一步**　通知前端公開開放房（含一般即時、一般預約與快速）詳情現在也會回傳 `channel`，不再只限快速開放房。

## 2026-12-25 — OS-73 角色清單區分「已停用」與「已刪除」

- **分支／PR**　`feat/os-73-character-deleted-state`，由 `develop` 的 `5c537a2` 建立。
- **完成**　新增 `identity.characters.removed_at` 與 `characters_removed_at_ck`（migration `20261225083000`），區分可逆停用與不可逆軟刪除。`GET /me/characters` 排除 `removed_at IS NOT NULL` 的角色，`characterResponse` 與 `ReplayVersion` 不變。`DELETE /me/characters/{characterId}` 標記 `removed_at`、保留既有 `deleted_at`（若原為啟用則一併停用）、清空 `player_code`、設 `is_primary=false` 並清除 `identity.character_icons`，仍保留資料列供 `character_profiles_v` 顯示；刪除已停用角色也會標記 `removed_at` 並發布 `character.updated`；重複刪除冪等回 204 不寫入不重發事件。對已刪除角色呼叫 `PATCH /me/characters/{characterId}` 或 `PATCH /me/session` 一律回 404 `IDENTITY_CHARACTER_NOT_FOUND`。同步更新 `docs/design/02-identity-and-session.md`、`docs/design/08-confirmed-decisions.md`（C185）與 `docs/roadmap.md`。
- **未完成／已知限制**　migration 不回填既有 `deleted_at IS NOT NULL AND player_code IS NULL` 的資料，舊資料維持視為已停用。
- **做了哪些小型決定**　`SoftDeleteCharacter` SQL 對 `sqlc.arg(deleted_at)` 加上 `::timestamptz` 轉型，保留 `SoftDeleteCharacterParams.DeletedAt` 為非指標 `time.Time`。`TestQuickLogin_AllCharactersDeactivated`、`TestQuickLoginAPI_DeactivatedCharacterLogsInWithoutCurrentCharacter`、`TestCharactersAPI_PlayerCodeLifecycle`、`TestDirectLifecycle_LeavingOnlyAfterLastCharacter` 與 `TestGuildPreferences_LifecycleMergeAndCycleRollover`（偏好暫時隱藏案例）等原先用 `DELETE` 模擬「停用後重啟」的測試改為以 `PATCH {"is_active":false}` 停用或驗證刪除回 404，並補齊不可逆刪除、舊無碼停用角色、圖示生命週期與歷史 view 測試。
- **驗證**　先寫失敗測試確認紅燈，實作並通過獨立 code／security review 與 findings 修正後，於 Linux UTC 容器（LF 副本）執行完整 `final-check`：`golangci-lint v2.15.0`（0 issues）、`checkgenerate`、`contractexport -check`、`archcheck`、全部單元測試與全部 `-race -tags integration` 整合測試皆通過。
- **下一步**　確認前端收到 `character.updated` 或呼叫 `DELETE` 後更新角色清單；待 PR 審查與 CI Linux 環境完整驗證。

## 2026-12-25 — 審查追蹤項目清理與 7.5 本機壓測基準

- **分支／PR**　`chore/review-followups-and-loadtest`（工作樹 `.worktrees/review-followups`），由 `develop` 的 `0d24f6d` 建立。
- **完成**　處理 GitHub Issues `#188`（新增 `internal/kernel/replay.PlayerCodeV1`，統一 `guild`、`messaging`、`party` 的重放版本常數）、`#181`（更新 `internal/platform/ratelimit/classes.go` 的 `PartyPassword`／`PartyPasswordIP` 註解）、`#180`（依 Tian 2026-12-25 確認補上 `C175`–`C177` 確認標記）、`#176` 與 `#177`（修正 `docs/roadmap.md` 規則 3 措辭與 Phase 7 完成標準標記）、`#192`（新增 `TestLobbyQuickJoin_NotificationCountsAndConflictReplay` 自動化整合測試，並同步 `docs/framework/08-testing-and-quality.md` §1.3 與 `docs/framework/14-reference-index.md`），以及新增 `7.5` 壓力測試基準 `internal/app/loadtest_integration_test.go`（`//go:build integration && loadtest`，不影響一般 CI）。
- **查證免改**　`#195`（`subscriptions.go` 已於 `verifySession` 前套用 `ratelimit.WSSubscribe`，每秒 10 次、Burst 30）；`#182`（PR #179 為 merge commit，`e9dc5797` 仍在 `develop` 歷史中，gitleaks 例外有效）。`#194`、`#186`、`#184`、`#178` 維持 YAGNI 待有規模需求或演練時再處理。
- **壓測基準**（一次性 Docker PostgreSQL 16 + Redis 7，Linux UTC 容器，`-race`，40 隊／10 workers／80 則聊天）：`create_party` 172.3 qps（p95=146ms、0 錯）、`apply_party` 289.3 qps（p95=48ms、0 錯）、`review_accept` 234.1 qps（p95=61ms、0 錯）、`lobby_chat_send` 1316.5 qps（p95=12ms、0 錯），全數低於 p95 < 200ms 門檻；未啟動 outbox 派送者，累積 `pending=280`，派送延遲待含 worker 的環境覆測。
- **驗證**　Linux UTC 容器通過 `golangci-lint v2.15.0`（0 issues）、`archcheck: ok`、`contractexport -check`、`TestLobbyQuickJoin_NotificationCountsAndConflictReplay`（3.04s）與 `TestLoadPeak2x_PartyAndChat`（2.41s）。
- **下一步**　經使用者確認後 commit、開 PR，並決定是否關閉對應 GitHub Issues；`7.5` 完整部署環境覆測仍待 `7.7`／`7.8` 後進行。

## 2026-12-25 — AI PR 共用流程升版，審查改用最新的 Sonnet

- **分支／PR**　`chore/ai-pr-workflow-upgrade` → `develop`。
- **完成**　`ai-pr.yml` 引用的共用流程由 `3430a56` 升至 `v1` 目前對應的 `4646cc2`。未指定模型時，審查與自動修正在執行時採用最新的 Sonnet，查詢失敗改用 `claude-sonnet-5-6`。專案分級、寫入範圍、合併條件與固定 SHA 的做法不變。
- **驗證**　`.github/tests/ai-pr.mjs` 加上採用最新 Sonnet 的斷言，對 `4646cc2` 通過、對 `3430a56` 如預期失敗。actionlint 與一次性 PostgreSQL、Redis 容器內的完整 `make check` 通過。
- **未完成／已知限制**　模型會隨新版 Sonnet 變動，影響與固定模型的做法見 [ADR-DRAFT-22](../adr/ADR-DRAFT-22-shared-ai-pr-workflow.md#後果)。測試使用模擬的模型清單，真實回應待 PR 執行時確認。
- **下一步**　從本次 PR 的審查報告結尾確認實際採用的模型，並確認 Actions 紀錄沒有「無法查詢最新的 Sonnet」警告。

## 2026-12-27 — OS-80 tag 發言人與核對發言角色、OS-76 開放線上角色名單

- **分支／PR**　`feat/os-80-chat-mention`，由 `develop` 的 `b4f0d8b` 建立。
- **完成**　`chat.send` 選填 `mention_character_id`（uuid），`chat.message_created`、`GET /lobby/messages` 與 `GET /parties/{partyId}/messages` 新增必有欄位 `mention`（`{id, name}` 或 `null`），新增通知類型 `chat.mentioned`（`data` 為 `{party_id}`，大廳為 `null`）。新增 migration `20261227145025`：`mention_character_id` 外鍵 `ON DELETE SET NULL`、限定大廳與隊伍的約束，以及外鍵清除用的部分索引。`GET /stats/online-characters` 掛進 `APIRoutes()`。`chat.send` 另有選填 `sender_character_id`（uuid），大廳、隊伍與公會發言時核對畫面顯示的角色，不符回 `MESSAGING_CHAT_SENDER_MISMATCH`。同步 C186～C188、design/02、03、05、06、07 與 framework/04、14。
- **未完成／已知限制**　私訊、問題回報與統計摘要維持未掛載。公會與私訊的事件、以及未掛載的私訊歷史與大廳共用同一個型別，`mention` 固定為 `null`。`GET /guilds/{guildId}/messages` 沒有這個欄位。
- **做了哪些小型決定**　雙方帳號以 `LockCurrentCharacter` 依 ID 升序一起上鎖，鎖後重查對象，沿用既有鎖順序，不另寫 ADR。遭封禁的帳號視為已失效，不通知，判斷沿用私訊對象的資格查詢。隊伍聊天只通知仍有角色在隊的帳號，離隊後留在房內看房的人不通知（Tian 確認），同帳號還有其他角色在隊時照常通知。`mention_character_id` 與 `sender_character_id` 送 `null` 依既有選填欄位慣例回 `REQUEST_VALIDATION_FAILED`。私訊固定以開聊時的角色發言，不支援 `sender_character_id`（Tian 確認）。角色不符但 `client_msg_id` 已有訊息時回既有的識別碼衝突，避免玩家重送已送達的訊息。
- **測試調整**　`TestOnlineCharacters_NotMountedByDefault` 改為驗證各環境預設掛載並可匿名讀取，`newPresenceServer` 改用一般組裝。`TestGuildChat_SendAndRead` 的事件比對加上 `mention: null`，歷史回應的比對不變。
- **下一步**　前端依契約接入 tag、發言角色核對與線上名單，並容許未知的通知類型。

## 2026-12-28 — OS-76 線上角色名單以名稱或代碼搜尋

- **分支／PR**　`feat/os-76-online-search`，由 `develop` 的 `370fed9` 建立。
- **完成**　`GET /stats/online-characters` 的查詢參數 `name` 改名為 `q`，同時比對角色名稱與玩家代碼。名稱包含 `q`，或代碼包含去掉開頭 `#` 後的 `q` 即符合，沒有代碼的角色只比對名稱。同步 `api/openapi.json`、design/02、06、07、08（C189）與 roadmap。
- **本次變更影響 API 契約**　移除查詢參數 `name`，新增 `q`（最多 20 字元）。回應欄位不變。
- **未完成／已知限制**　`q` 只有 `#` 時，去掉 `#` 後是空字串，所有有代碼的角色都符合。
- **做了哪些小型決定**　`q` 開頭連續的多個 `#` 會全部去掉。
- **驗證**　先寫測試確認紅燈。Linux 容器（LF 副本）通過 `checkgenerate`、`contractexport -check`、golangci-lint v2.15.0、`archcheck`、全部單元測試與 `-race -tags integration` 整合測試。整合測試整批執行時 `TestPINThrottleRedis_SourceLayerAndGlobalAlert` 失敗一次，單獨重跑通過。需要 Docker 的兩個 Redis 測試在容器內略過，改在 Windows 本機不帶 `-race` 執行通過。
- **下一步**　API 使用端改用 `q`。

## 2026-12-28 — 聊天 tag 不再建立站內通知

- **分支／PR**　`feat/os-76-online-search`，與上一筆同一分支。
- **完成**　大廳與隊伍聊天 tag 成立時不寫入站內通知，也不送 `notification.created`（C190）。通知類型移除 `chat.mentioned`，移除只為通知存在的 `notifyMention` 與 `party.HasMember`。其餘 tag 行為不變。同步 `api/openapi.json`、design/02、03、05、08、roadmap 與 framework/14。
- **本次變更影響 API 契約**　通知類型移除 `chat.mentioned`。
- **未完成／已知限制**　既有的 `chat.mentioned` 通知不轉換也不刪除，讀取清單照常回傳，建立滿 7 天後由 `messaging.notification-retention` 清除。這段期間回應中的類型不在契約列舉內。
- **做了哪些小型決定**　雙方帳號仍依 ID 升序一起上鎖並在鎖後重查，因為訊息的 `mention_character_id` 外鍵引用對方角色。
- **驗證**　先改測試確認紅燈。Linux 容器（LF 副本）通過 `checkgenerate`、`contractexport -check`、golangci-lint v2.15.0、`archcheck`、全部單元測試，以及 `internal/identity` 以外的 `-race -tags integration` 整合測試。需要 Docker 的兩個 Redis 測試在 Windows 本機不帶 `-race` 執行通過。提交前在電腦空閒時重跑全部項目，含 `internal/identity` 在內的所有套件都通過。
- **PIN 限流測試的兩次失敗**　上一筆紀錄的整批執行與其他套件同時進行，`TestPINThrottleRedis_SourceLayerAndGlobalAlert` 失敗。本次在電腦忙碌時執行 `internal/identity` 整個套件（561 秒），該測試與 `TestQuickLogin_PINThrottlingThreeLayers` 失敗。空閒時整套通過（385 秒，診斷複本只在節流降級處多一行輸出）。
- **失敗原因的查證**　在診斷複本注入一次 Redis 逾時，兩個測試在相同行號失敗。逾時後節流改用記憶體計算，5 秒冷卻依注入的時鐘判斷，測試時鐘不前進就不會切回 Redis，失敗次數到不了全站警戒門檻。失敗當次的測試丟棄日誌，沒有直接觀察到逾時，原因屬推定。
- **下一步**　API 使用端移除 `chat.mentioned` 的處理，改由聊天訊息的 `mention` 顯示提示。上述兩個測試對 Redis 逾時的敏感度另行處理。

## 2026-12-28 — OS-13 站內通知帶隊伍與公會名稱

- **分支／PR**　`feat/os-13-notification-names`，由 `develop` 的 `468f3c9` 建立。
- **完成**　所有 `party.*` 通知的 `data` 新增 `party_title`，`guild.join_request_reviewed` 新增 `guild_name`，都是事件發生當下的名稱（C191）。隊伍通知改由 `notify` 統一在上鎖後補名稱。契約依 `type` 定義每種通知的 `data`。同步 `api/openapi.json`、design/03、04、05、08、ADR-DRAFT-35、framework/14 與 roadmap。
- **本次變更影響 API 契約**　`MessagingNotificationItem` 與 `EventsNotificationCreated` 改成依 `type` 區分的聯集，`data` 不再是任意值。`party_title` 與 `guild_name` 是選填字串。路由、狀態碼與其他欄位不變，`guild.join_request.reviewed` 等其他即時事件的內容也不變。
- **未完成／已知限制**　之前寫入的通知沒有名稱，不回填，最多 7 天後清除。既有的 `chat.mentioned` 通知同樣不在契約列舉內。
- **做了哪些小型決定**　取消申請與離隊的原因改成具名型別，讓契約列出全部值，寫入資料庫的字串不變。通知的 `data` 型別放在 `messaging`，列舉由匯出器對應到業務模組，`messaging` 不引用業務模組。因離會、被踢或公會解散而寄出的通知保留公會隊伍名稱，是 C91 的例外（Tian 確認）。
- **測試調整**　三個隊伍測試的通知內容加上 `party_title`。`TestMessagingAPI_*` 與訪客登入測試改寫入符合契約的 `data`，斷言不變。四個 domain 測試因離隊原因改成具名型別而轉成字串比對，預期值不變。
- **驗證**　先寫測試確認紅燈。通過 `checkgenerate`、`contractexport -check`、golangci-lint v2.15.0、`archcheck` 與全部單元測試。全部套件的 `-race -tags integration` 整合測試在 Linux 容器通過，需要 Docker 的兩個 Redis 測試在 Windows 本機不帶 `-race` 執行通過。
- **限流測試對負載敏感**　整合測試分成多份同時執行時，`TestQuickLogin_PINThrottlingThreeLayers`、`TestRedis_ConcurrentRequestsNeverExceedQuota` 與 `TestRedis_FlushOnlyResetsQuota` 失敗，後者的錯誤是連 Redis 逾時。同一版程式單獨執行這些測試即通過。
- **本機時區**　`TestPartyPersonal_ApplicationsByAccount` 與 `TestPartyUpdate_TimeAfterAccountLock` 在 Windows 本機因時區不同而失敗，修改前的 `develop` 也一樣，在 UTC 的容器內通過。
- **下一步**　API 使用端重新同步契約，讀取名稱並容許沒有名稱的舊通知。

## 2026-12-29 — 參與歷史帶狀態

- **分支／PR**　`feat/party-history-status`，由 `develop` 的 `515bced` 建立。
- **完成**　`GET /me/party-history` 每筆新增 `status`，標示本人與隊伍的關係。還有角色在隊為 `JOINED`，有角色留到關團為 `CLOSED`，其餘為 `LEFT`（C192）。同步 `api/openapi.json`、design/03、07、08 與 roadmap。
- **本次變更影響 API 契約**　`PartyHistoryItem` 新增必有欄位 `status`（列舉 `PartyHistoryStatus`）。其他欄位、排序、分頁與 7 天顯示期間不變。
- **未完成／已知限制**　關團前就離隊的人看到 `LEFT`，看不出隊伍之後是否關閉。
- **做了哪些小型決定**　狀態由查詢直接算出，不另存欄位，也不需要 migration。
- **測試調整**　`TestPartyClose_*` 與參與歷史的整筆比對補上 `status`，其他預期值不變。另加上分身離隊後重新加入會恢復 `JOINED` 的案例。
- **驗證**　先寫測試確認紅燈。Linux 容器通過完整 `make check`，需要 Docker 的兩個 Redis 測試在 Windows 本機不帶 `-race` 執行通過。
- **下一步**　API 使用端同步契約後，在參與紀錄顯示狀態。

## 2026-12-30 — 公會幹部可刪除同公會任一公告

- **分支／PR**　`feat/5.3-officer-delete-announcements`，由 `develop` 的 `e8736eb` 建立。
- **完成**　更新 C94。會長與幹部都可逐則刪除同公會的公告，包含作者帳號已刪除的公告。幹部只能編輯自己的標題與內文，對其他公告仍只能變更置頂狀態。
- **本次變更影響前端契約**　`DELETE /guilds/{guildId}/announcements/{announcementId}` 放寬幹部權限。路徑、欄位、狀態碼與事件格式不變。
- **做了哪些小型決定**　刪除時在原交易內重查職務，沿用同時限定公會與公告的刪除查詢，以異動筆數判斷公告是否存在。
- **驗證**　公告權限的單元及整合測試通過。首次完整檢查有一例大廳訊息順序不符，另有整合測試套件累計逾時。兩個相關案例各自重跑兩次通過，Linux 容器以 `GOFLAGS=-timeout=30m make check` 完整通過。另於 Windows 不帶 `-race` 執行兩個需 Docker 的 Redis 登入測試，均通過。
- **未完成／下一步**　前端依新權限提供刪除與二次確認，並同步合併後的契約。
