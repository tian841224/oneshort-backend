# ADR-DRAFT-11：合併前資安測試分層，決定性檢查必過、AI 檢查輔助

- 狀態：草稿（決策第 4 點的「CI 不呼叫 Claude API」已被 [ADR-DRAFT-17](ADR-DRAFT-17-ci-claude-pr-review.md) 部分取代）
- 日期：2026-12-02
- 範圍：CI、全系統測試（不改業務程式碼）

## 背景

使用者希望每個 PR 合併前都做紅隊式資安測試，並盡量自動化。可用的手段差異很大：靜態掃描與整合測試是決定性的；Claude Code security-review 與 AI agent 攻擊探測能找到規則寫不出來的問題，但每次結果可能不同；真人滲透測試涵蓋面最廣但無法每個 PR 做。

需要決定：哪些當合併必過關卡、哪些當輔助，以及「自動化紅隊」要怎麼落地。

## 決策

1. 資安驗證分五層（細節見 [framework/12](../framework/12-security-testing.md)）：L1 靜態與供應鏈、L2 濫用情境整合測試、L3 動態掃描、L4 AI 審查與 AI 攻擊探測、L5 真人滲透測試。
2. **只有決定性的檢查可以是 required status check**：L1 全部、L2 全部、L3 的 PR 輕量版（Schemathesis、ZAP 被動掃描、正式組態無開發端點）。
3. **自動化紅隊拆成兩半**：
   - 決定性的一半寫成 L2 濫用情境整合測試（IDOR、越權、未授權、重放、限流繞過、session 攻擊、即時房間授權），並以組裝根的 `APIRoutes()` 驅動存取矩陣與 IDOR 登記檢查，讓新路由沒有濫用測試時 CI 失敗（[ADR-DRAFT-13](ADR-DRAFT-13-code-first-contract-export.md)）。
   - 探索的一半由 AI agent 在本機對臨時環境做攻擊探測（手動執行；高風險 PR 與核心模組完成時），發現必須經決定性重放驗證，確認後轉成 L2 回歸測試。
4. Claude Code security-review 只在本機執行：開 PR 前與推送新變更前跑 `/security-review`，結果記在 PR 的 `## Security review` 區段（AGENTS.md §10）。2026-12-02 Tian 決定 CI 不呼叫 Claude API、repo 不設 `ANTHROPIC_API_KEY`；此限制已於 2026-12-09 被 [ADR-DRAFT-17](ADR-DRAFT-17-ci-claude-pr-review.md) 取代，CI 現在有 Claude PR 審查，但它不是必過檢查，也不取代本機 `/security-review`。
5. 主動掃描只對 CI 內的臨時環境執行、AI 探測只對本機臨時環境執行，不對 Demo 或正式環境執行。真人滲透測試在上線前、重大改版與每年進行，並涵蓋部署設定。

## 考慮過的方案

| 方案 | 結論 |
|---|---|
| A. 只用靜態掃描（gosec／CodeQL）＋相依掃描 | 拒絕：抓不到授權邏輯錯誤（IDOR、越權），而這是本系統（隊伍、公會、訪客、管理員多種角色）最主要的風險 |
| B. AI 審查與 AI 探測設為 CI 必過關卡 | 拒絕：結果不決定性，會造成無法重現的失敗、反覆重跑，也可能因為沒找到而產生錯誤的安心感 |
| C. 濫用情境全部手寫、不從契約檢查涵蓋 | 拒絕：新 operation 容易漏寫；契約已有 `x-access`，可以機械化產生存取矩陣並檢查 IDOR 登記 |
| D. 對 Demo 環境跑 DAST 與 AI 探測 | 拒絕：Render／Supabase 免費方案資源共用，主動掃描可能違反服務條款或讓 Demo 停擺；臨時環境可重建、可放心攻擊 |
| E. 本決策：決定性檢查必過＋AI 輔助並轉成測試＋定期真人測試 | 採納 |
| F. CI 跑 `anthropics/claude-code-security-review` | 拒絕（2026-12-02 Tian 決定）：不採用這個 action；之後 [ADR-DRAFT-17](ADR-DRAFT-17-ci-claude-pr-review.md) 改以自己的 `scripts/claudereview` 呼叫 Claude API 做一般審查 |

## 後果

**好處**
- 合併關卡穩定、可重現；授權類弱點有契約驅動的系統性涵蓋。
- AI 的價值（找到沒想到的組合攻擊）被保留，且每個確認的發現都會變成永久的回歸測試。
- 大部分 L1 項目是設定，PR #1 合併後即可啟用。

**代價**
- PR 的 CI 時間增加（動態掃描 job 目標 10 分鐘內，與既有 job 平行）。
- 每個非公開 operation 都要登記 IDOR 情境，開發時多一步。
- AI 審查依賴開發者在本機確實執行，CI 無法強制；以 PR 範本的 `## Security review` 區段與審查者檢查補足。

## 驗證方式

- branch protection 的 required checks 與 [framework/12 §8.2](../framework/12-security-testing.md#82-pr-必過清單branch-protection-的-required-status-checks) 一致。
- 刻意新增一個缺 `Access` 或缺 IDOR 登記的路由，CI 應失敗。
- 刻意放入一個測試用假機密，`gitleaks` 應失敗。

## 相關文件

- [framework/12 資安測試與合併前關卡](../framework/12-security-testing.md)
- [framework/07 安全](../framework/07-security.md)
- [framework/08 測試與品質關卡](../framework/08-testing-and-quality.md)
