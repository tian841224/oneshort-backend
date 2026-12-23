# ADR-DRAFT-21　讓隊伍操作等鎖時仍能寫入收件帳號的通知

- 狀態　草稿。訪客合併前升鎖及結束訪客身分時的帳號鎖規則已取代（by [ADR-DRAFT-23](ADR-DRAFT-23-guest-lifecycle.md)）。會員合併已隨 C173 移除。「取得帳號鎖後核對 session」已取代（by [ADR-DRAFT-48](ADR-DRAFT-48-redis-sessions.md)），session 改在交易前檢查，取得鎖後只核對帳號狀態與角色歸屬，鎖定方式不變。
- 日期　2026-12-14
- 範圍　identity、party、messaging

## 背景

閒置掃描已鎖定隊伍，準備寫入隊長的提醒。若此時隊長按下「確認仍在」或解散，該請求會先鎖帳號再等隊伍。以往帳號使用 `FOR UPDATE`，因此提醒外鍵需要的 `KEY SHARE` 也必須等待，兩個交易就互相等候。

## 決策

沿用 [ADR-DRAFT-20](ADR-DRAFT-20-party-chat-visibility.md) 發言與跨帳號登入的鎖定方式。跨模組的 `LockSession`、`LockSessionWithAccounts` 和經過它們的 `LockOwnedCharacter` 按帳號 ID 升序取得 `FOR NO KEY UPDATE`。取得帳號鎖後才讀時鐘、核對 session、確認帳號狀態，再按全域順序鎖角色與隊伍。提醒和關閉通知的外鍵可以同時檢查帳號是否存在。

這些入口只驗證身分，不刪除帳號或修改帳號主鍵。identity 內部原本需要 `FOR UPDATE` 的身分異動、訪客合併前升鎖與清除流程維持原狀。

## 考慮過的方案

| 方案 | 資料一致性與授權 | 維護性 | 執行成本 |
|---|---|---|---|
| 沿用原帳號鎖，交給交易重試 | 確認、通知與狀態各自仍在單一交易，互等時須回滾其中一方 | 每個寫入入口都可能遇到同樣等待 | 實測等候隊伍鎖時，通知寫入超過測試設定的 500 毫秒 |
| 掃描前列出收件帳號，先鎖帳號再鎖隊伍 | 需要重驗收件人，包括可能在關團時取消的申請 | 名單變動時須放棄本次掃描，還得處理其他隊伍操作之間的相同情形 | 每支候選隊伍額外讀取名單和帳號 |
| 共用 `FOR NO KEY UPDATE`（採用） | 與其他帳號寫入、角色切換和登入互斥，仍可檢查帳號外鍵 | 重用現有查詢及鎖後驗證，維持全域鎖順序 | 不增加查詢，兩個併發案例都能在隊長取得隊伍鎖前寫入通知 |

## 後果

通知收件帳號可以在隊伍交易完成前接受通知。通知已讀與刪除同樣使用這個驗證入口，仍按最新帳號與交易中讀取的資料執行。需要阻止其他交易新增外鍵參照的帳號刪除與清理必須繼續由 identity 另取完整寫入鎖。

## 驗證方式

- `TestPartyLifecycle_NotificationDuringAction` 以 PostgreSQL 確認隊長操作正在等待隊伍鎖，再由持鎖交易寫入提醒並提交。涵蓋確認和解散兩條路徑。
- `TestPartyVisibility_LivenessRejectsAccountEndedWhileWaiting` 與 `TestPartyClose_AccountEndsWhileWaitingForLock` 驗證等待帳號鎖期間帳號結束時，即使請求開始時有權限也不得變更隊伍。
- 既有跨角色搶位、訪客合併、通知異動和發言並行整合測試，驗證所需的互斥仍然成立。

## 相關文件

- [交易與鎖](../framework/04-data-and-transactions.md)
- [帳號與 session](../design/02-identity-and-session.md)
- [隊伍狀態與活動](../design/03-party.md)
