# ADR-DRAFT-17：CI 直接呼叫 Claude API 做 PR 一般審查

- 狀態：草稿（Tian 於 2026-12-09 決定）
- 日期：2026-12-09
- 範圍：CI；部分取代 [ADR-DRAFT-11](ADR-DRAFT-11-security-testing-pipeline.md) 決策第 4 點的「CI 不呼叫 Claude API、repo 不設 `ANTHROPIC_API_KEY`」

## 背景

希望 PR 自動取得 code review 意見。訂閱附贈的 API 額度可用於 Claude API 與 Agent SDK，不含 Claude Code。repo 是公開的。

## 決策

1. 只在 PR 開啟時執行（2026-12-09 由「開啟與每次更新」調整：大型 PR 反覆重審花費高，意見多為建議性質）。`claude-pr-review.yml` 執行 `scripts/claudereview`，把 PR 差異與 `AGENTS.md` 送給 Claude API，回覆貼成一則留言。
2. 屬輔助意見，不是合併必過關卡，也不取代本機 `/security-review`。
3. 模型沒有任何工具、不讀 PR 留言。只審查擁有者、成員、協作者開的同 repo PR。

## 考慮過的方案

依安全性、維護性、效能比較：

| 方案 | 結論 |
|---|---|
| A. `anthropics/claude-code-action` | 拒絕：屬 Claude Code，無法使用附贈的 API 額度；模型在持有金鑰的 job 內執行指令，需要額外限制 |
| B. 官方 Go SDK | 拒絕：只需要一個請求，不為此新增依賴 |
| C. 標準函式庫呼叫 Messages API | 採納：模型只回傳文字，可用 `httptest` 測試 |

## 後果

**好處**
- 每個 PR 開啟時自動取得意見，不需要本機操作。

**代價與殘餘風險**
- 沒有行內註解；模型只看得到差異。
- 開啟後的推送不會重審。
- 持有金鑰的步驟執行 PR 版本的程式與 `AGENTS.md`，workflow 檔本身也取自 PR。能推送分支的人因此能接觸金鑰、改變審查指示；限制方式是控管 repo 寫入權限，並在 Console 設定該金鑰的用量上限。

## 驗證方式

`scripts/claudereview` 的單元測試（假 API）；真實呼叫以 PR 上的執行結果確認。
