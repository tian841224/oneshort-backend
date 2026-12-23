# ADR-DRAFT-23　分開處理訪客註冊與訪客身分結束

- 狀態　草稿。session 改存 Redis，在交易提交後撤銷，過期排程改查 Redis 判斷訪客是否離線（[ADR-DRAFT-48](ADR-DRAFT-48-redis-sessions.md)）
- 日期　2026-12-14
- 範圍　identity、party、messaging、app

## 背景

訪客可以參加即時隊伍、申請入隊和聊天。註冊新會員時，玩家想沿用正在玩的角色。登入既有會員時，玩家只要原帳號的資料。訪客離開時還得讓隊伍繼續運作，並讓其他玩家在原訂期限內看到訊息和關團名單。直接刪除訪客帳號會透過外鍵一併刪除這些資料。

## 決策

1. 訪客註冊新會員沿用原地升級。登入既有會員、登出、開發用身分切換與排程過期共用 `endGuest`。identity 鎖定帳號、撤銷全部訪客 session、記下首次過期時間，透過 `GuestLifecycleHook.OnGuestExpired` 呼叫 party。整個用例只用一個交易。登入成功時以 `guest_ended` 提示一次，既有會員不接收訪客角色、申請、活動紀錄、通知或訊息。
2. 鎖定帳號後，party 透過 `party.guest_activity_v` 找出席位、待審申請、看房及密碼檢視資格所屬的隊伍。去重後按隊伍 ID 升序取得鎖，重讀名單，取消申請並釋放資格。隊長交接、無人接任關團與一般離隊共用隊伍原有的通知、名單、閒置與訂閱撤銷流程。若舊版已刪除訪客隊長的席位，在處理其他訪客離隊時，按同一規則補交接或關團。會員之間的合併檢查獨立保留。
3. 跨帳號登入按 ID 升序取得帳號的 `FOR NO KEY UPDATE` 鎖，讀取登入角色時用 `FOR SHARE`。登出與過期也使用較弱的帳號列鎖，讓正在更新隊伍的交易可以完成通知收件人的外鍵檢查。過期排程鎖住尚未撤銷的 session 後才重驗期限。這些操作都不需要在鎖住隊伍後再升級帳號鎖。
4. 過期排程也處理已標記過期且仍有資格的舊訪客。清除排程取得帳號的 `FOR UPDATE` 鎖，確認無殘留資格、參與過的隊伍都關閉超過 72 小時，並透過 `GuestPurgeHook.OnGuestPurging` 確認沒有未滿 24 小時的大廳或隊伍訊息，再刪除帳號。關團仍立即清除隊聊。

## 考慮過的方案

| 方案 | 資料保護與一致性 | 維護性 | 效能 |
|---|---|---|---|
| 在舊合併流程逐項跳過搬移，另寫登出與排程的處理 | 容易遺漏某一種資格。沿用立即刪除還會提早移除原訪客的發言與名單 | 登入、登出與排程需各自處理相同規則，仍要移除合併衝突與收養分支 | 需查會員的隊伍比對衝突，登入交易涵蓋更多隊伍 |
| 共用結束流程，延後清除帳號（採用） | 身分結束時立即釋放資格，保留原來的資料歸屬。通知外鍵檢查與帳號鎖相容 | 各模組只處理自己的資料。既有過期資料也走同一流程，不在 migration 內另寫隊長交接與事件 | 登入只處理訪客的隊伍。清除前多查一次訊息期限，沿用發言角色索引 |

在隔離的 PostgreSQL 16 內，以 1 萬個帳號、5 千隊、6 千筆成員、5 千筆申請、各 5 千筆看房與檢視授權資料比較查詢。`ListGuestParties` 改為從訪客角色出發以 `LATERAL` 查四種資格後，七次執行的中位數由 1.829 ms 降到 0.301 ms。另以 1 萬筆訊息確認 `HasRecentGuestMessages` 使用發言角色索引。這些數值只代表本機測試資料。

## 後果

- 前端改讀 `guest_ended`，移除 `guest_merge`。已登入會員的其他裝置和既有資料不變。
- 過期到清除之間仍需保存訪客帳號與角色。參與的隊伍持續開放時，清除時間也會延後。過去已完成的搬移無法由這次變更還原。
- 新的應用程式查詢依賴 `party.guest_activity_v`。先套用 migration，再部署新程式。回滾資料庫前先切回相容的程式版本。

## 驗證方式

- `TestGuestEnd_RegistrationKeepsPendingApplication`、`TestPartyGuestExpiry_DiscordRegistrationKeepsSeatAndVisit` 驗證原地升級。
- `TestPartyGuestConflict_MemberApplicationsSurviveGuestExit`、`TestPartyGuestConflict_LeaderHandsOffOrCloses`、`TestPartyGuestExpiry_EndsOnlyGuestApplicationsAndVisits` 驗證兩個身分分開、交接及其他玩家看房資格。
- `TestPartyHistory_LoginWhileSettingsCancelApplications`、`TestGuestEnd_ConcurrentLogins`、`TestPartyGuestConflict_RollbackKeepsGuestLeader` 驗證通知、並行與回滾。
- `TestEndGuest_RevokesAllGuestSessionsOnly`、`TestExpireInactiveGuests_CommitFailureIsRetriedNextRun` 驗證多筆登入只撤銷原訪客，提交失敗時下一輪重試。
- `TestPartyGuestExpiry_HiddenPartyMissingLeader` 驗證舊版遺漏交接時，手動隱藏的隊伍也能完成訪客離隊與交接。
- `TestGuestEnd_AlreadyExpiredWithPendingApplication`、`TestGuestEnd_LobbyMessageRetention`、`TestPartyChat_LoginKeepsOnlyMemberAccess` 驗證舊資料補處理、原發言者與隊聊資格。

## 相關文件

- [身分與訪客生命週期](../design/02-identity-and-session.md#5-訪客生命週期)、[C84–C86](../design/08-confirmed-decisions.md#1-已確認決策)、[交易與鎖](../framework/04-data-and-transactions.md#53-聚合根鎖)。
- 部分取代 [ADR-DRAFT-02](ADR-DRAFT-02-disposable-guest-accounts.md)、[ADR-DRAFT-19](ADR-DRAFT-19-account-party-exclusivity.md)、[ADR-DRAFT-20](ADR-DRAFT-20-party-chat-visibility.md)、[ADR-DRAFT-21](ADR-DRAFT-21-session-lock-and-party-notifications.md) 中訪客登入、交接、清除與鎖定方式。
