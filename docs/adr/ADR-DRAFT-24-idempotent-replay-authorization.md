---
description: 冪等中介層如何在重放公會配對回應前檢查目前職務
covers:
  - internal/platform/httpx/idempotency.go
  - internal/platform/httpx/router.go
  - internal/guild/access.go
  - internal/guild/http_matching.go
  - internal/app/guild_match_replay_integration_test.go
---

# ADR-DRAFT-24　重放公會配對回應前重驗目前職務

- 狀態　草稿。交易內不再重驗 session，改為重驗帳號狀態（[ADR-DRAFT-48](ADR-DRAFT-48-redis-sessions.md)）
- 日期　2026-12-15
- 範圍　platform/httpx、guild

## 背景

幹部儲存草案時能看到角色名冊與未入選原因。冪等鍵依帳號識別，同帳號在保留期限內可能已經降職或離會。若中介層查到已完成的請求就直接送出舊回應，只在寫入交易中驗證的職務無法保護這次讀取。重新執行寫入也可能取代新草案或重複通知。

## 決策

`httpx.Route.AuthorizeReplay` 是選填的唯讀授權檢查。請求經過 session、存取等級與限流後，只有帳號、冪等鍵及請求雜湊相符，且有已完成的回應時才執行。查詢失敗或授權不通過，由既有錯誤處理流程回應，不送出舊資料或重放標頭，不變更原紀錄。

公會模組在 `PUT /boss-configs`、`POST /match-runs` 和 `POST /match-runs/{runId}/generation` 套用這項檢查。以登入帳號及路徑公會 ID 讀取目前職務，交由 `domain.RequireGuildOfficer` 判斷。首次寫入仍在同一交易重驗 session 與鎖定後的職務。只讀試算未提交寫入交易，不登記冪等鍵。個人偏好的 `PUT /me/preferences`、公告的 `POST /announcements` 與 `PATCH /announcements/{announcementId}` 回傳只有成員能讀的內容，重放前以 `domain.RequireGuildMember` 確認仍是有效成員，不要求幹部職務。

## 考慮過的方案

| 方案 | 資料保護 | 維護性 | 執行成本 |
|---|---|---|---|
| 只在配對 handler 再查職務 | 已完成的請求在進入 handler 前就回應，仍會洩漏舊名冊 | 分散檢查且無法保護重送 | 一般請求多查一次，重送仍未檢查 |
| 對這些路由停用重放 | 不能讀取舊名冊，但合法重試也無法取回成功結果。如果停用冪等處理，還可能重複寫入 | 用戶端得另查結果，偏離共用契約 | 需另發查詢 |
| 在重放前呼叫路由的唯讀授權檢查（採用） | 依現任職務決定是否顯示原回應，保留最多執行一次的保證 | 平台掌管重放時機，業務模組掌管職務規則 | 只有這些路由命中已完成的相同請求時，多查一次職務 |

## 後果

未宣告檢查的路由行為不變。新增受資源權限保護的回應時，實作者須確認重送是否也要讀取最新資格。冪等紀錄保留期、雜湊規則、處理中和請求不符的錯誤碼都不變。

## 驗證方式

`internal/platform/httpx/idempotency_test.go` 驗證授權與雜湊、完成狀態的判斷順序。`internal/app/guild_match_replay_integration_test.go` 經過完整 HTTP 路由與 PostgreSQL，比對合法重送的原回應、降職後的 403 和離會後的 404，並核對設定、批次版本、隊伍與通知筆數。

## 相關文件

- [API 慣例](../framework/05-api-conventions.md)
- [資源授權](../framework/07-security.md)
- [公會配對](../design/04-guild.md)
