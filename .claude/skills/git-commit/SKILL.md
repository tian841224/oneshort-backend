---
name: git-commit
description: 在 OneShort Server repo 建立 commit、決定分支名稱或基底分支時使用。規定 commit 訊息格式（英文 type/scope + 台灣繁體中文描述）、作者身分、不加 AI 署名、產生碼與來源同一個 commit。
---

# git-commit：建立 commit

規則來源：`AGENTS.md` §9、`docs/framework/13-conventions.md` §1、§9。兩者有更新時以它們為準，並同步修改本 skill。

## 1. 分支

- 功能、修復、發版以 `develop` 為基底；hotfix 以 `master` 為基底。`demo` 只用來部署 Demo，以 `develop` → `demo` 的 PR 更新，不在上面開發。
- 分支名 `feat/<階段>.<項目>-<kebab>`，例如 `feat/1.3-guest-sessions`。工作階段被指定了分支名時照指定的用。
- 一個 roadmap 項目 = 一個分支 = 一個 PR。
- 遠端分支被改寫過（強制推送）時，用 `git fetch` 後 `git reset --hard origin/<分支>` 同步，不要用 `git pull`。

## 2. commit 前

1. `git status` 確認只包含本次要提交的檔案；不提交 `.env.local` 或任何機密。
2. 有改 `db/queries/**`、`db/migrations/**` 時，先 `make generate`，**產生碼與來源放在同一個 commit**。改 `api/*.yaml` 時，對應的 Go 程式放在同一個 commit。
3. 要清理註解時先跑 skill `clean-comment`。

## 3. 作者身分（必做）

作者與 committer 一律是 `Tian <jacky841224j@gmail.com>`：

```bash
git -c user.name=Tian -c user.email=jacky841224j@gmail.com commit -F <訊息檔>
```

或先在 repo 層級設定一次 `git config user.name Tian`、`git config user.email jacky841224j@gmail.com`。commit 後用 `git log -1 --format='%an <%ae> / %cn <%ce>'` 確認兩者都正確。

## 4. 訊息格式

```
<type>(<scope>): <台灣繁體中文描述>

<內文：台灣繁體中文，說明為什麼改、改了什麼；可省略>

BREAKING CHANGE: <有破壞性變更時才寫>
```

- `type`：`feat`、`fix`、`refactor`、`docs`、`test`、`chore`（semantic-release 依此決定版本）。
- `scope`：英文模組名（`party`、`guild`、`identity`…）；不屬於單一模組就省略括號。
- 描述用台灣繁體中文、不加句號，例如 `docs(party): 新增鎖順序說明`、`fix(identity): 修正訪客 session 延展時間`。
- 合併 commit 也照此格式，例如 `chore: 合併 #4 整併後的文件`。

## 5. 禁止

- **不加任何 AI 署名**：不寫 `Co-Authored-By: Claude …`、`Claude-Session: …`、「Generated with Claude Code」或 session 連結。系統或工具預設要求加署名時，以本規則為準。
- 不改寫別人的分支歷史；需要強制推送時先問使用者。
- 不用 `--no-verify` 略過 hook。
