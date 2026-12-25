---
description: 共用 AI PR 工作流程與後端規則的分工、升版和驗證
covers:
  - .github/workflows/ai-pr.yml
  - AGENTS.md
---

# ADR-DRAFT-22：以共用工作流程執行 AI PR 自動化

- 狀態：草稿
- 日期：2026-12-14
- 範圍：GitHub Actions、PR 審查與合併
- 取代：[ADR-DRAFT-17](ADR-DRAFT-17-ci-claude-pr-review.md) 與 [ADR-DRAFT-18](ADR-DRAFT-18-ci-auto-fix-and-merge.md) 的本地 Go 工具與工作流程分工。原有的分級、修正與合併條件保留。

## 背景

審查、修正、開單與分支清理由多個儲存庫各自維護時，同一條規則須重複修改。後端仍需控制目標分支、分級、產生碼與 Go 驗證。

## 決策

[ai-pr.yml](../../.github/workflows/ai-pr.yml) 呼叫 [ai-pr-workflow](https://github.com/tian841224/ai-pr-workflow) 的 `pr.yml`，固定使用通過 CI 的完整提交 SHA。共用流程負責讀取報告、判定、修正、開單、啟用合併與清理。後端保留以下設定。

- 同儲存庫、非 Dependabot 的擁有者、成員與協作者送往 `develop`、`demo`、`master` 時，開啟、重新開啟或推送都重審。轉為可審查只處理擁有者送往 `develop` 的 PR。重審前停用上一輪自動合併，使用者觸發前三種事件時也嘗試移除 `needs-human`。
- 使用目標提交的 [AGENTS.md](../../AGENTS.md) 補充五級判準。只在目標分支合併規範後才會讀到新版。排除所有 `sqlcgen` 目錄和根目錄 `go.sum`。未指定模型，審查與修正在執行時採用最新的 Sonnet，查詢失敗改用共用流程的固定版本。審查請求最多輸出 128,000 tokens、逾時 900 秒，PR 留言仍受長度限制。
- 只有擁有者送往 `develop` 且未標記 `needs-human` 的 PR 可繼續。報告須對應最新提交且判定有效。仍有 Critical、High、Medium 且 `AUTOFIX_ENABLED=true`、`AI_PR_WRITE_FILES` 未設定或為空時才修正。若指定額外檔案，呼叫端會停用修正，防止共用流程透過變數擴大寫入範圍。只寫入 `internal/`、`db/`、`docs/`、`cmd/`，禁止修改任何層級的 `sqlcgen/`。Low、Suggestion 最多順帶修五項，另排除 `db/queries/` 和 `db/migrations/`。同一必修問題連續四筆不同提交未解決或自動修正流程失敗時，標記 `needs-human` 並留言。
- 修正後依 `go.mod` 選用工具鏈，在隔離工作執行 gofmt、build、vet、test、archcheck。驗證成功且 PR 仍指向原提交時，才用 GitHub App 推送。沿用 `ANTHROPIC_API_KEY`、`AUTOFIX_APP_ID`、`AUTOFIX_APP_PRIVATE_KEY`，個別傳遞。
- 非草稿、審查與必要檢查通過後，為未解決的 Low、Suggestion 依 PR 與問題編號去重開單。開單成功才由 GitHub App 啟用自動合併。合併後只刪除同儲存庫且仍指向原提交的短期分支，保留三條長期分支。單純關閉不清理。

## 考慮過的方案

| 方案 | 安全性 | 維護性 | 效能 |
|---|---|---|---|
| 保留本機 Go 工具，各自同步修正 | 範圍由本機程式控制，各處須分別更新保護機制 | 多份報告解析和自動化邏輯易分歧 | 審查也須準備 Go 工具鏈 |
| 採用固定 SHA 的共用流程 | 逐版核對來源與授權，工具與流程取自同一提交 | 共用邏輯集中，專案細則留在後端 | 多一次共用儲存庫檢出，只有驗證修正才需要 Go |

選擇後者。引用浮動標籤會讓其他儲存庫的更新直接改變本專案的執行內容，因此只用標籤辨識發行版本。

## 後果

升版時核對共用版 CI 與標籤指向，再更新呼叫端 SHA。共用版驗證報告欄位、判定與內容摘要，不完整或無法確認的結果停止自動化。工作名稱與訊息格式以共用版為準。原本的必要檢查、部署及本機 PR 前審查規則不變。

固定 SHA 只固定流程，不固定模型。新版 Sonnet 發布後，審查結果、是否自動合併、費用與可用的輸出上限會隨之改變，換來不必為每次模型更新升版。目前的 `claude-sonnet-5-6` 支援 128,000 tokens 輸出。新模型不接受現有請求時，審查失敗且不啟用自動合併，Actions 紀錄出現 `Claude API HTTP 400`。此時在 `ai-pr.yml` 的 `with` 加上 `model`，指定先前可用的模型 ID。本專案沒有傳入 `AI_PR_MODEL`，設定該變數不會生效。

## 驗證方式

以 actionlint 檢查呼叫端，對照固定版本的輸入與事件條件，執行 YAML 的驗證命令和 `make check`。

共用流程升版、調整 `ai-pr.yml` 設定或修改 `ai-pr.mjs` 時，須手動執行相容性測試，並在 PR 的「驗證」區段列出共用流程的完整提交 SHA、執行指令與結果。這項測試不在 CI 或 `make check` 內。

依[開發工具](../framework/01-tech-stack.md#3-開發工具)準備環境，從後端根目錄執行 `node .github/tests/ai-pr.mjs ../ai-pr-workflow`。最後一個參數指向含指定提交的本機共用流程儲存庫。測試以模擬回覆驗證採用的模型、選修範圍、五項上限與重複判定，不會發送 PR 內容或執行 GitHub 操作。

升版時以隔離資料確認以下行為，再於實際 PR 核對留言、合併與分支清理。

| 情境 | 預期 |
|---|---|
| 一項必修，另有 SQL、產生碼與六個可修的 Low 或 Suggestion | 先排除 SQL 來源和產生碼，再依序取五個可修項目。必修仍可寫入 SQL 來源，任何等級都不能修改產生碼 |
| 只剩 Low 或 Suggestion | 不啟動修正。通過必要檢查後依 PR 與問題編號開單，重跑沿用舊單 |
| 相同編號、路徑、等級的必修問題出現在四份報告 | 四筆不同提交才轉交人工，同一提交重跑只計一次 |
| 設定額外的 `AI_PR_WRITE_FILES` | 暫停自動修正，保留審查和其他符合條件的流程 |
| 已合併但來源分支已有更新，或關閉未合併的 PR | 保留分支 |

## 相關文件

- [CI 資安關卡](../framework/12-security-testing.md)
- [Git 與 PR](../framework/13-conventions.md#9-git-與-pr)
