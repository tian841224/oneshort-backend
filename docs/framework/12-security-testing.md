# 框架 12 — 資安測試與合併前關卡

> 狀態：規劃中（2026-12-02 記錄）。決策紀錄見 [ADR-DRAFT-11](../adr/ADR-DRAFT-11-security-testing-pipeline.md)。
> 本文件引用的 `.github/workflows/ci.yml`、`deploy/compose*.yaml` 已由 roadmap Phase 0 建立；§9 第 1、2 步已在 0.8 導入（版本與執行方式見 §8.5），其餘依 §9 的順序導入。

目標：每個 PR 合併前，**能機械化的資安檢查全部自動跑、必過**；需要判斷力的部分（AI 審查、AI 攻擊探測）作為輔助並把確認過的發現轉成必過測試；真人滲透測試保留給上線前與重大改版。

權衡順序沿用 [07](07-security.md)：**安全性 > 維護性 > 效能**。授權、輸入、限流、機密的規則本身定義在 07；本文件只定義「怎麼驗證這些規則沒有被破壞」。

## 1. 總覽：四層防線

| 層 | 內容 | 決定性 | 什麼時候跑 | 阻擋合併 |
|---|---|---|---|---|
| L1 靜態與供應鏈 | SAST、相依弱點、機密外洩、映像掃描、workflow 檢查 | 決定性 | 每個 PR | **是** |
| L2 濫用情境測試（自動化紅隊的決定性部分） | 以整合測試撰寫的攻擊情境：IDOR、越權、未授權、重放、限流繞過、CSRF、session 攻擊 | 決定性 | 每個 PR（整合測試的一部分） | **是** |
| L3 動態掃描 | CI 內用 compose 起整套服務，跑契約模糊測試（Schemathesis）與 OWASP ZAP | 大致決定性 | PR 跑輕量版；每週跑完整版 | PR 輕量版**是**；每週版開 issue |
| L4 AI 審查與 AI 攻擊探測 | 本機 Claude Code `/security-review` 審 PR diff；AI agent 對本機臨時環境做黑箱／白箱探測。**都在本機執行**（2026-12-02 Tian 決定）；CI 另有不阻擋合併的 Claude PR 審查（§4） | 不決定 | 審查：每個 PR 開立與更新前；探測：手動、高風險變更時 | 否（但發現必須處理，見 §4.3） |
| L5 真人滲透測試 | 外部或自行進行的完整測試，含部署設定 | — | 上線前、重大改版、每年 | 上線關卡 |

設計原則：
- **必過的只放決定性檢查**。同一個 commit 重跑結果不同的檢查不能當必過關卡，否則大家會學會按「重新執行」。
- **AI 找到、測試鎖住**：L4 確認過的發現一律寫成 L2 的回歸測試，之後就由決定性關卡把關。
- **新 API 自動被涵蓋**：L2 的存取矩陣與 IDOR 測試從組裝根的 `APIRoutes()` 清單產生或檢查登記，新增路由沒有對應的濫用測試時 CI 失敗（見 §3.2）。

## 2. L1：靜態與供應鏈檢查（每個 PR，必過）

### 2.1 工具與門檻

| 檢查 | 工具 | 範圍 | 失敗門檻 | 備註 |
|---|---|---|---|---|
| Go 安全 lint | `gosec`（已在 `golangci-lint`，見 [08 §5](08-testing-and-quality.md#5-lint-與架構檢查)） | Go 原始碼 | 任何未加註理由的發現 | 抑制只能用 `//nolint:gosec // 理由`，理由必填 |
| SAST | GitHub CodeQL（`go` 與 `actions` 語言，`security-extended` 查詢組） | Go 原始碼、workflow | 嚴重度 high 以上 | 公開 repo 免費；若 repo 改為私有需 GitHub Code Security 授權，改以 Semgrep 補位 |
| 專案規則 SAST | Semgrep CE + 本 repo 自訂規則（`.semgrep/`） | Go 原始碼 | `ERROR` 等級規則 | 只放 OneShort 鐵則能用樣式表達的部分，見 §2.2 |
| 相依弱點 | `govulncheck ./...` | Go 模組 | 程式**實際呼叫得到**的弱點（symbol 層級） | 只在模組層級出現、呼叫不到的弱點列為警告 |
| 相依變更審查 | `actions/dependency-review-action` | PR 新增或升級的相依 | 新增相依有 high 以上已知弱點，或授權不在允許清單 | 僅公開 repo 或啟用 GHAS 時可用（本 repo 目前未啟用，由 `govulncheck` + `Trivy` + Dependabot 涵蓋） |
| 相依更新 | Dependabot（`gomod`、`github-actions`、`docker`） | — | 不是關卡；每週開升級 PR | 升級 PR 一樣要通過全部關卡 |
| 機密外洩 | `gitleaks`（直接跑 CLI，掃 PR 範圍的 commit） | 全部檔案 | 任何發現 | 測試 fixture 的假值登記在 `.gitleaks.toml` allowlist；另開啟 GitHub secret scanning 與 push protection |
| 映像掃描 | Trivy `image`（掃 CI 建出的 `oneshort-backend:ci`） | OS 套件、Go binary 相依 | `CRITICAL`、`HIGH` 且**已有修補版本** | `--ignore-unfixed`；例外登記於 `.trivyignore` 並註明理由與到期日 |
| 設定掃描 | Trivy `config` | `deploy/Dockerfile`、`deploy/compose*.yaml` | `HIGH` 以上 | 例如以 root 執行、未固定 base image |
| Workflow 安全 | `actionlint` + `zizmor` | `.github/workflows/` | `zizmor` high 以上、`actionlint` 任何錯誤 | 檢查 script injection、`pull_request_target` 誤用、權限過大、未固定 action 版本 |

### 2.2 Semgrep 自訂規則（OneShort 鐵則的機械化部分）

只寫能用語法樣式可靠判斷的規則；判斷不了的留給 §4 的 AI 審查與 code review 檢查清單。

| 規則 ID | 偵測 | 對應規則 |
|---|---|---|
| `oneshort.sql-string-build` | 把 `fmt.Sprintf`、字串相加的結果傳給 pgx 的 `Exec`／`Query`／`QueryRow` | [07 §3](07-security.md#3-輸入處理)：禁止 SQL 字串拼接 |
| `oneshort.secret-in-log` | `slog` 屬性 key 含 `token`、`password`、`pin`、`secret`、`cookie` | [07 §8](07-security.md#8-日誌與個資) |
| `oneshort.xff-outside-platform` | `platform/httpx` 以外讀取 `X-Forwarded-For`、`X-Real-IP` | [07 §6](07-security.md#6-限流platformratelimit)：只依 `HTTP.TrustedProxyHops` 取來源 IP |
| `oneshort.err-to-client` | handler 把 `err.Error()` 寫進回應 | 鐵則 12：不回傳內部錯誤訊息 |
| `oneshort.redis-in-tx` | `TxRunner.Run` 的 callback 字面內出現 Redis client 或 `http.Client` 呼叫 | 鐵則 1（只能抓到直接寫在 callback 內的情況；透過函式間接呼叫仍靠 code review） |
| `oneshort.insecure-rand` | 非測試程式使用 `math/rand` 產生 token、代碼 | [07 §4](07-security.md#4-session-與-cookie) |

規則範例（實作時放在 `.semgrep/oneshort.yaml`，每條規則要有正反例測試檔 `.semgrep/tests/`）：

```yaml
rules:
  - id: oneshort.secret-in-log
    languages: [go]
    severity: ERROR
    message: 不得把機密寫進日誌（framework/07 §8）
    pattern-either:
      - pattern: slog.$F(..., "$KEY", ...)
      - pattern: $L.$F(..., "$KEY", ...)
    metavariable-regex:
      metavariable: $KEY
      regex: (?i).*(token|password|passwd|pin|secret|cookie).*
```

### 2.3 例外管理

- 所有抑制（`nolint:gosec`、`.trivyignore`、`.gitleaks.toml` allowlist、ZAP 規則降級、Semgrep `nosemgrep`）都必須寫理由；`.trivyignore` 與 ZAP 規則降級另外寫到期日。
- 每週排程（§5.2）檢查到期日，過期的例外讓排程失敗並開 issue。
- 新增例外屬於安全相關變更，PR 說明必須列出。

## 3. L2：濫用情境整合測試（每個 PR，必過）

這是「自動化紅隊」中**可以做成決定性必過測試**的部分：把攻擊者會做的事寫成整合測試，斷言系統拒絕。

### 3.1 放在哪裡、怎麼跑

- 位置：`internal/app/abuse/`（組裝根之下，因為要測真的 HTTP handler、中介層與多個模組的組合）。檔名 `<主題>_integration_test.go`，加 `//go:build integration`。
- 環境：`testkit.App(t)` 組出完整應用，`httptest.Server` 包真的路由與中介層，真的 PostgreSQL、Redis（`internal/testkit`，見 [08 §3](08-testing-and-quality.md#3-internaltestkit)）。不 mock 任何模組。
- 身分：`abuse.Personas(t)` 一次建好固定角色，全部透過模組用例建立（遵守 [08 §3](08-testing-and-quality.md#3-internaltestkit) 的 fixture 規則）：

| Persona | 說明 |
|---|---|
| `Anon` | 沒有 cookie |
| `GuestA`、`GuestB` | 兩個不同訪客 |
| `MemberA`、`MemberB` | 兩個不同會員，各有自己的角色 |
| `LeaderA` | `MemberA` 建立的隊伍隊長 |
| `GuildOfficerA`、`GuildMemberA`、`OutsiderGuild` | A 公會的幹部、成員，以及另一個公會的成員 |
| `Banned` | 已封禁帳號（持有舊 session） |
| `Admin` | 管理員 |

- 執行：屬於 `go test -race -tags integration ./...`，也就是 [08 §6](08-testing-and-quality.md#6-ci-關卡githubworkflowsciyml全部通過才能合併) 第 5 關，不另開 job。

### 3.2 文件驅動的自動涵蓋（新 API 自動被測）

`Container.APIRoutes()` 是所有掛載路由與 `Access` 等級的唯一清單（[ADR-DRAFT-13](../adr/ADR-DRAFT-13-code-first-contract-export.md)），所以下列直接讀 `APIRoutes()` 的測試涵蓋所有實際路由。

| 測試 | 做法 | 新增 operation 時 |
|---|---|---|
| **存取矩陣** `TestAccessMatrix` | 讀 `Container.APIRoutes()`，對每個路由依 `Access` 用 `Anon`、`GuestA`、`MemberA`、`Admin` 各打一次（路徑參數用 fixture 建好的資源 ID、body 用最小合法值），斷言：`public` 不檢查；`session` 時 `Anon` 得 401；`member` 時 `GuestA` 得 403 `ACCESS_MEMBER_REQUIRED`；`admin` 時非管理員得 403 `ACCESS_ADMIN_REQUIRED` | 自動涵蓋，不用寫程式 |
| **文件完整性** `TestEveryOperationDeclaresAccess` | 每個 operation 都有 `x-access`（程式碼端的 `Access` 由 `httpx.Mount` 強制必填）；登入類 operation（`/auth/*`、`/guest-sessions`、`/bug-reports`）都有宣告限流類別（`httpx.Route.RateLimit`） | 漏標即失敗 |
| **IDOR 登記檢查** `TestEveryResourceOperationHasIDORCase` | 每個帶路徑參數、`x-access` 不是 `public` 的 operation，都必須在 `abuse.IDORCases` 登記一個情境（誰建立資源、誰來存取、預期 404 或 403） | 沒登記即失敗，強迫寫 IDOR 測試 |
| **Origin 檢查** `TestUnsafeMethodsRequireOrigin`（已實作：`internal/app/app_integration_test.go`） | 對每個 POST／PUT／PATCH／DELETE operation：不帶 `Origin`、帶非白名單 `Origin`，斷言 403 `ACCESS_ORIGIN_REJECTED`，且資料庫沒有新資料 | 自動涵蓋 |

### 3.3 情境清單（第一版必備）

每個情境寫成 `Test<類別>_<情境>`，斷言用 `apperr` 的 `Code` 與 HTTP 狀態，並在需要時檢查資料庫沒有被改變。

**未授權與越權**
- 會員 B 修改、關閉、解散會員 A 的隊伍 → 403／404，且隊伍 `revision` 不變。
- 非隊長審核申請、踢人 → 拒絕；非會長轉讓公會會長 → 拒絕。
- 一般公會成員執行幹部操作（公告、審核入會、配對）→ 拒絕；另一公會成員讀取本公會隊伍、公告、聊天記錄 → 404。
- 非管理員呼叫 moderation 端點 → 403；管理員權限被撤銷後，下一個請求立即失效（不等快取 30 秒以上，見 [design/02 §3](../design/02-identity-and-session.md#3-session)）。
- 客戶端在 body 指定別人的 `character_id` 執行動作 → 拒絕（[07 §2](07-security.md#2-principal)）。

**IDOR 與跨父資源存取**
- `/parties/{A}/applications/{B 隊伍的申請}` → 404（[07 §1](07-security.md#1-授權的三層)：子資源必須同時以父資源 ID 篩選）。
- 以猜測或列舉的 ID 讀取他人通知、角色、申請 → 404，回應時間與錯誤格式和「不存在」相同（不洩漏存在與否）。
- 密碼隊伍：沒有密碼讀詳情 → 403（design/03 附錄要求）；密碼錯誤多次 → 節流。

**Session 攻擊**
- Session fixation：攻擊者先取得訪客 cookie 給受害者，受害者快速登入或升級後，舊 token 失效。
- 登出後重用舊 token → 401；被封禁後持有舊 session → 401，且 WebSocket 被關閉。
- 竄改 cookie（改一個字元、空值、超長值）→ 當作匿名，不得 500。
- 訪客過期後（`clock.Fake` 推進 24 小時）→ 401，訪客佔用的席位被移出。

**重放與冪等**
- 同一個 `Idempotency-Key` 送不同 body → `IDEMPOTENCY_KEY_MISMATCH`；同 key 同 body 並發送出 → 只執行一次。
- 已處理的申請再審核一次、已解散的隊伍再操作 → 409，狀態不變。
- 帶過期 `revision` 的更新 → 衝突，不覆蓋。
- Discord OAuth callback：重用 `state`、缺少 PKCE verifier cookie、`state` 與 cookie 不符 → 拒絕；合併確認 token 只能用一次、過期即失效。
- Telegram webhook：缺少或錯誤的 secret header → 拒絕。

**限流繞過**
- 來自非信任來源的請求偽造 `X-Forwarded-For` → 限流 key 仍是真實連線 IP。
- 輪替建立訪客以繞過帳號限流 → 被 `guest_create` 的 IP 限流擋下。
- PIN 暴力破解：同一來源超過門檻鎖定；Redis 連不上時退回單機記憶體仍能擋下、清空 Redis 僅重置計數不出錯（[07 §6](07-security.md#6-限流platformratelimit)、[ADR-DRAFT-15](../adr/ADR-DRAFT-15-redis-pin-throttling.md)）。
- 角色代碼大小寫、前後空白變化不能取得新的嘗試次數（正規化規則見 design/02 §2）。
- 帳號鎖定 DoS：攻擊者 IP 對受害者代碼連錯到被鎖之後，受害者從另一個 IP 用正確 PIN 仍能登入。
- 噴灑：同一 IP 對很多不同代碼各錯一次，超過「來源」層門檻後全部被擋；全站失敗數超過警戒門檻後門檻減半並產生告警指標。
- 有訪客 session 時，`login` 類別仍以 IP 計數（換訪客不能取得新額度）。
- 同一帳號開多條 WebSocket 連線送聊天 → 仍受帳號層級 `chat_*` 限流。

**即時通道**
- 具有效看房資格的玩家可訂閱 `party:{id}`，不能訂閱 `party:{id}:chat`。只有待審申請或無隊伍資格的帳號不能訂閱這兩個房間。非公會成員訂閱 `guild:{id}` 要拒絕。
- 被踢出、退出公會後，同一連線不再收到該房間事件與聊天（`subscription.revoked` 先於後續事件，含聊天快速通道）。
- 派送者停擺超過 2 分鐘、或 Redis 重啟期間被踢，之後仍不會收到該房間事件：撤銷事件不被丟棄，且 resync 時伺服器收回私密訂閱；客戶端不重新訂閱也收不到。
- Redis 停止期間被封禁，Redis 恢復後該 session 的 WebSocket 被關閉。
- 監聽 `lobby` 等公開房間，執行公會相關操作後斷言沒有 GUILD 資料出現（[08 §7](08-testing-and-quality.md#7-完成的定義definition-of-done)）。
- WebSocket 握手帶非白名單 `Origin` → 拒絕。

**輸入與資訊洩漏**
- 超過 1 MB 的 body → 413；超過字元上限的 Unicode 字串（含組合字元、emoji）→ 驗證失敗，資料庫 `CHECK` 也擋得住。
- `_html` 欄位送 XSS 語料（`testdata/xss/*.txt`）→ 儲存結果只剩白名單標籤；純文字欄位原樣儲存不跳脫。
- （日後有上傳功能時）上傳偽裝副檔名與 Content-Type 的檔案、polyglot 檔案 → 依 magic bytes 拒絕。
- 刻意觸發內部錯誤 → 回應是通用 `SYSTEM_INTERNAL_ERROR`，不含 SQL、堆疊、Redis key。
- `APP_ENV=demo`、`production` 組態下，`/dev/sessions`、`/debug/pprof` 不存在（404）。

**並發與 TOCTOU**（與 [08 §4](08-testing-and-quality.md#4-撰寫規則) 的並發測試互補，這裡從攻擊角度寫）
- 多個 goroutine 同時加入只剩一席的隊伍 → 只有一個成功。
- 同時送出申請與撤銷申請、同時轉讓公會會長與退出公會 → 不會出現沒有會長或兩個會長的狀態。

### 3.4 規則

- 修補任何資安問題，**先寫會失敗的濫用測試**再修（[08 §4](08-testing-and-quality.md#4-撰寫規則) 的通則）。
- L4、L5 確認的發現，修補 PR 必須附對應的 L2 測試。
- 濫用測試的期望值只能來自 [07](07-security.md)、design 文件（含各文件的業務規則附錄）；規格沒寫的行為先問使用者，不自行決定。

## 4. L4-a：Claude Code security-review（本機，每個 PR）

> 2026-12-02 Tian 決定：AI 資安審查只在本機（開 PR 前）用 Claude Code 執行，不使用 `anthropics/claude-code-security-review` action。
>
> 2026-12-09 Tian 決定：CI 直接呼叫 Claude API，在 PR 開啟、重新開啟與每次推送時做一般程式審查（2026-12-10 Tian 決定改為每次推送重審；`.github/workflows/claude-pr-review.yml` 執行 `scripts/claudereview`，使用 repo secret `ANTHROPIC_API_KEY`；訂閱附贈的 API 額度不含 Claude Code，所以不用 `claude-code-action`）。它不是 GitHub 的必過檢查，也不取代本節的本機審查（擁有者開的 PR 的審查 verdict 決定是否啟用 auto-merge，見 [ADR-DRAFT-18](../adr/ADR-DRAFT-18-ci-auto-fix-and-merge.md)）；只審查擁有者、成員、協作者開的 PR；fork 與 Dependabot 的 PR 不執行。repo 是公開的，審查留言中的安全性問題只寫位置，不寫攻擊方式；模型沒有任何工具，只收到差異（不含 sqlc 產生碼與 `go.sum`）、`AGENTS.md`，以及 `github-actions[bot]` 留下且第一行有版本標記的上一版審查報告，其他人的留言一律不讀；差異超過 800 KB 時不呼叫 API。殘餘風險與方案比較見 [ADR-DRAFT-17](../adr/ADR-DRAFT-17-ci-claude-pr-review.md)。

### 4.1 做法

AI agent 開任何 PR 之前，**必須**先在 Claude Code 執行 `/security-review` 審查本分支相對目標分支的變更，處理完發現，並把結果寫在 PR 描述的 `## Security review` 區段；規則本身定義在 [`AGENTS.md` §10](../../AGENTS.md#10-開-pr-前的資安審查ai-agent-必做)，PR 範本見 [`.github/pull_request_template.md`](../../.github/pull_request_template.md)。人工開發者建議同樣執行。PR 開著時再推送程式碼、契約、SQL、設定或 workflow 的變更，推送前重跑並更新該區段。

- 排除範圍：產生碼（所有 `sqlcgen`）。
- 自訂掃描指示：`.github/security-review/custom-scan.txt`，把 OneShort 特有、工具抓不到的規則告訴 Claude：
  - 授權判斷必須在寫入交易內、以最新資料、透過 domain policy（鐵則 6）；
  - 子資源查詢必須同時以父資源 ID 篩選；
  - 交易 callback 內（含間接呼叫）不得呼叫 Redis、HTTP；
  - 不得信任客戶端傳來的 account ID、character ID；
  - 新路由的 `Access`、限流類別（`RateLimit`）是否合理，request struct 是否以 `binding` tag 驗證每個欄位；
  - GUILD 資料不得送到公開房間；即時房間授權是否在資格消失時撤銷；
  - 「存在但無權看」應回 404；
  - 機密、個資不得出現在日誌、錯誤、事件 payload。
- 誤判過濾指示：`.github/security-review/false-positive-filter.txt`，例如：測試檔與 fixture 的本機憑證、只影響本機的 `APP_ENV=local` 路徑。資源耗盡情境只有在相關限流、容量或逾時確實涵蓋該路徑且有證據時才排除；不能因專案有共用限流與 body limit，就排除未受保護的握手、長連線或背景工作。

### 4.2 限制

- **結果不決定性**：同一個 diff 可能每次結果不同，因此只作輔助，合併關卡由 L1–L3 負責。
- **靠流程保證有跑**：CI 不會替你跑，漏跑時只能從 PR 描述的 `## Security review` 區段發現；review PR 時要確認該區段的 commit 是最新的。
- **只看 diff**：跨 PR 累積的設計問題看不到，由 AI 探測（§6）與 L5 補足。

### 4.3 發現的處理

- 真正的問題先修正再開 PR；嚴重度 HIGH、MEDIUM 的修正要附 L2 濫用測試。
- 判定為誤判時在 PR 的 `## Security review` 區段寫理由，必要時補進誤判過濾指示。
- 牽涉業務規則或安全取捨、無法自行判斷的，停下來問使用者，不開 PR。

## 5. L3：動態掃描（CI 內的臨時環境）

### 5.1 臨時環境

- 在 GitHub Actions runner 內用 `deploy/compose.ci.yaml` 起整套服務：PostgreSQL、Redis、`migrate up`、`seed-catalog`、`oneshort all`（CI 建出的同一個 image）。
- `APP_ENV=local`，以便用 `POST /dev/sessions` 取得各 persona 的 session 做驗證後掃描；另外以 `APP_ENV=demo` 設定啟動一次，斷言 `/dev/*` 不存在（同 §3.3 最後一項，這裡是對真正的 image 再驗一次）。
- 種子資料：`scripts/securityseed` 透過 HTTP API 建立 §3.1 的 persona 與資源（兩個公會、數個隊伍、密碼隊伍、申請），輸出 cookie 與資源 ID 給後續步驟。
- 只對這個臨時環境掃描，**絕不**對 Demo 或正式環境跑主動掃描（Render、Supabase、Vercel 的服務條款與共用資源）。

### 5.2 工具與觸發

| 工具 | PR（必過） | 每週（排程） |
|---|---|---|
| Schemathesis（待匯出 OpenAPI 規格後執行） | 每個 operation 少量範例，檢查：不得 5xx、回應符合 schema、狀態碼有在規格中宣告 | 範例數提高、啟用 stateful 測試（依 response link 串接操作） |
| OWASP ZAP | API 被動掃描：Automation Framework 匯入 OpenAPI、以 `MemberA` 身分送出請求、只跑被動規則（安全標頭、cookie 屬性、資訊洩漏） | `zap-api-scan` 主動掃描（注入、路徑穿越等），分別以 `Anon`、`GuestA`、`MemberA` 身分各跑一次 |
| Go fuzzing | 種子語料隨單元測試執行（`go test` 會自動跑 `testdata/fuzz` 內的語料） | 每個 fuzz 目標跑 5 分鐘：`sanitize`、攻略模板 JSON 驗證、角色代碼正規化（日後有上傳功能時加入 magic bytes 驗證） |
| govulncheck、Trivy | （已在 L1） | 對 `master` 與最新發布的 image 重跑，抓「程式沒改但新公開的 CVE」 |
| 例外到期檢查 | — | §2.3 |

- ZAP 規則門檻寫在 `.zap/rules.tsv`（每條規則 `IGNORE`／`WARN`／`FAIL`），PR 被動掃描以 high 風險為 `FAIL`。
- 每週排程失敗時自動開 issue（標籤 `security`），不阻擋任何 PR；但 issue 未處理前不得發版（列入發版檢查清單）。
- PR 的動態掃描 job 目標在 10 分鐘內完成；超過時先降低 Schemathesis 範例數，不降低 L2。

## 6. L4-b：AI agent 攻擊探測（自動化紅隊的探索部分）

> 依 §4 的決定，AI 攻擊探測也**只在本機**用 Claude Code 執行，不做成 GitHub Actions workflow。下文的臨時環境指本機用 compose 起的環境（與 §5.1 的 CI 臨時環境相同設定）；重放驗證腳本可以同時放進 CI。

### 6.1 可行做法

在本機的臨時環境內，讓 AI agent 扮演攻擊者，依威脅清單主動嘗試，輸出可重現的攻擊步驟，再由決定性步驟驗證。

```text
compose 起臨時環境 → securityseed 建 persona 與資源
        │
        ▼
AI agent（本機 Claude Code）
  輸入：各模組 HTTP 路由與 struct（`http.go`）、internal/events、design 文件、威脅清單、persona cookie、（針對 PR 執行時）PR diff
  工具：只允許「對 http://localhost:8080 送 HTTP／WebSocket 請求」的受限工具 + 唯讀原始碼
  輸出：findings.json（每項含：類別、步驟化的請求序列、預期 vs. 實際、嚴重度）
        │
        ▼
重放驗證（決定性腳本）：在全新的環境依 findings.json 重送請求，確認可重現
        │
        ├─ 重現成功 → 由人建立 GitHub Security Advisory 草稿（私密）
        │              → 修補 PR 必須附 L2 回歸測試
        └─ 無法重現 → 標為未確認，只留在本機
```

- 時機：手動執行；修改 identity、session、授權、即時房間、限流的 PR 開立前建議跑一次，核心模組（identity、party、guild）完成時各跑一次。
- 威脅清單：§3.3 的類別，加上「找出 L2 尚未涵蓋的變形」；針對某個 PR 執行時要求聚焦在 diff 影響的 operation。
- 白箱優先：給 agent 原始碼與契約，比純黑箱更有效率；它的價值在於**組合多個步驟**（例如：先升級訪客、再利用舊連線的訂閱）與**找出規格沒想到的路徑**。
- 預算控制：限制最大回合數與執行時間（例如 45 分鐘），每次執行記錄 token 用量。

### 6.2 隔離與安全

- 在本機執行，不需要任何 repo secret；確認的發現由人建立私密 Advisory 草稿。
- Agent 不能執行任意 shell：只開放受限的 HTTP 工具（白名單 base URL）與唯讀檔案工具。
- 環境內不放任何真實機密；`PIN_PEPPER`、`PARTY_PASSWORD_KEYS` 用臨時環境專用的隨機值。
- 公開 repo：findings 不貼在 PR 留言或公開 issue，只放在本機與私密 Advisory。

### 6.3 限制（為什麼不能當必過關卡）

| 限制 | 影響 | 對策 |
|---|---|---|
| 不決定性 | 這次找到、下次可能找不到；沒找到不代表沒有 | 只作探索；確認後轉成 L2 測試 |
| 涵蓋率無法保證 | 無法證明「所有 IDOR 都測過了」 | 涵蓋率由 L2 的契約驅動測試保證 |
| 誤判與幻覺 | agent 可能宣稱成功但其實沒有 | 一律經重放驗證才算數 |
| 成本與時間 | 每次數十分鐘、可觀的 token 用量 | 不每個 PR 跑；只在高風險變更與里程碑手動執行 |
| 測不到部署設定 | 臨時環境不是 Vercel／Render／Supabase；跨站 cookie、TLS、CDN、真實網域的 CORS、Supabase 對外 API 都不在範圍 | L5 真人測試涵蓋（§7） |
| 不做 DoS 與高流量測試 | 限流的實際承受度不在範圍 | 另行規劃負載測試 |
| Prompt injection | 回應中的資料可能誘導 agent | 環境只有我們自己的種子資料；工具受限；無寫入權限的 token |

結論：**可以做，但定位是「找新問題的探索工具」**；合併關卡由 L1–L3 的決定性檢查負責。

## 7. L5：真人滲透測試

| 時機 | 範圍 |
|---|---|
| 正式上線前 | 全系統，含部署設定 |
| 重大改版（identity、session、授權模型、新的對外入口如上傳、OAuth 提供者） | 變更範圍 + 相鄰功能 |
| 每年至少一次 | 全系統 |

L1–L4 涵蓋不到、必須由真人確認的項目：
- 正式網域下的 cookie 屬性（`SameSite`、`Secure`）、CORS 白名單、TLS 設定、安全標頭（在 Vercel、Render、AWS 實際回應上驗證）。
- **Supabase 對外 Data API**：確認本專案的 schema 沒有經 Supabase 的 REST／GraphQL 端點暴露（關閉 Data API，或確認暴露的 schema 不含業務資料並啟用 RLS），且 anon／service key 沒有流到前端。
- Redis（正式環境在 EC2）只綁內網、需要密碼；EC2 security group 只開必要 port。
- 管理後台與 moderation 流程的社交工程面、Discord OAuth 實際設定（redirect URI 白名單）。
- 商業邏輯：配對、公會權限在真實使用情境下的濫用方式。

結果處理：確認的弱點走 GitHub 私密 Advisory；修補 PR 附 L2 測試；測試報告摘要記在 `docs/security/pentest-YYYY-MM.md`（不含可直接利用的細節）。

## 8. CI 規劃

### 8.1 Workflow 檔案

| 檔案 | 觸發 | 內容 |
|---|---|---|
| `.github/workflows/ci.yml`（Phase 0 建立，再擴充） | `pull_request`、push `develop`／`master` | 既有 [08 §6](08-testing-and-quality.md#6-ci-關卡githubworkflowsciyml全部通過才能合併) 關卡 + `govulncheck`、`gitleaks`、Semgrep、`actionlint`／`zizmor`、Trivy image／config（build 之後）；L2 濫用測試隨整合測試執行 |
| `.github/workflows/codeql.yml` | `pull_request`、push、每週 | CodeQL `go`、`actions` |
| `.github/workflows/deploy-demo.yml` | push `demo`、`workflow_dispatch` | Demo 部署：`migrate up` → Render deploy hook → 等 `/readyz`（[10 §2.5](10-deployment-environments.md#25-部署流程demo-分支--demo-環境)）；機密放 GitHub `demo` environment |
| `.github/workflows/claude-pr-review.yml` | `pull_request` 的 `opened`、`reopened`、`synchronize`（目標 `develop`、`demo`、`master`），以及 `ready_for_review`（只處理擁有者送往 `develop` 的 PR） | Claude 一般程式審查並留言（V1，之後每次推送為 V2+，追蹤上一版報告）；擁有者開、目標為 `develop` 的 PR 在轉為可審查時也重審，另有 `reset`（先停用 auto-merge）、`verdict`（無法判讀時在 Actions 摘要顯示提交、原因和重跑方式）、`track-issues`（非草稿、最新提交審查與必要檢查通過後，為未解決的 Low、Suggestion 各開一張 Issue）、`automerge`（開單工作成功才啟用 auto-merge）與自動修正（`autofix`、`autofix-verify`、`autofix-push`；同一問題修正三次仍未解決或修正失敗時由 `autofix-stuck`、`autofix-failed` 加上 `needs-human` 標籤並 `@` 擁有者；需要 repo 變數 `AUTOFIX_ENABLED` 為 `true`；[ADR-DRAFT-18](../adr/ADR-DRAFT-18-ci-auto-fix-and-merge.md)）；審查本身不是 required check |
| `.github/workflows/delete-merged-branch.yml` | `pull_request` `closed`（目標 `develop`、`demo`、`master`） | 已合併且 head 在本 repo 的 PR，透過 [updateRefs](https://docs.github.com/en/graphql/reference/git#updaterefs) 要求刪除當下仍指向合併前的 head SHA。長期分支或已有新提交時略過。刪除失敗（含 404、422）時再查詢，已不存在視為成功，已更新則保留，查詢失敗或仍指向原提交時回報失敗；只有 `github.token`、不執行 PR 程式碼；auto-merge 必須用 GitHub App token 啟用，合併事件才會觸發這個 workflow |
| `.github/workflows/security-dast.yml` | `pull_request` | compose 臨時環境 → Schemathesis（PR 版）→ ZAP 被動掃描 → `APP_ENV=demo` 端點檢查 |
| `.github/workflows/security-weekly.yml` | `schedule` 每週一次、`workflow_dispatch` | ZAP 主動掃描、Schemathesis 深度、Go fuzz、對 `master` 與最新 image 重跑 govulncheck／Trivy、例外到期檢查；失敗開 issue |
| `.github/dependabot.yml` | — | `gomod`、`github-actions`、`docker` 每週 |

### 8.2 PR 必過清單（branch protection 的 required status checks）

| # | 檢查 | 來源 |
|---|---|---|
| 1–7 | [08 §6](08-testing-and-quality.md#6-ci-關卡githubworkflowsciyml全部通過才能合併) 既有關卡（含 `gosec` 與 **L2 濫用測試**） | `ci.yml` |
| 8 | `govulncheck` | `ci.yml` |
| 9 | `gitleaks` | `ci.yml` |
| 10 | Semgrep 自訂規則 | `ci.yml` |
| 11 | `actionlint` + `zizmor` | `ci.yml` |
| 12 | Trivy image + config | `ci.yml` |
| 13 | CodeQL | `codeql.yml` |
| 14 | Schemathesis（PR 版） | `security-dast.yml` |
| 15 | ZAP 被動掃描 | `security-dast.yml` |
| 16 | 正式組態無開發端點 | `security-dast.yml` |

**不是** required check，但透過設定強制處理：
- 本機 Claude security-review：結果記在 PR 描述（§4）。
- 每週排程與 AI 探測：失敗或確認的發現開 issue／Advisory，未處理前不得發版。

### 8.3 Branch protection 設定（`develop`、`master`）

- Require a pull request before merging；不允許直接 push。
- Require status checks to pass：§8.2 第 1–16 項；Require branches to be up to date。
- Require conversation resolution before merging。
- Do not allow bypassing（含管理員）。
- 開啟：secret scanning、push protection、Dependabot alerts、private vulnerability reporting。
- Actions 設定：外部貢獻者的 workflow 需核准；預設 `GITHUB_TOKEN` 權限為唯讀。

### 8.4 供應鏈規則（CI 本身）

- 所有第三方 action 固定到完整 commit SHA（註解標版本），由 Dependabot 更新。2025 年 `tj-actions/changed-files` 的標籤被竄改事件，就是只用版本標籤時的風險。
- 掃描工具（Trivy、gitleaks、Semgrep、ZAP、Schemathesis）以固定版本的容器映像或附 checksum 的 binary 執行。
- 這些 CI 工具不是 Go 相依，不受 [framework/01](01-tech-stack.md) 的依賴清單約束，但新增 CI 工具仍要在本文件登記。
- 每個 workflow 明確寫 `permissions`，預設 `contents: read`。

### 8.5 已導入的工具與執行方式（roadmap 0.8）

| 工具 | 版本 | 執行方式 | 所在 workflow／job |
|---|---|---|---|
| `govulncheck` | v1.10.0 | `go run golang.org/x/vuln/cmd/govulncheck@<版本>`（Go checksum database 驗證） | `ci.yml` `checks` |
| `gitleaks` | v8.30.1 | `go run github.com/zricethezav/gitleaks/v8@<版本> git`，PR 只掃 base..head 的 commit；規則與 allowlist 在 `.gitleaks.toml` | `ci.yml` `secrets` |
| Trivy | 0.77.0 | 官方 release binary，以 sha256 驗證後執行；`image`（`--ignore-unfixed`，CRITICAL／HIGH）與 `config deploy/`（HIGH 以上） | `ci.yml` `image` |
| `actionlint` | v1.7.12 | `go run github.com/rhysd/actionlint/cmd/actionlint@<版本>` | `ci.yml` `workflows` |
| `zizmor` | `zizmorcore/zizmor-action` v0.9.2 | action 固定 SHA；`min-severity: high` | `ci.yml` `workflows` |
| CodeQL | `github/codeql-action` v4.39.5 | `go`（autobuild）、`actions`；`security-extended` | `codeql.yml` |
| Claude PR 審查 | Claude API（`claude-sonnet-5-5`） | `go run ./scripts/claudereview`（只用標準函式庫）；secret `ANTHROPIC_API_KEY` | `claude-pr-review.yml` `review` |
| Dependabot | — | `gomod`（`/`）、`github-actions`、`docker`、`docker-compose`（`/deploy`），每週、目標分支 `develop` | `.github/dependabot.yml` |

- 用 `go run <模組>@<版本>` 執行的 Go 工具由 Go checksum database 驗證內容，等同固定 checksum；升級時改 `ci.yml` 開頭的版本變數。
- Docker base image（`deploy/Dockerfile`、compose、CI service container）一律固定 digest，由 Dependabot 更新。
- §8.3 的 branch protection、secret scanning、push protection 是 GitHub repo 設定，由 repo 擁有者在後台完成。
- Claude security-review 不在 CI（§4）；`ANTHROPIC_API_KEY` 只供 Claude PR 審查 workflow 使用。

## 9. 導入順序

不必一次到位，依投入與效益排序：

1. **Phase 0 完成後立即**（roadmap 0.8）：`govulncheck`、`gitleaks`、Trivy、`actionlint`／`zizmor`、CodeQL、dependency review、Dependabot、branch protection（§8.3）。全部是設定，幾乎不用寫程式。
2. **Claude security-review**：本機 `/security-review` 與自訂指示檔（`.github/security-review/`），不加 CI workflow（§4）。
3. **L2 基礎**：`abuse.Personas`、存取矩陣、契約完整性、Origin 檢查（隨 identity 模組實作一起做）；IDOR 登記檢查在第一個有子資源的模組（party）開始時啟用。
4. **L3 PR 版**：`compose.ci.yaml`、`securityseed`、Schemathesis、ZAP 被動掃描。
5. **Semgrep 自訂規則**：隨對應程式碼出現時逐條加入。
6. **每週排程**與 **AI 攻擊探測**：核心模組（identity、party、guild）完成後。
7. **真人滲透測試**：正式上線前。

## 10. 相關文件

- [07 安全](07-security.md)：被驗證的規則本身
- [08 測試與品質關卡](08-testing-and-quality.md)：測試分層與既有 CI 關卡
- [09 設定、觀測、部署](09-operations.md)
- [ADR-DRAFT-11](../adr/ADR-DRAFT-11-security-testing-pipeline.md)
