# ADR 草稿索引

這些是 `oneshort-backend` 的架構決策紀錄草稿，ADR 與索引皆由本 repo 管理。

## 落地方式

1. 依本 repo 目前最大編號，依序把下表草稿編為 `ADR-NNNN`。
2. 把檔名與內文的 `ADR-DRAFT-0X` 改為正式編號；狀態由「草稿」改為「已採納」。
3. 更新本 repo 的 ADR 清單。
4. 設計文件以相對連結指向本目錄的 ADR；正式編號由本 repo 的 ADR 清單管理。

## 草稿清單

| 草稿 | 標題 | 範圍 |
|---|---|---|
| [ADR-DRAFT-01](ADR-DRAFT-01-postgresql-single-source-of-truth.md) | 所有隊伍資料統一由 PostgreSQL 管理（Redis 可清空的部分由 ADR-DRAFT-48 取代） | party、guide、messaging |
| [ADR-DRAFT-02](ADR-DRAFT-02-disposable-guest-accounts.md) | 訪客改為拋棄式訪客帳號（訪客生命週期部分由 ADR-DRAFT-23 取代） | identity、party |
| [ADR-DRAFT-03](ADR-DRAFT-03-sliding-server-side-sessions.md) | 伺服器端不透明 session 與滑動到期（儲存位置、撤銷方式與主機快取由 ADR-DRAFT-48 取代） | identity、platform |
| [ADR-DRAFT-04](ADR-DRAFT-04-modular-monolith-single-binary.md) | 模組化單體、單一 binary、每模組一個 schema（決策第 2 點已被 ADR-DRAFT-14 取代） | 全系統 |
| [ADR-DRAFT-05](ADR-DRAFT-05-simplified-realtime-pipeline.md) | 簡化即時管線：outbox → Redis Pub/Sub，通知同步寫入（通知偏好規則由 ADR-DRAFT-36 取代） | platform、messaging |
| [ADR-DRAFT-06](ADR-DRAFT-06-contract-first-openapi.md) | OpenAPI 契約優先與 problem+json（已被 ADR-DRAFT-12／13 部分取代；保留 problem+json 與錯誤碼規則） | 全 API |
| [ADR-DRAFT-07](ADR-DRAFT-07-read-time-join-and-raw-text.md) | 不複製角色資料、純文字原樣儲存 | 全系統 |
| [ADR-DRAFT-08](ADR-DRAFT-08-deployment-environments.md) | Demo 與正式環境的部署平台 | 部署、設定 |
| [ADR-DRAFT-09](ADR-DRAFT-09-two-tier-testing.md) | 測試分兩層：介面層 fake 單元測試 + 真資料庫整合測試（已被 ADR-DRAFT-14 取代；保留兩層標籤與禁止驅動層 mock） | 全系統測試 |
| [ADR-DRAFT-10](ADR-DRAFT-10-observability-grafana-cloud.md) | 監控集中到 Grafana Cloud，告警送 Telegram（決策第 5 點的前端監控已移出本 ADR 範圍） | platform/observability、部署 |
| [ADR-DRAFT-11](ADR-DRAFT-11-security-testing-pipeline.md) | 合併前資安測試分層，決定性檢查必過、AI 檢查輔助 | CI、全系統測試 |
| [ADR-DRAFT-12](ADR-DRAFT-12-gin-handwritten-http.md) | HTTP 層改用 Gin 手寫路由與 handler，不用 oapi-codegen（第 6 點已被 ADR-DRAFT-13 取代；`httpapi` 套件限制已被 ADR-DRAFT-14 放寬） | 全 API、platform/httpx、即時事件型別 |
| [ADR-DRAFT-13](ADR-DRAFT-13-code-first-contract-export.md) | 改以 Go 程式碼為唯一來源，移除開發期 YAML 契約強一致性（第 4、5 點的做法由 ADR-DRAFT-35 延伸；第 2 點移除回應 schema 驗證的部分已被 ADR-DRAFT-35 取代） | 全 API、即時事件、測試、CI |
| [ADR-DRAFT-14](ADR-DRAFT-14-flat-go-modules.md) | 業務模組改為 Go 扁平套件結構、輕量讀寫分離與真資料庫用例測試 | 全系統 |
| [ADR-DRAFT-15](ADR-DRAFT-15-redis-pin-throttling.md) | PIN 錯誤節流改用 Redis（預扣重試由 ADR-DRAFT-43 取代） | identity、資安測試 |
| [ADR-DRAFT-16](ADR-DRAFT-16-global-chat-client-id.md) | 聊天去重鍵獨立於發送角色（通知偏好規則由 ADR-DRAFT-36 取代） | messaging、identity |
| [ADR-DRAFT-17](ADR-DRAFT-17-ci-claude-pr-review.md) | CI 直接呼叫 Claude API 做 PR 一般審查（部分取代 ADR-DRAFT-11，實作由 ADR-DRAFT-22 取代） | CI |
| [ADR-DRAFT-18](ADR-DRAFT-18-ci-auto-fix-and-merge.md) | CI 自動修正審查發現並自動合併（實作由 ADR-DRAFT-22 取代） | CI |
| [ADR-DRAFT-19](ADR-DRAFT-19-account-party-exclusivity.md) | 同帳號的角色只能在同一支即時隊伍佔位（訪客生命週期部分由 ADR-DRAFT-23 取代） | party、identity |
| [ADR-DRAFT-20](ADR-DRAFT-20-party-chat-visibility.md) | 依連續在隊期間限制隊聊歷史與即時訊息（訪客生命週期及離隊撤銷時機分別由 ADR-DRAFT-23、42 取代） | party、messaging、realtime |
| [ADR-DRAFT-21](ADR-DRAFT-21-session-lock-and-party-notifications.md) | 讓隊伍操作等鎖時仍能寫入收件帳號的通知（訪客生命週期部分由 ADR-DRAFT-23 取代，會員合併部分隨 C173 移除，交易內核對 session 由 ADR-DRAFT-48 取代） | identity、party、messaging |
| [ADR-DRAFT-22](ADR-DRAFT-22-shared-ai-pr-workflow.md) | 以固定版本的共用流程執行 AI PR 自動化 | CI |
| [ADR-DRAFT-23](ADR-DRAFT-23-guest-lifecycle.md) | 分開處理訪客註冊與訪客身分結束 | identity、party、messaging、app |
| [ADR-DRAFT-24](ADR-DRAFT-24-idempotent-replay-authorization.md) | 在重放配對回應前重驗目前職務 | platform/httpx、guild |
| [ADR-DRAFT-25](ADR-DRAFT-25-match-run-foreign-keys.md) | 以兩個複合外鍵約束公會、配對批次與隊伍的歸屬 | guild、party |
| [ADR-DRAFT-26](ADR-DRAFT-26-moderation-content.md) | 以交易鎖保護系統公告與跑馬燈的首次寫入（已由 ADR-DRAFT-47 取代） | moderation、identity、app |
| [ADR-DRAFT-27](ADR-DRAFT-27-strict-json-binding.md) | 公告與跑馬燈寫入採用完整請求的嚴格 JSON 驗證 | platform/httpx、moderation |
| [ADR-DRAFT-28](ADR-DRAFT-28-public-session-idempotency.md) | 依 IP 限流的公開回報可為登入者處理冪等鍵 | platform/httpx、moderation |
| [ADR-DRAFT-29](ADR-DRAFT-29-discord-ban-lock.md) | 在帳號鎖之前依 Discord 身分協調封禁與登入及綁定（新增與解除封禁部分由 ADR-DRAFT-47 取代） | identity、moderation |
| [ADR-DRAFT-30](ADR-DRAFT-30-telegram-webhook.md) | Telegram 私訊的驗證、系統作者及更新去重（已由 ADR-DRAFT-47 取代） | platform/httpx、identity、moderation |
| [ADR-DRAFT-31](ADR-DRAFT-31-daily-online-peak.md) | 即時在線峰值、活動日期與固定秒數排程 | stats、platform/scheduler、組裝根 |
| [ADR-DRAFT-32](ADR-DRAFT-32-member-merge-locks.md) | 會員合併等待公會與隊伍鎖時允許通知檢查帳號和角色外鍵（已由 [ADR-DRAFT-40](ADR-DRAFT-40-remove-account-merge.md) 取代） | identity、guild、party、messaging |
| [ADR-DRAFT-33](ADR-DRAFT-33-backend-telemetry.md) | 後端 OTLP 連線、追蹤與日誌的外送範圍 | platform/config、observability、httpx、db、組裝根 |
| [ADR-DRAFT-34](ADR-DRAFT-34-direct-rooms.md) | 私訊的帳號配對與離開鎖定 | identity、messaging |
| [ADR-DRAFT-35](ADR-DRAFT-35-contract-export.md) | 路由宣告請求與回應型別，以 reflect 匯出 OpenAPI 給前端（延伸 ADR-DRAFT-13 第 4、5 點，部分取代第 2 點） | platform/httpx、全 API、即時事件、錯誤碼、CI |
| [ADR-DRAFT-36](ADR-DRAFT-36-in-app-notifications.md) | 站內通知依事件收件資格送達（取代 ADR-DRAFT-05、16 的通知偏好規則） | messaging、identity |
| [ADR-DRAFT-37](ADR-DRAFT-37-image-proxy.md) | 已由 ADR-DRAFT-41 取代。角色頭像與公會圖示由後端代理讀取，新增 `golang.org/x/image` 與只連公開位址的圖片讀取元件 | identity、guild、platform |
| [ADR-DRAFT-39](ADR-DRAFT-39-history-retention-lock-order.md) | （不再適用）已關閉隊伍每日整隊刪除時，先刪公會配對對照再由 CASCADE 刪子表的鎖順序例外，及其與訪客清除的死鎖處理 | party、guild、identity |
| [ADR-DRAFT-40](ADR-DRAFT-40-remove-account-merge.md) | 移除帳號合併，保留歷史帳號的識別與過濾（取代 ADR-DRAFT-32） | identity、guild、party、messaging |
| [ADR-DRAFT-41](ADR-DRAFT-41-uploaded-icons.md) | 角色與公會改用內建或上傳圖示，移除外部圖片代理（取代 ADR-DRAFT-37） | identity、guild、platform |
| [ADR-DRAFT-42](ADR-DRAFT-42-party-chat-continuity.md) | 角色離隊後仍在房內時延續隊聊 | party、messaging、realtime |
| [ADR-DRAFT-43](ADR-DRAFT-43-pin-attempt-retries.md) | PIN 預扣與退額重試 | identity |
| [ADR-DRAFT-44](ADR-DRAFT-44-discord-upgrade-confirmation.md) | Discord 先辨認身分，再由原訪客確認角色並升級 | identity、HTTP 契約 |
| [ADR-DRAFT-45](ADR-DRAFT-45-player-code-lock.md) | 玩家代碼撞碼時避免資料庫記錄鍵值 | identity、資料庫鎖 |
| [ADR-DRAFT-46](ADR-DRAFT-46-account-name-login.md) | 註冊帳號放在帳號資料表，與遊戲角色分開 | identity、HTTP 契約、資料庫鎖 |
| [ADR-DRAFT-47](ADR-DRAFT-47-remove-admin.md) | 管理功能移到獨立後台，本服務只保留封禁檢查與公開內容（取代 ADR-DRAFT-26、30，封禁後登出的步驟由 ADR-DRAFT-48 取代） | identity、moderation、party、guild、platform/httpx |
| [ADR-DRAFT-48](ADR-DRAFT-48-redis-sessions.md) | 登入 session 只存 Redis，封禁後立刻登出（部分取代 ADR-DRAFT-01、03、47） | identity、platform、部署設定 |

## 新增 ADR 的時機

完整準則見 [framework/13 §10](../framework/13-conventions.md#10-什麼時候要比較方案寫-adr)。摘要：

- **要寫 ADR**：偏離既有模式、新增依賴、新增模組、新增一種基礎設施（例如 scheduler 新增「常駐工作」這種**類型**）、改變鎖順序、推翻既有 ADR。
- **不用寫 ADR**：照既有模式或參照索引實作；新增**一個**排程工作（只要登記到 framework/06 §4.3）；小型慣例（寫進 framework/13）。

推翻既有 ADR 時，舊的標記 Superseded 並連到新的，不直接改寫。

## 格式

```markdown
# ADR-NNNN：標題
- 狀態：草稿／已採納／已取代（by ADR-XXXX）
- 日期：YYYY-MM-DD
- 範圍：受影響的模組
## 背景
## 決策
## 考慮過的方案（含被拒理由）
## 後果（好處／代價）
## 驗證方式
## 相關文件
```
