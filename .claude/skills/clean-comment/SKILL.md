---
name: clean-comment
description: 在 OneShort Server repo commit 前清理本次變更的程式碼註解時使用：刪除過時、重複或被註解掉的程式碼，並把註解與 log 訊息改成規範要求的語言（台灣繁體中文）。
---

# clean-comment：commit 前清理註解

> **定義（2026-12-02 依 Tian 同意的推測訂定，可再調整）**：清掉過時、重複或被註解掉的程式碼，並把註解改成規範要求的語言。

規則來源：`docs/framework/13-conventions.md` §1（註解與 log 訊息用台灣繁體中文、每個檔案開頭要有用途說明）、`docs/framework/08-testing-and-quality.md` §5（`//nolint` 規則）、`docs/framework/04-data-and-transactions.md`（sqlc 查詢名稱註解）。

## 範圍

- 只處理**本次分支的變更**（`git diff --name-only develop...HEAD` 加上未提交的變更），不順手大改沒動到的檔案。
- **不碰產生碼**：`internal/*/sqlcgen/`、`internal/platform/*/sqlcgen/`。要改就改來源再 `make generate`。

## 步驟

1. **刪除被註解掉的程式碼**：整段註解掉的舊實作、除錯輸出、暫時停用的測試，一律刪除（git 歷史會保留）。
2. **刪除過時註解**：和目前程式行為不符的說明、指向已不存在的函式／檔案／章節的註解、已完成的 `TODO`。
2a. **刪除開發進度、文件引用與流程步驟用語**：roadmap 編號、Phase、「之後會加入」「目前尚未」、參考文件路徑／章節（如 `docs/framework/...`、`§2.4`、ADR／刻意變更編號）、以及 `// 1–3.`、`// 4.`、「八步驟」這類流程步驟編號與用語，一律刪除或改寫成只描述該段程式碼本身的功能與業務行為（`docs/framework/13-conventions.md` §1）。
3. **刪除重複註解**：只是把程式碼逐字換句話說的註解（例如 `// 把 i 加 1`）。保留解釋「做什麼、為什麼、何時用到」的白話說明，以及檔案開頭的用途說明。
4. **語言**：程式碼與設定檔的註解、log 訊息（slog 的 msg）與所有錯誤訊息（`apperr` 的 `Message`、`errors[].message`、`fmt.Errorf`、`errors.New`）皆使用台灣繁體中文。下列**維持英文**：
   - Go 識別字、log 的欄位名（`request_id`、`error` 等）。
5. **用途說明**：本次新增或大改的檔案，開頭要有白話的用途說明（做什麼、何時用到），寫法見 `docs/framework/13-conventions.md` §1。
6. **保留必要的註解格式**：
   - 匯出識別字的 Go doc comment（以識別字名稱開頭，後面接中文說明）。
   - sqlc 查詢的 `-- name: <查詢名> :one|:many|:exec`。
   - 建置標籤 `//go:build integration`。
   - `//nolint:<linter> // <理由>`：只能針對單行、理由必填；沒有理由的補上或移除該 nolint 並修正問題。
   - 第三方 action 固定到 commit SHA 時標註版本的註解。
7. **剩下的 `TODO`／`FIXME`**：要有對應的 roadmap 項目或後續任務；沒有的話完成它、刪掉，或在回報中列出請使用者決定。
8. 依 [framework/08 §1.1](../../../docs/framework/08-testing-and-quality.md#11-本機驗證範圍) 驗證，完整檢查包含 `make lint`。再照 skill `git-commit` 提交。
