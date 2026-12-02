# 舊系統業務規格

本目錄記錄舊後端 `oneshort-backend` 的**業務規則**，作為新系統「功能相同」的基準。

## 原則

- **只記業務邏輯**：使用者看得到的規則、狀態、限制、權限、流程與通知對象。
- **不記程式邏輯**：舊系統的資料表與 Redis 結構、快取、鎖與交易、補償與修補流程、函式呼叫順序、訊息格式、舊 API 路徑與錯誤代碼都不在這裡。
- **新系統只需業務邏輯與這裡一致，不必沿用舊系統的程式設計。** 實作方式依 `docs/design/`、`docs/framework/` 與 ADR 決定。
- 新系統的業務行為與這裡不同時，必須已列在 [design/08 刻意變更清單](../design/08-intentional-changes-and-migration.md)；實作方式不同不需要列。
- 標記「⚠ 待確認」的條目，是難以判斷屬於業務規則還是舊實作副作用的內容；實作到相關功能前先問使用者。

## 檔案

| 檔案 | 內容 |
|---|---|
| [specs/party.md](specs/party.md) | 隊伍：種類、狀態、建立、席位、申請審核、活動排他、快速隊伍、訪客、整隊編輯、閒置關閉、列表、參與歷史 |
| [specs/guild.md](specs/guild.md) | 公會：成員與職務、加入方式、公會隊伍、偏好、Boss 配對、行事曆、公告與聊天 |
| [specs/auth.md](specs/auth.md) | 帳號與登入：快速登入、Discord、綁定與合併、登出、封禁 |
| [specs/user.md](specs/user.md) | 遊戲角色與職業 |
| [specs/notify.md](specs/notify.md) | 個人通知、聊天、即時更新的對象與權限、事件收件對象 |
| [specs/admin.md](specs/admin.md) | 管理員、系統公告、跑馬燈、問題回報、Telegram 指令 |
| [specs/guide.md](specs/guide.md) | BOSS／地圖攻略模板、隊伍攻略小工具狀態 |
| [specs/online-stats.md](specs/online-stats.md) | 在線人數與每日統計 |
| [specs/field-ranges.md](specs/field-ranges.md) | 跨模組的等級與文字長度範圍 |

## 來源

| 項目 | 值 |
|---|---|
| 來源 repo | `tian841224/oneshort-backend` |
| 來源 commit | `e474c97fc26fa265c42226d6e87ecb0e398b98c5`（master，2026-11-27） |
| 整理方式 | 從該 commit 的 `docs/specs/*.md`、`docs/party-lifecycle.md`、`docs/guild-workflows.md`、`docs/websocket-protocol.md`、`docs/event_contract.md`、`docs/data_flow.md`、`docs/features.md` 萃取業務規則；實作細節已刪除。需要查舊實作時到來源 commit 查閱 |

## 修改規則

- 發現舊系統業務規則漏記或寫錯時，可以補正，並在 PR 說明依據。
- 不得把新系統的設計寫進這裡；新設計寫在 `docs/design/`。
