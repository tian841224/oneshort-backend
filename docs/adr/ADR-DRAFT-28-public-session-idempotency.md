---
description: 依 IP 限流的公開問題回報如何讓已登入者重送同一請求，同時保留匿名提交與現有登入行為
covers:
  - internal/platform/httpx/router.go
  - internal/platform/httpx/idempotency_test.go
  - internal/app/http.go
  - internal/app/http_routes_integration_test.go
  - internal/app/bug_reports_integration_test.go
  - internal/moderation/http_bug_report.go
  - internal/moderation/bug_report.go
  - internal/app/bug_reports_security_integration_test.go
---

# ADR-DRAFT-28　依 IP 限流的公開回報可為登入者處理冪等鍵

- 狀態　草稿，補充 [ADR-DRAFT-24](ADR-DRAFT-24-idempotent-replay-authorization.md)。管理端更新回報的部分已由 [ADR-DRAFT-47](ADR-DRAFT-47-remove-admin.md) 移除。session 改在交易前檢查（[ADR-DRAFT-48](ADR-DRAFT-48-redis-sessions.md)），已撤銷的 session 視為匿名提交，交易內仍重驗帳號狀態
- 日期　2026-12-15
- 範圍　platform/httpx、moderation

## 背景

匿名、訪客及會員共用問題回報的 IP 額度。公開且依 IP 限流的路由會先限流，再解析登入，原本都略過冪等處理。已登入者遇到斷線重送可能產生兩份回報。登入與建立訪客身分會產生新的 session，沿用原行為。

## 決策

依 C127，回報路由由 `BugReportRoutes()` 單獨提供，前端接入前只在整合測試使用。`HTTPHandlerWithTestRoutes` 位於整合測試檔，和正式組裝共用中介層與依賴。一般啟動只掛載 `APIRoutes()`，無環境變數或執行期開關可額外啟用回報路由。

在 `httpx.Route` 增加 `IdempotentWithSession`。只對依 IP 限流的公開寫入生效，預設關閉。目前僅 `POST /bug-reports` 啟用。限流、解析 session 及檢查路由權限後才進入共用冪等中介層，匿名直接交給用例。每次重送仍會耗用額度。

訪客和會員用帳號與鍵識別請求，請求本文只參與雜湊。用例在同一筆交易登記冪等鍵、鎖住帳號、驗證 session 並寫入回報。若登入失效，整筆回滾並回 401。重放時透過 `AuthorizeReplay` 核對當前 session。管理端更新重放另須核對管理員資格。提交和更新只回公開欄位，避免在重播紀錄另存聯絡方式或回報者欄位。

## 考慮過的方案（含被拒理由）

| 做法 | 安全性 | 維護性 | 效能 |
|---|---|---|---|
| 在回報用例另外判斷重送 | 需要自行確保帳號範圍、交易回滾與重放授權 | 重複管理請求雜湊、進行中錯誤與過期清除 | 要額外管理去重資料 |
| 全部公開寫入套用冪等處理 | 登入與訪客建立可能共用之前登入者的鍵，且重放不還原 cookie | 更改既有身分建立契約 | 額外讀取本文並查詢資料庫 |
| 由需要的公開路由選用（採用） | 保留 IP 限流與既有身分建立流程。已登入才在帳號範圍內防重送 | 沿用共用交易與重放機制，路由明確宣告 | 僅帶鍵且有 session 時需要雜湊和查詢 |

## 後果（好處／代價）

匿名仍可多次提交，受同一 IP 額度限制。重放保留原成功結果，取得目前的回報狀態須重讀列表。資料庫只新增回報表與索引，無須轉換舊資料。回退應用程式時可保留新表。執行降版會刪除回報，已收件時須先停寫並備份。

## 驗證方式

- 套用本機、Demo、正式三組環境設定，確認預設路由清單都不包含回報，五條路由皆回 404。整合測試明確掛載後，驗證寫入時拒絕缺少或未授權的 Origin。
- 訪客與會員同鍵同內容只寫一筆，改內容回 409。匿名忽略鍵。相同 IP 交錯提交及重送仍受限流，未選用的登入路由行為不變。
- 登入撤銷或管理員降權後，確認不能透過快取讀取、異動或重放。驗證資料與冪等鍵同時回滾，重試成功也不會把聯絡方式寫進儲存的回應。
- 在隔離資料庫重跑升降版、並行管理更新、最新 50 筆及偽造游標案例。

## 相關文件

- [回報業務規則](../design/06-supporting-modules.md#3-問題回報)
- [API 冪等慣例](../framework/05-api-conventions.md#8-冪等idempotency-key)
- [安全與限流](../framework/07-security.md)
