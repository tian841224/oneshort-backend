---
name: finish-task
description: 在 OneShort Server repo 完成一個 roadmap 項目（或結束一個工作階段）時使用。依變更範圍驗證、對照 Definition of Done、勾選 roadmap、追加 progress log、補 framework/13 與 14，最後照固定格式回報。
---

# finish-task：收工

規則來源：`AGENTS.md` §2「收工」、`docs/framework/08-testing-and-quality.md` §7、`docs/progress/log.md` 開頭的格式、`docs/roadmap.md`「使用規則」。

## 步驟

1. **跑檢查**。同步文件後依 [framework/08 §1.1](../../../docs/framework/08-testing-and-quality.md#11-本機驗證範圍) 驗證。純文件免跑測試。只改測試或同時改測試與文件時，只跑新增或修改的案例。其他變更須通過 `make check`，SQL 或 sqlc 設定有變更時先跑 `make generate`；路由、請求／回應型別、即時事件或錯誤碼有變更時先跑 `make contract`。`check-generated` 在隔離空目錄產生並比較 sqlcgen，不需要先 commit 或暫存檔案。
2. **對照 Definition of Done**（framework/08 §7）逐項確認：
   - 行為符合 design 附錄的業務規則，或已列入 design/08 刻意變更
   - 領域規則單元測試 + 用例整合測試（成功、授權失敗、驗證失敗、並發）
   - 新表有約束、新列表查詢有索引並附 `EXPLAIN`
   - 即時事件與通知已在 `events.go` 對應，GUILD 資料不送公開房間
   - 相關文件已同步（跑 skill `doc-sync`）
   - 有方案取捨就有 ADR（見 skill `write-adr`）
   程式碼變更也對照 skill `oneshort-architecture` §4 的審查清單。
3. **勾 roadmap**：`docs/roadmap.md` 把完成的項目 `[ ]` 改 `[x]`；整個 Phase 的「完成標準」都做到時才算該階段完成。必要時更新檔頭的「目前狀態」。
4. **追加 progress log**：在 `docs/progress/log.md` **檔尾追加**一筆（不得修改既有紀錄）：

   ```markdown
   ## YYYY-MM-DD — <roadmap 項目編號與名稱>
   - 分支／PR：
   - 完成：
   - 未完成／已知限制：
   - 做了哪些小型決定（已寫進哪份文件）：
   - 下一步：
   ```

5. **補慣例與參照**：新的小型慣例寫進 `docs/framework/13-conventions.md`；新的參照範例登記進 `docs/framework/14-reference-index.md`（「待補」表中由本項目提供的列要移到上表）。
6. **commit 與 PR**：照 skill `git-commit`、`open-pr`。
7. **回報**給使用者，列出：
   - 完成了什麼
   - 測試結果（跑了哪些指令、結果）
   - 是否影響前端契約（影響時列 operation／事件與欄位）
   - 下一步（roadmap 下一個未完成項目，或需要使用者決定的事）
