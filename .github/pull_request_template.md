<!-- PR 標題比照 commit 格式：英文 type(scope) + 台灣繁體中文描述，例如 docs(party): 新增鎖順序說明。內文不加 Generated with Claude Code 或 session 連結（AGENTS.md §9） -->

## 摘要

<!-- 這個 PR 做了什麼、為什麼 -->

## 影響前端契約

<!-- 無；或列出受影響的 operation／事件與欄位（AGENTS.md §6） -->

## Security review

<!-- AGENTS.md §10：開 PR 前必須執行 /security-review 並處理完發現 -->

- 審查的 commit：
- 發現數量：
- 處理方式：<!-- 每項發現：修正的 commit，或判定誤判的理由；沒有發現寫「無發現」 -->

若後續有 `oneshort-autofix[bot]` 提交，該提交由 CI 檢查與 Claude 重審，結果見對應的 Actions 紀錄和 PR 留言。上方紀錄只適用於列出的人工送審提交。

## 驗證

<!-- 跑過的指令與結果，例如 make lint、make test、make test-integration -->
<!-- 共用流程升版、調整 .github/workflows/ai-pr.yml 設定或修改 .github/tests/ai-pr.mjs 時，須在此附上共用流程的完整提交 SHA、手動執行相容性測試的指令與結果。 -->
