---
name: write-adr
description: 在 OneShort Server repo 要偏離既有模式、新增依賴或模組、新增一種基礎設施、改變鎖順序、推翻既有 ADR 時使用。判斷是否需要寫架構決策紀錄（ADR），以及怎麼比較方案、寫草稿、放在哪裡。
---

# write-adr：架構決策紀錄

規則來源：`AGENTS.md` §5、`docs/framework/13-conventions.md` §10、`docs/adr/README.md`。

## 1. 要不要寫

**要寫**（同時要比較至少兩個方案）：
- 偏離既有模式或參照索引（`docs/framework/14-reference-index.md`）的寫法
- 新增依賴（任何不在 `docs/framework/01-tech-stack.md` 的套件或服務）
- 新增模組
- 新增一種基礎設施（新元件或新的工作**類型**，不是多一個排程工作）
- 改變全域鎖順序
- 推翻既有 ADR

**不用寫**：照既有模式或參照索引實作；新增**一個**排程工作（登記到 framework/06 §4.3 即可）；小型慣例（直接寫進 framework/13）。

例外：生產緊急 hotfix 或使用者明確要求最小修補時可以先不寫，但要建立後續重構任務。

## 2. 開始前

1. 讀 `docs/adr/README.md` 草稿清單，找出相關 ADR 並遵守。
2. 要推翻既有 ADR：舊的狀態改為「已取代（by ADR-DRAFT-XX）」並連到新的，**不直接改寫舊 ADR 的決策內容**。
3. 牽涉業務規則、安全取捨或使用者偏好：先問使用者，不自行決定。

## 3. 比較方案

- 至少兩個方案，其中一個通常是「就地修補」、另一個是「重構邊界」；**不得**以「最小範圍修正」為預設。
- 依 **安全性 > 維護性 > 效能** 的順序比較；牽涉效能的取捨要附量測（例如要加快取）。

## 4. 寫草稿

- 位置：`docs/adr/ADR-DRAFT-<下一個兩位數編號>-<kebab-case 英文主題>.md`，並把它加進 `docs/adr/README.md` 的草稿清單。
- 正式編號由使用者放進父協調 repo `oneshort/docs/decisions/`，agent 不直接寫父 repo。
- 內容用台灣繁體中文，格式：

  ```markdown
  # ADR-DRAFT-XX：標題
  - 狀態：草稿
  - 日期：YYYY-MM-DD
  - 範圍：受影響的模組
  ## 背景
  ## 決策
  ## 考慮過的方案（含被拒理由）
  ## 後果（好處／代價）
  ## 驗證方式
  ## 相關文件
  ```

## 5. 收尾

- 決策影響到的 framework、design 文件、`AGENTS.md`、skill 一併更新（跑 skill `doc-sync`）。
- 在 PR 內文的 `## 摘要` 寫出新增或取代了哪份 ADR。
