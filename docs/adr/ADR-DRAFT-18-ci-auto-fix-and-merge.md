---
description: PR 自動修正、合併前逐項開立 Issue 與自動合併的條件
covers:
  - .github/workflows/claude-pr-review.yml
  - scripts/reviewverdict/
  - scripts/claudefix/
---

# ADR-DRAFT-18：CI 自動修正審查發現並自動合併

- 狀態：草稿（Tian 於 2026-12-10 要求並確認：敏感路徑也全自動、依本文調整 AGENTS.md §9／§10、授權列出設定後由 agent 以 gh 套用 auto-merge 與分支保護；GitHub App 與私鑰由 Tian 建立）
- 日期：2026-12-10
- 範圍：CI；部分取代 [ADR-DRAFT-17](ADR-DRAFT-17-ci-claude-pr-review.md) 的「模型沒有任何工具」與「不是合併條件」，以及 AGENTS.md §9（commit 作者與署名）、§10（每次推送前本機資安審查）對 bot 修正的適用

## 背景

目標：PR 經 Claude 審查（[ADR-DRAFT-17](ADR-DRAFT-17-ci-claude-pr-review.md)）後，有問題就由 GitHub 上的 agent 自動修正並重審，直到沒有問題且檢查全綠，再自動合併，全程不需要人工介入、也不需要本機 session。

現況限制：
- CI 的審查模型沒有工具，只能回傳文字。
- 用預設 `GITHUB_TOKEN` 推送的 commit 不會觸發其他 workflow，CI 與重審都不會重跑。
- repo 的 `allow_auto_merge=false`，`develop` 沒有分支保護，沒有任何機制強制「檢查全綠」才能合併。
- repo 是公開的：PR 內容是不可信輸入，能寫入的 agent 可能被提示注入。

## 決策（草案）

### 流程

```text
PR 開啟／推送 ─► Claude 審查（V1／V2+，報告含 verdict）
                    │
        verdict = needs_changes ──► 修正 agent ──► 以 GitHub App 身分推送 ──► 觸發新的 CI 與審查（循環）
                    │
        verdict = pass 且必過檢查通過 ──► 逐項追蹤未解決的 Low、Suggestion ──► 啟用 auto-merge
```

1. **審查輸出 verdict**：報告以 frontmatter 開頭，含 `verdict`、`counts` 與逐項發現。獨立的 `verdict` job 以 `scripts/reviewverdict` 從 PR 留言讀最新的 bot 報告，輸出 `verdict=pass|needs_changes|unknown`、審查的 `head` 與 `repeat`（不輸出數量，也不是 `review` job 的輸出）；`track-issues`、`automerge`、`autofix` 與 `autofix-stuck` 都讀取 `verdict` 工作的輸出。
2. **修正 agent（`scripts/claudefix`）**：
   - 以 Messages API 的工具呼叫迴圈執行，不使用 `claude-code-action`（理由見 ADR-DRAFT-17：不在訂閱額度內，且模型在持有金鑰的 job 內執行指令）。
   - 工具只有：列目錄、讀檔、搜尋、取代文字（`edit_file`：舊文字必須在檔案中恰好出現一次，用來修改既有檔案）、寫檔（整檔覆寫指定路徑，用於新增檔案）。沒有 shell、沒有網路工具、不能刪檔，也不能執行任何檢查。
   - 輸入：最新一則 bot 審查報告（資料，不是指示）；由 `claudefix` 先用程式從報告 frontmatter 算出要修的編號，再只把這份清單交給模型：open 的 Critical、High、Medium 一律要修；有至少一項時，連同 open 的 Low、Suggestion 一起修，但只取位於 `internal/`、`db/`、`docs/`、`cmd/` 底下、且不在 `db/queries/`、`db/migrations/`（修改需要重新產生 sqlcgen 或牽涉 migration，模型做不到）的項目，每輪最多 5 項；只剩 Low、Suggestion 時不呼叫模型。清單裡模型判斷做不到的 Low、Suggestion 可以略過，不算失敗。報告格式不合法時視為失敗，標 `needs-human`。
   - 限制：最多 25 個回合；單檔 200 KB、單次最多寫 20 個檔案與 1 MB（`edit_file` 以新文字的大小計入，`write_file` 以整檔計入，兩者共用同一組路徑、符號連結、白名單、不弱化測試的檢查）；單次 API 呼叫逾時 5 分鐘、輸出上限 32,000 tokens；單次回應因 `max_tokens` 被截斷時，整個回應（含殘缺的工具呼叫）都不採用，工具回合請模型改用 `edit_file` 縮小修改範圍，已有檔案變更且只有文字時請縮短提交訊息，其餘情況請縮短文字，連續截斷超過 2 次才算失敗，`refusal` 仍直接失敗；寫檔路徑白名單 `internal/`、`db/`、`docs/`、`cmd/`（其中 sqlc 產生碼目錄 `sqlcgen/` 也拒絕，因為只能由來源 SQL 重新產生；其他位置一律拒絕，包含 `scripts/`、`.github/`、`.claude/`、`AGENTS.md`、`go.mod`、`go.sum`、`Makefile`、`deploy/` 與所有根目錄檔案）；路徑不得含 `..`、絕對路徑或 `.git`，並檢查符號連結不能跑出 PR 目錄。變更清單以換行分隔，原始與解析後的路徑皆不得含 CR、LF；既有測試檔不得減少測試函式或新增 `t.Skip`。
   - 驗證與推送不在 agent 內：修正產生 patch 後，由沒有機密的 job 套用並執行 `gofmt`、`go build`、`go vet`、`go test`（單元測試）與 archcheck；通過才由持有 App token 的 job 推送。完整的 lint、整合測試由推送後的 CI 必過檢查把關。
   - 三個 job 隔離：`autofix`（只有 API 金鑰，只執行目標分支的程式）、`autofix-verify`（執行 PR 的程式碼，沒有任何機密）、`autofix-push`（持有 App token，不執行 PR 的程式碼），透過 artifact 傳遞檔案，另由產生端輸出 patch 的 SHA-256，驗證與推送工作套用前各自比對同一份摘要，缺失或不符就停止，避免 PR 的程式碼經由 `$GITHUB_ENV` 等檔案影響持有機密的步驟。
   - commit 訊息：修正 agent 的最後一則回答就是 commit 訊息，`claudefix` 以 git-commit 規範檢查（類型與模組標題、條列內文、不含署名行與程式碼圍欄）；驗證也擋下 `@` 提及、`#` 加數字的參照和 GitHub Issue 或 PR 網址（合併後會通知使用者或關聯 issue）；格式不符時最多請模型重寫 2 次，仍不符則整個修正失敗；訊息經 artifact 檔傳給 `autofix-push`，以 `git commit -F` 提交。
   - 開關：repo 變數 `AUTOFIX_ENABLED` 必須是 `true` 才會執行（預設關閉）。
3. **推送身分**：用 GitHub App 的 installation token 推送到 PR 分支（不用 `GITHUB_TOKEN`，才會觸發新的 workflow）。App 只授予該 repo 的 `contents: write`、`pull-requests: write`（標籤與留言用 workflow 的 `GITHUB_TOKEN`）。
4. **停止條件與通知**：沒有固定的修正輪數上限（Tian 2026-12-10 決定，取代原先的「最多 3 輪」）。最近連續四份審查報告都有同一個（編號、檔案、嚴重等級相同）還開著的 Critical、High、Medium 問題時（同一個問題已修正三次仍未解決，Tian 2026-12-10 以「修正三次」為準），停止自動修正（由 `reviewverdict` 的 `repeat` 輸出判斷）；修正失敗、驗證失敗、推送失敗或沒有可自動修正的內容時也停止。計算以「審查的 commit」為單位：同一個 commit 因重跑 workflow 或重新開啟 PR 多留的報告只算一份（以最後一份為準）。停止時加上標籤 `needs-human`，並在 PR 留言 `@` 擁有者，由 GitHub 通知；有該標籤的 PR 不再修正，也不啟用 auto-merge；人工推送新的 commit 時，`reset` job 會自動移除標籤（`sender.type == 'User'`；自動修正以 App 身分推送，不移除，避免停止條件被自己清掉），自動化才會再處理這個 PR（`verdict` job 讀即時標籤並輸出 `flagged`，`autofix`、`autofix-stuck` 與 `automerge` 都以它為準，不用事件觸發當下的標籤快照，所以人工推送的那一次執行就會處理），若最近四個 commit 的報告仍有同一個問題，會再次停止；人工不推送時仍可手動移除標籤。沒有輪數上限的代價：每一輪都找到不同的新問題時會一直修正下去，花費只受 Anthropic Console 的用量上限約束。
5. **合併**：每次 `synchronize` 開始時，`reset` 先停用 auto-merge 並確認結果。擁有者送往 `develop` 的非草稿 PR，必須取得目前 head 的 `verdict = pass`，且沒有 `needs-human` 標籤，才執行下方的 `track-issues`。這項工作等待必要檢查通過並完成開單。`automerge` 只在 `track-issues` 成功後執行，再次確認沒有 `needs-human`，才用 GitHub App 啟用 auto-merge（merge commit）。用 `GITHUB_TOKEN` 合併時，產生的 push 與 closed 事件不會啟動其他 workflow，`develop` 上的 CI、CodeQL 與刪除分支都不會執行（2026-12-10 實際發生於 #43、#44）。
   - `verdict` 由 `scripts/reviewverdict` 讀報告判斷：只認第一行版本標記與緊接的 frontmatter；`verdict`、`counts`、逐項發現任一處不一致、格式不符、回覆被截斷時一律是 `unknown`，不會是 `pass`。`pass` 的條件是沒有 open 的 Critical、High、Medium。
   - `verdict` job 檢出的是目標分支的程式碼（不是 PR 的），用它的 `reviewverdict` 從留言 JSON 找出 `github-actions[bot]` 最後一則帶版本標記的留言（他人留言一律不採用），並確認報告審查的 commit 就是目前的 head（選取與比對邏輯都在 `reviewverdict` 並有單元測試），所以 PR 無法改動 `reviewverdict` 的程式。啟用時加 `--match-head-commit`，讓 GitHub 在 head 已改變時拒絕。
   - 限制：`pull_request` 事件執行的是 PR 合併結果裡的 workflow 檔，所以同一個 PR 仍然可以改 `reset`、`verdict`、`automerge` 的步驟（例如拿掉 verdict 判斷）；`reviewverdict` 取自目標分支只保護了判斷程式本身。信任邊界因此依賴：只自動合併擁有者開的 PR、修正 agent 不得寫入 `.github/`（App token 也沒有 `workflows` 權限）、分支保護的必過檢查。階段 3 評估把 `reset`、`verdict`、`automerge` 拆成 `pull_request_target` workflow（取自目標分支，PR 無法改動；不檢出 PR 程式碼）以消除這個前提，需先確認 zizmor 的 `dangerous-triggers` 規則可以接受。
   - `reset` 對停用與確認各最多重試 3 次，仍無法確認時 job 失敗、`review` 與其後的 `verdict`、`automerge` 都不執行。殘餘風險：連續失敗時上一版啟用的 auto-merge 可能留著，新 commit 會在必過檢查通過後被合併；這是分支保護必過檢查（以及人工發現 `reset` 失敗）要兜底的情況。
   - 只自動合併目標為 `develop` 的 PR；往 `demo`、`master` 的 PR（發版、部署 Demo）仍由人合併。
   - 送審的差異不含 `**/sqlcgen/**` 與 `go.sum`，所以這兩類變更不在審查的 `pass` 判斷內；它們依賴分支保護必過檢查中的 `Generate, lint, test`（產生碼與 schema 一致）與依賴相關檢查把關，設定必過檢查時這項不能省略。
   - 首次引入：目標分支尚未有 `scripts/reviewverdict` 時（本機制的第一個 PR），`verdict` 會因 build 失敗而讓 `automerge` 不執行、不啟用 auto-merge，這是預期行為，不是設定問題。
6. **不處理的 PR**（`verdict` 等 job 不執行，不加標籤也不留言）：PR 作者不是 repo 擁有者、目標不是 `develop`，或來自 fork、Dependabot。
7. **敏感路徑也全自動**（Tian 2026-12-10 決定，與本 ADR 原先建議的「停在 needs-human」不同）：`db/migrations/`、`internal/identity/`、`internal/platform/httpx/`、`internal/platform/principal/`、`internal/platform/crypto/`、`internal/platform/config/` 與其他程式碼，修正與合併都由自動化處理，不另外停下來。唯一的硬限制是修正 agent 的寫檔工具不能修改自動化本身與它的規則：`.github/`（App token 也不授予 `workflows` 權限）、`.claude/`、`AGENTS.md`、`scripts/claudereview/`、`scripts/reviewverdict/`、`scripts/claudefix/`；審查發現落在這些檔案時，標 `needs-human`。報告含 Critical 不會直接停止，仍受「同一個問題修正三次仍未解決就停止」的條件約束。

### 執行來源與判讀規則

- 維持同一個 `pull_request` 工作流程。停用與重新啟用合併的步驟取自合併結果。判讀、開單與修正程式則取自目標分支。自動合併仍限擁有者在同一儲存庫送往 `develop` 的非草稿 PR，且要求最新提交、審查通過、沒有待人工處理標籤、必要檢查與開單都成功。拆成獨立流程需要額外協調每次推送的審查與合併狀態，本次保留上述限制。
- `autofix-push` 的 App 權限只要求 `contents: write`，用於 [HTTP Git 推送](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/authenticating-as-a-github-app-installation)。讀取 bot 帳號使用獨立的唯讀工作權限。`automerge` 才要求 App 同時具備 PR 寫入權限，負責確認標籤和啟用自動合併。
- 先將 `scripts/claudefix` 及其共用套件合併到目標分支，確認能編譯且測試通過，再啟用 `AUTOFIX_ENABLED`。腳本缺少時關閉自動修正，人工修正並推送重審。若工作已失敗，確認新提交已清除 `needs-human` 後再追蹤新一輪結果。
- 差異與上一版報告分開標示，內容中的分隔符號先轉義。判讀版本和提交以程式產生的首行標記為準，模型自填的 `review_version`、`reviewed_commit` 僅供閱讀。無報告、提交不符、截斷或內容無法判讀時，Actions 摘要會說明停止原因和如何重跑。自動修正和開單共用問題編號規則，要求 F 加不含前導零的正整數，同一份報告不可重複。
- 既有測試的函式和略過次數只能檢查結構。審查需另核對關鍵行為，例如把錯誤碼與資料未變的斷言移到共用函式可接受，只留下「請求失敗」則應提出覆蓋不足的意見。數量檢查與模型審查都不能保證語意等價。
- 截斷重試保留上一輪的工具結果，再附上重試指示。[Messages API](https://platform.claude.com/docs/en/api/messages/create) 會合併連續相同角色的訊息，合併後仍維持[工具結果在文字之前](https://platform.claude.com/docs/en/agents-and-tools/tool-use/handle-tool-calls)的順序。

### 合併前追蹤審查意見（2026-12-13）

Tian 確認每個未解決的問題各開一張公開 Issue。開單失敗就停止自動合併，原自動修正門檻維持不變。

- `track-issues` 只處理擁有者送往 `develop` 的非草稿 PR。審查通過後等待 GitHub 必過檢查通過，再以目標分支的 `reviewverdict -issues` 重讀最新的 bot 報告，核對提交與未解決數量。每次寫入前重查 PR 狀態、目標分支、提交與 `needs-human`。
- 只為 `open` 的 Low、Suggestion 開單，不受自動修正的目錄與數量限制。Issue 以等級與摘要為標題，內文列出背景、觸發情境與影響、建議作法和可驗收的具體結果。檔案與行號、提交和審查留言連結供查證。標題與說明中的裸網址以純文字顯示。沒有待追蹤項目時不開單。只有此工作取得 `GITHUB_TOKEN` 的 `issues: write`，GitHub App 權限不變。
- 審查報告為每個待開單項目提供單行純文字的 `summary`（最多 80 字）、`background`、`impact`、`recommendation`、`verification`（後四欄各最多 300 字）。安全性問題五欄只填「需在本機確認」，Issue 不轉貼細節。缺欄位或格式錯誤時整批不送出，須重新審查。合併前使用目標分支的開單程式，格式更新當次的 PR 需人工核對並補寫舊版產生的 Issue。
- 同一 PR 以問題編號辨識，分頁查詢 `github-actions[bot]` 建立的 Issue，包含已關閉的單。首行識別標記相同就略過，不修改人工處理結果。若模型為同一問題重新編號，或有人移除識別標記，仍可能重複開單。
- 檢查、報告驗證或 GitHub 寫入失敗會讓工作失敗，`automerge` 必須等它成功。暫時性錯誤可重跑失敗的工作，只補缺少的單。若報告格式不符，需重跑審查。首次導入時，目標分支還沒有支援 `-issues` 的程式，需人工核對該 PR 的審查結果、開單與合併。

### 對現有規則的調整（需 Tian 同意）

| 規則 | 調整 |
|---|---|
| AGENTS.md §9 commit 作者 | 自動修正的 commit 作者是 GitHub App（`oneshort-autofix[bot]`），訊息照 git-commit 規範；其餘 commit 仍是 Tian |
| AGENTS.md §9 不加 AI 署名 | 自動修正的 commit 也不加 AI 標記與 `fix(auto)` 前綴（Tian 2026-12-11 決定），只靠作者 `oneshort-autofix[bot]` 辨識；人工 commit 不變 |
| AGENTS.md §10 推送前本機資安審查 | bot 的修正推送以 CI 的決定性掃描（CodeQL、gosec、gitleaks、dependency review）與 Claude 審查的資安項目取代本機 `/security-review`；人工推送仍照 §10 |
| ADR-DRAFT-11、17 「AI 審查不是必過關卡」 | AI 審查的 verdict 成為「是否啟用 auto-merge」的條件，但不是 GitHub 的必過檢查；必過檢查仍只有決定性檢查 |

## 需要 Tian 完成或授權的事（我不處理憑證與 GitHub 設定，除非明確授權）

1. 建立 GitHub App（只授予 `contents`、`pull-requests` 寫入，不授予 `issues`、`workflows`），安裝到本 repo，把 App ID 與私鑰存成 repo secret（`AUTOFIX_APP_ID`、`AUTOFIX_APP_PRIVATE_KEY`）。私鑰不得貼進對話或 repo。
2. 啟用 repo 的 auto-merge，並為 `develop` 設分支保護的必過檢查（`Generate, lint, test`、`Image build and scan`、`Workflow lint`、`gitleaks`、`Analyze (go)`、`Analyze (actions)`、`CodeQL`；不要求人工審核、不要求分支必須最新、管理員不受限）。Tian 已授權由 agent 以 `gh` 套用，但每次套用前要先列出設定內容並取得確認。
3. 在 Anthropic Console 為 `ANTHROPIC_API_KEY` 設用量上限（沒有修正輪數上限，每次推送都會有審查，花費只受這個上限約束，請務必設定）。

## 考慮過的方案

| 方案 | 結論 |
|---|---|
| A. 使用 `anthropics/claude-code-action` 修正 | 拒絕：同 ADR-DRAFT-17，無法使用附贈額度，且模型能在持有金鑰的 job 內執行指令 |
| B. 自己寫工具呼叫迴圈（`scripts/claudefix`），工具白名單、無 shell | 採納：攻擊面可控，可用假 API 與暫存目錄單元測試 |
| C. 桌面版 Auto-fix 迴圈修正、人按合併 | 不滿足需求（需要本機 session 開著），保留為備援 |
| D. 敏感路徑停在 `needs-human`、其餘全自動 | 建議但未採納（Tian 2026-12-10 決定全自動）：資安與資料敏感路徑的錯誤由 AI 修正後直接合併，殘餘風險由 Tian 接受，見後果 |
| E. 用 PAT 推送 | 不採納：PAT 綁個人帳號、權限範圍大；GitHub App 可限定 repo 與權限，且身分可辨識 |

## 後果

**好處**
- 擁有者開的 PR 可全程自動：審查 → 修正 → 重審 → 合併。

**代價與殘餘風險**
- 敏感路徑（migration、授權、session、加密、設定）的變更由 AI 修正後也會自動合併，沒有人工檢查點；決定性檢查與整合測試是唯一保證。
- AI 審查不確定性高：`verdict = pass` 不代表沒有問題；只有決定性檢查是必過關卡，錯誤的修正仍可能被合併。以連續相同問題的停止條件、修正 agent 的路徑白名單、App 權限最小化與用量上限控管，並保留 `needs-human`。
- 持有 API 金鑰與 App token 的 job 會讀取 PR 內容（不可信輸入）。限制：僅處理擁有者開的同 repo PR、修正 agent 沒有 shell 與網路工具、寫檔路徑白名單、不能改 workflow。
- 修正 agent 可能為了通過測試而改測試；以 CI 全綠加審查（不得弱化或刪除測試的檢查項目）降低風險，無法完全避免。
- 沒有輪數上限，每個 PR 的 API 花費隨修正與審查的輪數增加。

## 分階段實作

1. **階段 1：verdict 與自動合併（不含修正）**：`scripts/reviewverdict`、`reset`、`verdict` 與 `automerge` job（`synchronize` 先停用 auto-merge，`pass` 才啟用）；只自動合併擁有者開的 PR。`needs-human` 標籤與連續相同問題的停止條件隨階段 2 加入（階段 1 沒有修正，非 `pass` 時只是不啟用 auto-merge）。需要上述 2 的 repo 設定，設定前 `automerge` job 會因 GitHub 拒絕 `--auto` 而失敗，不影響合併條件。
2. **階段 2：修正 agent**：`scripts/claudefix`、`autofix`／`autofix-verify`／`autofix-push`／`autofix-failed`／`autofix-stuck` 五個 job、GitHub App 推送；需要上述 1、3 項。首次實跑前先確認 App 已安裝到本 repo 且權限正確，並以 `AUTOFIX_ENABLED` 控制啟用。
3. **階段 3：強化**：修正 agent 的提示注入與弱化測試檢查、成本統計、失敗通知。

每個階段是一個 roadmap 項目、一個分支、一個 PR。

## 驗證方式

- `scripts/claudefix`：假 API 的單元測試（工具白名單、路徑拒絕、回合與大小上限、拒絕刪檔、檢查失敗不推送）。
- workflow：`actionlint`、`zizmor`；在測試用 PR 驗證 `needs_changes → 修正 → 重審 → pass → 合併` 的完整流程，以及同一個問題修正三次仍未解決、修正失敗與無可修內容都會停在 `needs-human` 並 @ 擁有者。
