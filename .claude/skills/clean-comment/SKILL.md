---
name: clean-comment
description: 在 OneShort Server repo commit 前清理本次變更的程式碼註解時使用：刪除過時、重複或被註解掉的程式碼，並把註解改成規範要求的語言（程式碼註解用英文）。
---

# clean-comment：commit 前清理註解

> **定義（2026-12-02 依 Tian 同意的推測訂定，可再調整）**：清掉過時、重複或被註解掉的程式碼，並把註解改成規範要求的語言。

規則來源：`docs/framework/13-conventions.md` §1（程式碼註解用英文）、`docs/framework/08-testing-and-quality.md` §5（`//nolint` 規則）、`docs/framework/04-data-and-transactions.md`（sqlc 查詢名稱註解）。

## 範圍

- 只處理**本次分支的變更**（`git diff --name-only develop...HEAD` 加上未提交的變更），不順手大改沒動到的檔案。
- **不碰產生碼**：`internal/apigen/`、`internal/eventgen/`、`internal/*/store/sqlcgen/`。要改就改來源再 `make generate`。

## 步驟

1. **刪除被註解掉的程式碼**：整段註解掉的舊實作、除錯輸出、暫時停用的測試，一律刪除（git 歷史會保留）。
2. **刪除過時註解**：和目前程式行為不符的說明、指向已不存在的函式／檔案／章節的註解、已完成的 `TODO`。
3. **刪除重複註解**：只是把程式碼換句話說的註解（例如 `// increment i`）、和函式名稱完全重複的說明。保留解釋「為什麼」的註解。
4. **語言**：程式碼註解、log 訊息改成英文。下列例外**不要改**：
   - `apperr` 的使用者訊息、OpenAPI 的 summary／description：台灣繁體中文。
   - `docs/`、ADR、progress log：繁體中文。
5. **保留必要的註解格式**：
   - 匯出識別字的 Go doc comment（以識別字名稱開頭）。
   - sqlc 查詢的 `-- name: <查詢名> :one|:many|:exec`。
   - 建置標籤 `//go:build integration`。
   - `//nolint:<linter> // <理由>`：只能針對單行、理由必填；沒有理由的補上或移除該 nolint 並修正問題。
   - 第三方 action 固定到 commit SHA 時標註版本的註解。
6. **剩下的 `TODO`／`FIXME`**：要有對應的 roadmap 項目或後續任務；沒有的話完成它、刪掉，或在回報中列出請使用者決定。
7. 改完跑 `make lint`（有程式碼時）確認格式與 lint 都通過，再照 skill `git-commit` 提交。
