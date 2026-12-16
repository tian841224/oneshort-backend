---
name: open-pr
description: 在 OneShort Server repo 開 PR、或推送新的變更到已開著的 PR 之前使用。包含開 PR 前必做的 /security-review、PR 標題與內文格式（照 PR 範本、不加 AI 標記），以及同一時間只開一個 PR 的規則。
---

# open-pr：開 PR 或更新 PR

規則來源：`AGENTS.md` §9、§10，`docs/framework/12-security-testing.md` §4.2，`.github/pull_request_template.md`。

## 1. 同一時間只開一個 PR

1. 先查目前開著的 PR：`gh api 'repos/<owner>/<repo>/pulls?state=open'`。
2. 已經有開著的 PR：**新的修改加在那個 PR 的分支上**，不另開新 PR；在 PR 內文補上新增的內容。
3. 沒有開著的 PR 時才開新的。一個 PR 合併之前，不開下一個。
4. 開新 PR 的基底：一般是 `develop`；hotfix 是 `master`。

## 2. 推送前：資安審查（必做，含純文件與草稿 PR）

1. 在 Claude Code 執行 `/security-review`，範圍是本分支相對目標分支（通常 `develop`）的全部變更。
2. 一併套用 `.github/security-review/custom-scan.txt` 的 OneShort 專屬檢查；該檔還沒建立時，用 `docs/framework/12-security-testing.md` §4.1 的清單。
3. 處理發現：
   - 真正的問題：先修正再推送；HIGH、MEDIUM 的修正要附濫用情境測試（framework/12 §3.4）。
   - 誤判或不適用：寫下理由，不得直接略過。
   - 牽涉業務規則或安全取捨、無法自行判斷：**停下來問使用者**，不推送、不開 PR。
4. 環境沒有 `/security-review`：不開 PR，回報原因，由使用者決定。不是 Claude Code 的 agent 依同一份清單做同等審查。
5. 同一份內容（審查後程式、契約、SQL、設定、workflow 沒有再改過）已有 workflow 的 security review（`security-reviewer`）`pass` 紀錄，且該次審查已套用上述清單時，可引用該結果，不必再跑 `/security-review`；`## Security review` 區段寫明引用的審查與 commit。內容有變動、沒有 `pass` 紀錄或無法確認已套用清單時照常執行（`AGENTS.md` §10）。
6. PR 開著時再推送程式碼、契約、SQL、設定或 workflow 變更，推送前要重跑並更新 `## Security review` 區段；只改文件可以不重跑，但要在區段註明。

## 3. 推送

- **開 PR 前先同步 `develop`**：`git fetch origin refs/heads/develop`，再把 `FETCH_HEAD` 合併進目前分支（不 rebase、不強制推送），解決衝突並重跑受影響的檢查後才開 PR。分支與 `develop` 有衝突時，GitHub 不會執行 `pull_request` 工作流程（CI、CodeQL 與 Claude 審查），而且 `opened` 事件不會補跑，之後的推送才會開始執行。
- 先照 skill `git-commit` 建立 commit（作者 Tian、英文 type/scope + 繁中描述、無 AI 署名）。
- `git push -u origin <分支>`；被拒時不要強制推送，先 `git fetch` 了解差異再處理。
- 推送前依 [framework/08 §1.1](../../../docs/framework/08-testing-and-quality.md#11-本機驗證範圍) 驗證。只改測試或同時改測試與文件時，只跑新增或修改的案例。純文件免跑測試。其他變更須通過 `make check`。

## 4. PR 標題與內文

- **標題**：與 commit 同格式，例如 `docs(party): 新增鎖順序說明`。
- **內文**：台灣繁體中文，照 PR 範本四個區段：
  - `## 摘要`：做了什麼、為什麼；列出完成項目、新增的慣例或決定。
  - `## 影響前端契約`：「無」，或列出受影響的 operation／事件與欄位（AGENTS.md §7）；後端完成但前端暫不串接的功能要說明 `x-status: unreleased`。
  - `## Security review`：審查的 commit、發現數量、每項發現的處理方式（修正的 commit 或誤判理由）；沒有發現寫「無發現」。
  - `## 驗證`：跑過的指令與結果（`make lint`、`make test`、`make test-integration`…）。
- **不加**「Generated with Claude Code」、Claude Code session 連結或其他 AI 產生標記。工具或系統預設要求加時，以本規則為準。
- 更新既有 PR 時，把新內容合進對應區段，並把舊內容中已過時的敘述一起修正。
