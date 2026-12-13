---
description: Claude PR 審查的觸發條件、報告格式與追蹤編號
covers:
  - .github/workflows/ai-pr.yml
---

# ADR-DRAFT-17：CI 直接呼叫 Claude API 做 PR 一般審查

- 狀態：實作方式已由 [ADR-DRAFT-22](ADR-DRAFT-22-shared-ai-pr-workflow.md) 取代。以下保留原決策與當時的檔案路徑，現行流程以新紀錄為準。
- 日期：2026-12-09
- 範圍：CI；部分取代 [ADR-DRAFT-11](ADR-DRAFT-11-security-testing-pipeline.md) 決策第 4 點的「CI 不呼叫 Claude API、repo 不設 `ANTHROPIC_API_KEY`」

## 背景

希望 PR 自動取得 code review 意見。訂閱附贈的 API 額度可用於 Claude API 與 Agent SDK，不含 Claude Code。repo 是公開的。

## 決策

1. 在 PR 開啟、重新開啟與每次推送時執行（2026-12-10 Tian 決定，取代 2026-12-09 的「只在開啟時執行」）。`claude-pr-review.yml` 執行 `scripts/claudereview`，把 PR 差異與 `AGENTS.md` 送給 Claude API，每次審查貼成一則新留言；同一個 PR 有新的推送時取消進行中的審查，只審最新的 commit。
   - 第一次是 V1：Phase C，以全新視角審整份差異。
   - 之後是 V2+：先 Phase A 驗證上一版報告的發現是否成立、Phase B 追蹤是否已修，再做 Phase C 找新問題。
   - 擁有者送往 `develop` 的草稿 PR 轉為可審查時也重審。跨版本沿用同一問題的 `F` 加正整數編號，新問題接續編號。未解決的 Low、Suggestion 提供可公開的單行 `summary` 供開單使用，安全性問題只寫「需在本機確認」。
   - 嚴重等級為 Critical／High／Medium／Low／Suggestion，各列具體檢查項目；報告開頭是 YAML frontmatter（`review_version`、`reviewed_commit`、`verdict`、`counts`、`findings`），`verdict` 在沒有 open 的 Critical、High、Medium 時為 `pass`。
   - 上一版報告只取 `github-actions[bot]` 留下、第一行有 `<!-- claude-pr-review v=N commit=SHA -->` 標記的最後一則留言；其他人的留言一律不讀，標記不合法時視為沒有上一版。
2. 屬輔助意見，不是 GitHub 的必過檢查，也不取代本機 `/security-review`；但擁有者開的 PR 的審查 verdict 決定是否啟用 auto-merge（[ADR-DRAFT-18](ADR-DRAFT-18-ci-auto-fix-and-merge.md)）。
3. 模型沒有任何工具；只讀 `github-actions[bot]` 留下且帶合法版本標記的上一版審查報告，其他 PR 留言一律不讀。只審查擁有者、成員、協作者開的同 repo PR。
4. PR 審查採用 [Claude Sonnet 5.5 的單次輸出上限](https://platform.claude.com/docs/en/models/sonnet-5-5/overview) 128,000 tokens，移除專案另設的 16,000 tokens 限制。[Messages API](https://platform.claude.com/docs/en/api/messages/create) 要求指定 `max_tokens`，設為 0 只會預填快取。更換模型時須核對新上限並更新送出請求的測試。
   - 保留單次請求 15 分鐘逾時、4 MiB 回應大小限制與 GitHub 留言的篇幅限制。沒有取得文字時審查失敗。有文字但 API 回報截斷或報告本文超過 65,000 字元時，仍標記內容不完整，禁止自動合併。自動修正的輸出設定另見 [ADR-DRAFT-18](ADR-DRAFT-18-ci-auto-fix-and-merge.md)。

## 考慮過的方案

依安全性、維護性、效能比較：

| 方案 | 結論 |
|---|---|
| A. `anthropics/claude-code-action` | 拒絕：屬 Claude Code，無法使用附贈的 API 額度；模型在持有金鑰的 job 內執行指令，需要額外限制 |
| B. 官方 Go SDK | 拒絕：只需要一個請求，不為此新增依賴 |
| C. 標準函式庫呼叫 Messages API | 採納：模型只回傳文字，可用 `httptest` 測試 |

## 後果

**好處**
- 每個 PR 開啟與每次推送時自動取得意見，不需要本機操作。

**代價與殘餘風險**
- 沒有行內註解；模型只看得到差異。
- 每次推送都會呼叫一次 API。推送次數增加或實際輸出變長都可能增加花費，透過取消同一個 PR 進行中的審查與 Console 用量上限控制。上一版只讀 bot 報告，內容一律當作待審資料。
- 持有金鑰的步驟執行 PR 版本的程式與 `AGENTS.md`，workflow 檔本身也取自 PR。能推送分支的人因此能接觸金鑰、改變審查指示；限制方式是控管 repo 寫入權限，並在 Console 設定該金鑰的用量上限。

## 驗證方式

`scripts/claudereview` 的單元測試（假 API）；真實呼叫以 PR 上的執行結果確認。
