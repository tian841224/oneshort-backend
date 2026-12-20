---
description: Telegram webhook 如何限定管理員本人的私訊、驗證固定作者並保證每筆更新只執行一次
covers:
  - db/migrations/20261215165123_moderation_telegram_updates.sql
  - db/migrations/20261215165127_telegram_system_account.sql
  - db/queries/moderation/telegram.sql
  - internal/moderation/http_telegram.go
  - internal/moderation/telegram.go
  - internal/moderation/telegram_policy.go
  - internal/moderation/telegram_delivery.go
  - internal/moderation/telegram_reports.go
  - internal/moderation/telegram/
  - internal/identity/session.go
  - internal/platform/config/telegram.go
  - internal/platform/httpx/router.go
  - internal/platform/httpx/middleware.go
  - internal/app/telegram_integration_test.go
  - internal/app/telegram_delivery_integration_test.go
---

# ADR-DRAFT-30　Telegram 私訊的驗證、系統作者及更新去重

- 狀態　草稿
- 日期　2026-12-16
- 範圍　platform/httpx、identity、moderation、組裝根

## 背景

[C134–C139](../design/08-confirmed-decisions.md#1-已確認決策) 只允許指定管理員直接私訊機器人。回報包含完整聯絡方式，即使管理員本人在群組下指令，也不能把資料回覆到群組。Telegram 從伺服器投遞更新，沒有網站的登入、Origin 或冪等鍵。若更新編號比公告先提交，資料庫失敗後會遺失指令。若公告先提交，重送可能再刊登一次。

## 決策

### 限定路由與收件人

- 組裝根以 `httpx.MountWithCORS` 依實際掛載的方法、Gin 路由樣板和 `VerifyWebhook` 宣告決定 Origin 例外。只在 `POST /api/v3/webhooks/telegram` 使用。若有 Origin，仍須是唯一且符合白名單的來源。禁止與網站重放授權或 session 冪等選項並用。
- 驗證 [Telegram 設定的密鑰標頭](https://core.telegram.org/bots/api#setwebhook) 後，由 `BindWebhookJSON` 讀取一份可擴充的更新，允許外部新增欄位，不接受重複鍵。不是管理員本人私訊的更新直接回 200 忽略、不計入限流（Telegram 只從少數出口 IP 送出更新，陌生人洗訊息會耗盡同一份額度）；管理員私訊才以 IP 套用一般寫入限流。不讀取網站 cookie。錯誤回應不保留外部輸入。
- 僅接受 `message` 中指定本人直接送出的私訊，發件人及私訊 ID 都要等於設定的管理員 ID，且明確為真人。忽略編輯、機器人、轉傳、代發、其他收件目標和群組。回覆的收件 ID 只取自設定。
- 透過 [BotCommand](https://core.telegram.org/bots/api#botcommand) 登記的指令使用底線，解析端也辨識既有連字號別名。命令中指定的機器人名稱須相符。

### 同一交易內完成的工作

1. 以固定程式常數指定作者。`identity.LockSystemAdmin` 先取得 `identity.accounts` 的 `FOR UPDATE` 鎖，避免新增外鍵參照與資格檢查交錯。等鎖後使用另一個敘述讀取登入與角色關聯，由 identity 的 policy 確認角色、PIN、session、外部身分、合併狀態及管理資格。
2. 在 `moderation.telegram_updates` 寫入正整數主鍵 `update_id` 與收件時間。主鍵衝突時不執行、不回覆。系統管理資格已失效時只記編號，恢復權限後不能重送先前拒絕的指令。
3. 查詢或寫入共用網站管理的交易內操作。公告、跑馬燈使用 [ADR-DRAFT-26](ADR-DRAFT-26-moderation-content.md) 的集合鎖，回報更新只鎖單筆。公開內容改變時同時寫入 outbox。用法或查無資料的提示也受更新編號保護。資料庫錯誤回滾整筆交易，回 500 讓投遞端重試。

交易成功後才在背景送出 [純文字回覆](https://core.telegram.org/bots/api#sendmessage)。每個程序最多並行二十則，一則合計十秒。停機時等候已開始的回覆。失敗只記固定訊息，不記內文、外部錯誤或機器人 URL，不儲存待補送訊息。每日分批清除超過七天的編號，機器人停用時仍清理。

## 考慮過的方案

| 方案 | 安全性 | 維護性 | 效能 |
|---|---|---|---|
| 在 CORS 寫死路徑，模擬管理員登入以重用網站 API | 路徑與驗證條件可能不同步。模擬登入混淆網站授權，網站冪等鍵無法代表 Telegram 的更新 | 分散維護例外，容易產生巢狀交易 | 多出 session 與重放查詢 |
| 以路由宣告獨立驗證，重用交易內操作（採用） | 只有已驗證的本人私訊可以觸發管理操作，更新編號和結果一起提交 | 組裝根不需要知道模組的驗證細節。兩種入口共用文字、狀態與事件規則 | 系統帳號鎖序列化單一管理員的指令，外部傳送不佔用交易 |
| 另建持久化佇列，背景執行指令及重送回覆 | 需額外保存含聯絡方式的訊息，權限變動時必須再次確認能否傳送 | 要處理工作重試、保留與撤銷，違反不補送的決定 | 需額外寫入和輪詢 |

## 後果

- 固定作者由 migration 建立，ID 已被占用會直接回滾。系統作者無法登入，也不列入玩家統計。降版前先停用投遞並回退應用程式。作者仍被公告或跑馬燈參照，或帳號資料被修改時，資料庫會拒絕刪除作者。可以保留這兩份新增的 migration，不必為了回退服務清空內容。
- 更新編號以同一個機器人為範圍，每個資料庫對應一個管理機器人。七天後已清掉編號的更新不再保證去重。
- 更新已提交但背景傳送失敗，或服務在兩者之間中斷時，管理員可能沒有收到結果。可透過查詢確認狀態，重送同一更新不會再次執行。

## 驗證方式

- `internal/platform/httpx/webhook_test.go` 驗證方法與路徑範圍、來源、限流、session 隔離與 JSON 邊界。
- `internal/app/telegram_*_test.go` 在獨立 PostgreSQL 與 Redis 驗證本人私訊、完整指令、並行投遞、失敗重試、撤權、保留期限及公開事件。`internal/moderation/telegram/client_test.go` 用本機 HTTP 伺服器核對純文字、分段、逾時及傳送錯誤。
- `db/migrations/telegram_*_test.go` 和 `internal/identity/lock_system_admin_integration_test.go` 核對兩次升降版、作者參照、帳號占用及等鎖後重驗。

## 相關文件

[管理與統計](../design/06-supporting-modules.md#31-telegram-機器人)　[身分](../design/02-identity-and-session.md)　[HTTP 慣例](../framework/05-api-conventions.md)　[部署設定](../framework/09-operations.md)
