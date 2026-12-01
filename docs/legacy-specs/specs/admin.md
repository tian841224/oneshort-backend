# Admin 模組規格書

更新：2026-10-04；現行管理員、公告、NoticeBar 與 Telegram 行為依 `internal/admin/`。

**路徑**：`internal/admin/`

完整 endpoint 清單見 [features.md](../features.md#6-admin)。

## 職責

- 管理員列出封禁清單、隊伍與公會資料
- 提供管理儀表板統計
- 管理系統公告
- 提供公開公告讀取端點
- 管理獨立 NoticeBar 跑馬燈內容

## 商業規則

- 一般帳號的管理員資格來源為 `actors.is_admin = true`（JWT claims 帶 `is_admin`）；所有 `/api/v2/admin/*` 路由都需 `AdminOnly` middleware。
- 封禁有效性依 `banned_until`：NULL 為永久、未来為有效、到期立即無效，登入與 merge 讀取時重新計算，不等待清理 worker。有既有到期紀錄時以條件 UPSERT 續封並配置新的 ban ID、時間、理由與管理員；尚有效 / 永久封禁不可被覆寫，回既有 409 `ADMIN_CONFLICT`。刪除舊 ban ID 不會刪到新一輪封禁。
- 封禁建立 / 刪除與 actor merge 採 actor-first 鎖順序；建立時鎖定並重驗 Discord link owner，僅對已識別的 identity race 做最多三次 transaction retry，避免封禁已被 merge 清空的舊 actor。重試耗盡回既有 conflict，不新增 API shape。
- `GET /api/v2/admin/parties` 列出系統所有隊伍，不過濾狀態（含 `HIDDEN` 等非公開狀態）。
- Webhook 只有 `TELEGRAM_ENABLED`、非空 secret 與可解析的 system-admin UUID 通過啟動檢查才註冊；allowed chat IDs 為接收後的授權檢查。`POST /api/v2/webhook/telegram` 使用 `X-Telegram-Bot-Api-Secret-Token` 與 `TELEGRAM_ALLOWED_CHAT_IDS` 雙重限制；允許群組可使用 `/announce`、`/clear`、`/delete`、`/notice`、`/notice-clear`、`/bugs`、`/bug`、`/bug-status`、`/bug-reply`、`/help`。
- 白名單群組送出以 `/` 開頭但不在指令表內的訊息，回覆 `❓ Unknown command. Try /help`；非指令的一般訊息、以及非白名單 chat 的任何訊息一律靜默忽略（僅回 200，不回覆）。
- Telegram 觸發的 announcement / notice 寫入一律使用 `TELEGRAM_SYSTEM_ADMIN_ID` 作為系統管理員 actor；`TELEGRAM_BOT_TOKEN` 未設定時仍處理 webhook 指令，但 outbound 回覆會使用 noop sender。
- Telegram webhook 在執行 side effect 前會以 `update_id` 寫入 Redis TTL 去重；同一 update 重送視為 no-op。Outbound 回覆會在 webhook ack 後非同步送出，避免慢速 Telegram API 造成重送。
- `GET /api/v2/admin/stats` 回傳 `{ data: { total_users, active_parties } }`；`total_users` 以 `actors` 計算，`active_parties` 僅計入 `RECRUITING` / `ACTIVE`。
- 公告支援多則同時有效，列表排序規則為 `priority DESC, created_at DESC`。
- `GET /api/v2/announcement` 僅回傳 `created_at DESC, id DESC` 最新的一則有效公告，供前端公告視窗使用。
- 公告 `content` 支援 Markdown，單則內容上限為 4000 字元；前後端只以 trim 判斷是否為空，實際寫入需保留原始空白與縮排。
- NoticeBar 內容使用獨立 `admin_notices` 資源，單則上限 240 字元；同樣以 trim 判斷是否為空，實際寫入保留原始空白，Navbar 跑馬燈不可 fallback 顯示 announcement `content`。
- NoticeBar 讀取（`GetActiveNotice`）同樣使用 `created_at DESC, id DESC LIMIT 1`；`UpsertNotice`（`PUT /api/v2/admin/notice`）會先停用所有既有 active notice，再新增一筆 active notice。
- Primary read stickiness 對公告與 NoticeBar 使用各自獨立的 resource key（`announcements` / `notices`），公告寫入不會讓 NoticeBar 讀取被黏到 primary（反之亦然）。
- `DELETE /api/v2/admin/parties/:id` 可強制關閉問題隊伍。
- Bug 回報來源：`POST /api/v2/bug-reports`（`internal/bugreport/`）註冊於 public group，不要求登入；欄位為 `title`、`description`、選填 `contact`，寫入 `bug_reports` 表。管理端透過 `/api/v2/admin/bug-reports/*`（AdminOnly）與下方 Telegram 指令查詢、更新狀態與回覆。
  - 提交時，原始 `title`、`description` 仍依既有 binding 檢查必填及 128／2000 字元上限（以原文字元數計，跳脫前），選填 `contact` 上限仍為 128；儲存欄位 `bug_reports.title`／`contact` 為 `VARCHAR(640)`（上限 × 5，migration 0052，見 [field-ranges.md](field-ranges.md)），若仍發生 DB `22001` 則回 `400 / BUGREPORT_INVALID_REQUEST`（不再是 `500`）。Usecase 沿用既有清洗，再要求 `title`、`description` 非空；任一為空即不呼叫建立，HTTP 回 `400 / BUGREPORT_INVALID_REQUEST`。這是清洗後必填值的契約釐清，不是歷史上已保證的 400；非空文字正規化、contact 的 nil／空字串差異及其他錯誤的 500 不變，見 [決策紀錄](../bug-report-required-text-review-2026-10-14.md)。
- `GET /api/v2/admin/guilds` 列出所有公會與成員數；`DELETE /api/v2/admin/guilds/:id` 強制解散公會（標記 `is_active = false`、移除成員並關閉該公會限定隊伍）。交易內先鎖公會列（與 guild 模組同模式），再依 id 升序鎖住該公會未關閉的限定隊伍後才更新，遵守全域鎖順序（見 [party.md](party.md#sql-交易鎖順序與死鎖處理)），並以 `WithTxRetry` 作為死鎖第二道防線；公會不存在或已停用時維持原本無錯誤的行為。

## 錯誤碼

| HTTP 狀態 | 場景 |
|----------|------|
| `400` | 請求格式錯誤 |
| `403` | 非管理員 |
| `404` | 目標資料不存在 |
| `409` | 重複封禁同一 Discord UID |

## Telegram Bot 指令

| 指令 | 說明 |
|------|------|
| `/announce <text>` | 新增一則公告，成功回覆完整公告 UUID |
| `/clear` | 清除所有公告 |
| `/delete <announcement-id>` | 刪除指定公告 |
| `/notice <text>` | 更新 NoticeBar 跑馬燈，最多 240 字 |
| `/notice-clear` | 清除 NoticeBar |
| `/bugs` | 列出最新 10 筆未完成 bug（open + in_progress），每筆顯示完整 UUID |
| `/bugs all` | 列出最新 10 筆所有狀態 bug，每筆顯示完整 UUID |
| `/bugs done` | 列出最新 10 筆 completed bug，每筆顯示完整 UUID |
| `/bug <id-prefix\|uuid>` | 顯示 bug 詳情；建議使用 `/bugs` 顯示的完整 UUID，prefix 至少 4 碼且必須唯一 |
| `/bug-status <id> <open\|in_progress\|completed>` | 更新 bug 狀態 |
| `/bug-reply <id> <text>` | 寫入開發者回覆，內容可多行 |
| `/help` | 回覆指令說明 |

回覆訊息透過 Telegram Bot API `sendMessage` 發送，使用 HTML parse mode；所有文字先做 HTML escape 並在接近 Telegram 4096 字限制前截斷。送入 sender 的訊息必須是純文字、由 sender 統一跳脫恰好一次：bug 回報的 `title`／`description`／`contact`／`developer_reply` 在 DB 中是 `SanitizeText` 的 HTML entity 形式（`A&B` 存成 `A&amp;B`），組裝 `/bugs`、`/bug` 訊息前須先經 `bugreport.BugReport.AsPlainText()` 還原一次（並在還原後才做截斷與 contact 遮罩），否則 Telegram 會顯示 `A&amp;B`。DB 儲存格式與 `SanitizeText` 不變。回覆中的 announcement / bug ID 會顯示完整 UUID，避免 UUIDv7 前綴碰撞讓後續指令無法定位。
