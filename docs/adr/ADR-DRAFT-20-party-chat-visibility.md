# ADR-DRAFT-20　依連續在隊期間限制隊聊歷史與即時訊息

- 狀態　草稿。第 2 點的訪客角色接收規則與第 5 點的訪客資料搬移已由 [ADR-DRAFT-23](ADR-DRAFT-23-guest-lifecycle.md) 取代。第 4 點的離隊撤銷時機已由 [ADR-DRAFT-42](ADR-DRAFT-42-party-chat-continuity.md) 取代。第 1 點的 session 與目前角色改在交易前讀取，交易內只重驗帳號狀態與角色歸屬（[ADR-DRAFT-48](ADR-DRAFT-48-redis-sessions.md)）。
- 適用範圍　本文說明成員的隊聊起點。公開一般與快速隊伍的看房者另依 [C156 的成員與看房者起點銜接規則](../design/03-party.md#143-看房者隊聊c156)。
- 訪客登入與通知的原測試已隨舊行為移除，現行測試見 [ADR-DRAFT-23 驗證方式](ADR-DRAFT-23-guest-lifecycle.md#驗證方式)。
- 日期　2026-12-13
- 範圍　identity、party、messaging、platform/realtime

## 背景

同帳號的 A 先入隊，B 之後加入。只要其中一人仍在隊，帳號就能從 A 入隊後的第一則訊息開始讀。若兩人都離隊，下一次加入只能看到新一段期間的對話。發言還要確認目前選取的角色仍在隊。

不同實例的發言與入隊可能使用相同時間戳記，也可能在資料庫提交後才延遲發布。僅靠時間或訂閱當下是否在隊，無法區分這些訊息。

## 決策

1. 發言時由 identity 在同一交易以 `FOR NO KEY UPDATE` 鎖帳號，在取得鎖後才重驗 session 及目前角色。入隊交易檢查通知收件帳號的外鍵時，仍能取得 `KEY SHARE`，避免隊長等在隊資格、入隊者等隊長帳號的循環等待。party 取得角色共享鎖，再對該角色尚在隊的成員列取得 `FOR SHARE`，依 Policy 確認隊伍未關閉。發言只寫 messaging，資格鎖持有到交易結束。離隊與關團更新成員時會等待這筆交易。
2. 開新隊時沒有舊訊息。既有隊伍新增角色時先鎖隊伍，依 ID 升序鎖住仍在隊的真實成員（最多六列），等待進行中的發言提交。在 READ COMMITTED 的下一條 SQL 才讀取 `messaging.party_chat_activity_v` 可見的最新訊息 ID，存入 `party_members.chat_after_id`。若同帳號已有角色在隊，沿用在隊角色的起點。手動佔位不參與。收養訪客角色時，在登入交易鎖住所有受影響的隊伍後，將同帳號仍在同隊的角色起點統一為最早的編號。
3. 歷史在同一份唯讀快照中取得資格、起點和訊息。訂閱由 `RoomAuthorizer` 回傳 `RoomAccess{Allowed, AfterID}`。在正數起點之後，只接收可解析且大於起點的訊息編號。重複訂閱提高起點時更換訂閱版本，舊版佇列中的事件不能沿用新資格。其他房間維持零值，不限制事件編號。
4. 聊天仍在提交後直接發布。保留帳號最後一個角色離隊時的撤銷機制，資格與起點的來源都在 PostgreSQL。房間授權不代替每次發言的交易內檢查。
5. 轉移訪客組隊紀錄與聊天時，登入交易也需要等候曾加入過的隊伍。跨帳號登入先按 ID 升序對雙方帳號取得 `FOR NO KEY UPDATE`。處理完隊伍後，先將已持有的訪客帳號鎖升為 `FOR UPDATE`，再搬移通知及聊天並刪除訪客。這段期間會員仍可收到通知。

## 考慮過的方案

| 方案 | 正確性與維護成本 | 結論 |
|---|---|---|
| 以 `created_at` 與 `joined_at` 比較 | 同時刻先後無法分辨，跨實例也可能有時鐘差異。取等號會多讀，排除等號可能漏讀 | 不採用 |
| 所有聊天都鎖隊伍根，再取最新訊息 ID | 可和成員異動排出順序，但每次發言都要與隊伍設定寫入共用同一把鎖，改變原本不鎖隊伍列的約定 | 不採用 |
| 發言鎖定帳號時沿用 `FOR UPDATE` | 隊長發言和入隊通知可能互相等待。整合測試中，入隊通知等待收件帳號外鍵 500 毫秒後逾時 | 不採用 |
| 發言以 `FOR NO KEY UPDATE` 鎖定帳號，共享鎖定自己的成員列。入隊鎖在隊成員並沿用帳號起點 | 發言與離隊按同一成員列排序，入隊可辨別已提交的訊息。需維護入隊時的查詢、部分索引與訂閱起點 | 採用 |
| 跨帳號登入一開始就以 `FOR UPDATE` 鎖住雙方 | 關閉審核時，隊伍交易必須檢查兩方收件帳號的外鍵，登入同時等待隊伍。快速與 Discord 登入的並行測試都重現了取消通知逾時，房間設定回傳 500 | 不採用 |
| 全程只用 `FOR NO KEY UPDATE` 鎖雙方 | 搬移通知期間仍能寫給即將刪除的訪客，可能遺漏這筆通知 | 不採用 |
| 完成隊伍處理後，才加強原本持有的訪客帳號鎖 | 保持帳號、角色、隊伍的取得順序，通知可在隊伍釋放前寫入，轉移時也能排除遲來的寫入 | 採用 |

## 後果

- 同隊發言不會更新 `revision` 或 `last_activity_at`。閒置掃描仍要鎖住隊伍後重驗最新聊天時間。涉及關團的流程須先結束成員資格，再在同一交易清除聊天。
- 新增成員多一次鎖定查詢。用 5,000 支隊伍、50,000 則隊聊訊息執行 `EXPLAIN`，成員鎖使用 `party_members_party_id_idx`，最新訊息起點使用 `chat_messages_party_id_idx`，歷史讀取沿用 `chat_messages_channel_history_idx`。
- 升版須停止舊版寫入端，完成 migration 再啟用新版。舊版入隊流程無法記錄起點。降版保留成員與聊天資料，但會移除起點和離隊人數。再次升版時，在隊角色以該隊當下最新編號為起點，避免揭露無法確認歸屬期間的舊訊息。離隊人數的舊資料回推限制見隊伍設計。

## 驗證方式

- `TestPartyChat_ContinuousMembershipAndCurrentCharacter` 驗證切換角色、同隊多角色及離隊再加入。
- `TestPartyChatWaitForInFlightMessage`、`TestPartyChatRecheckAfterRemoval` 使用兩個交易驗證發言與成員異動的順序。
- `TestPartyChat_LeaderWaitingForAdmissionAllowsNotification` 驗證隊長即使正在等候入隊交易，通知仍能寫入。`TestPartyChat_AccountEndsWhileWaitingForLock` 核對等帳號鎖期間結束的帳號。
- `TestPartyChat_AdoptionKeepsContinuousMembership` 驗證合併後原角色先離隊的歷史和重新訂閱。
- `TestPartyHistory_LoginWhileSettingsCancelApplications` 驗證兩種登入與關閉審核同時進行時，兩位收件者的通知都能保留。`TestPartyHistory_NotificationTransferLocksOnlySource` 驗證搬移期間只有會員帳號能接受新通知。
- `TestPartyChatLateDeliveryAfterAdmission`、`TestGateway_ChatSubscriptionAfterID` 驗證跨實例遲送及舊訂閱的排隊事件。
- `db/migrations/party_chat_integration_test.go` 驗證升降版與約束。

## 相關文件

[隊伍設計](../design/03-party.md)、[聊天設計](../design/05-realtime-notification-chat.md)、[交易與鎖](../framework/04-data-and-transactions.md)、[事件與排程工作](../framework/06-events-and-jobs.md)、[C73 與 C74](../design/08-confirmed-decisions.md)
