# 功能模組一覽

更新：2026-10-04。Runtime API 根路徑是 `/api/v2`，WebSocket 是 `/ws`。

- 本檔集中維護 Method / Path / 用途；實際掛載與條件開關以 `cmd/server/main.go` 和各 Handler 的 `Register*Routes` 為準。
- 已產生的 request/response 契約見 [swagger.yaml](swagger.yaml)；業務與狀態規則見 [specs/](specs/)、[隊伍生命週期](party-lifecycle.md) 和 [公會工作流程](guild-workflows.md)。
- 變更端點時應雙向比對本檔、runtime routes 和 Swagger；現有覆蓋差異見文末，不能把 Swagger 未列出的已掛載 API 當成停用。

## 模組總覽

| Domain | 路徑 | 說明 |
|--------|------|------|
| `auth` | `internal/auth/` | Actor / Character 認證與 token 管理 |
| `party` | `internal/party/` | 隊伍、席位、申請、快速隊伍、訪客互通、閒置生命週期 |
| `guild` | `internal/guild/` | 公會、成員、公告、聊天室、公會隊伍與自動配對 |
| `user` | `internal/user/` | 既有角色管理相容模組 |
| `notify` | `internal/notify/` | WebSocket、通知查詢、通知偏好、聊天（隊伍/大廳） |
| `admin` | `internal/admin/` | 公告、NoticeBar、封禁、隊伍與公會管理、Telegram Bot |
| `activity` | `internal/activity/` | 活動排他鎖、跨隊伍 pending 申請清理、最近活動查詢 |
| `stats` | `internal/stats/` | 在線人數、每日統計（[specs/online-stats.md](specs/online-stats.md)） |
| `guide` | `internal/guide/` | BOSS / 地圖攻略內容與隊伍 guide widget 狀態 |
| `bugreport` | `internal/bugreport/` | 問題回報 |
| `ocr` | `internal/ocr/` | 圖片驗證／presign；目前 scanner 未配置，解析明確回 503 |

## 1. auth

規格：[specs/auth.md](specs/auth.md)

| Method | Path | 說明 |
|--------|------|------|
| GET | `/api/v2/auth/config` | 取得 Discord OAuth 設定與 state |
| POST | `/api/v2/auth/quick-login` | Quick Login 建立 / 回訪 |
| POST | `/api/v2/auth/demo-login` | 已 seed 開發帳號登入；APP_ENV 僅允許 local/dev/test/e2e 等本機值，另須 GIN_MODE debug/test/空值；production/staging 拒絕 |
| GET | `/api/v2/auth/quick-login/check` | 檢查角色代碼狀態 |
| GET | `/api/v2/auth/discord/callback` | Discord OAuth callback |
| POST | `/api/v2/auth/logout` | 自行撤銷 token/session family 並清 cookies，不先 refresh |
| GET | `/api/v2/auth/me` | 取得當前 session（相容路徑） |
| GET | `/api/v2/actors/me` | 取得當前 session |
| POST | `/api/v2/auth/discord/link` | 綁定 Discord |
| POST | `/api/v2/auth/discord/link/merge` | 確認 Discord actor 合併 |
| DELETE | `/api/v2/auth/discord/link` | 解除 Discord 綁定 |
| PUT | `/api/v2/actors/me/pin` | 更新 quick-login PIN |
| PUT | `/api/v2/actors/me/current-character` | 更新目前角色資料 |
| POST | `/api/v2/dev/token` | 開發用 token 簽發（僅本機 APP_ENV 白名單與 `ENABLE_DEV_TOKEN_ENDPOINT=true` 時註冊；詳見 auth/dev_handler.go） |

## 2. party

規格：[specs/party.md](specs/party.md)

### 2.1 查詢與一般隊伍

| Method | Path | 說明 |
|--------|------|------|
| GET | `/api/v2/maps` | 取得地圖清單（公開） |
| GET | `/api/v2/raid-boss-options` | 取得 BOSS / GROUP 目標選項（公開） |
| GET | `/api/v2/parties` | 取得隊伍清單（公開可見）；RECRUITING／ACTIVE status 篩選在 Redis 與 SQL 一致忽略大小寫及前後空白，見 [狀態比對決策](party-list-status-review-2026-10-14.md) |
| POST | `/api/v2/parties` | 建立隊伍；滿員初始 ACTIVE、否則 RECRUITING，SQL 與 response/cache/event 一致，見 [建立狀態決策](party-create-status-review-2026-10-14.md) |
| GET | `/api/v2/parties/:id` | 取得隊伍詳情 |
| PATCH | `/api/v2/parties/:id` | 更新隊伍；部分時間窗口驗證與 active-only 截短規則見 party 規格 |
| PUT | `/api/v2/parties/:id` | 以完整快照覆蓋編輯隊伍；既有 slot 省略 `filled_by` 時保留身份（明確 false／null／UUID 保留各自原有語意）；一般即時隊伍的既有訪客快照隨合法跨格身份移動；SQL-backed 重複 retained slot ID 於寫入前以400拒絕；有效 SQL 最終 slot_order mapping 與既有角色跨格移動／交換不受 array 順序影響，真正離隊角色的本隊 active application／reservation 與 roster 同 transaction 清理 |
| DELETE | `/api/v2/parties/:id` | 解散隊伍 |
| POST | `/api/v2/parties/:id/reopen` | 重新顯示 HIDDEN 隊伍 |
| DELETE | `/api/v2/parties/:id/my-membership` | 離開自己的隊伍 |
| POST | `/api/v2/parties/:id/verify-password` | 驗證隊伍密碼 |
| POST | `/api/v2/parties/:id/liveness` | 現有成員確認仍在並重置閒置計時 |
| GET | `/api/v2/actors/me/party-history` | actor durable ledger 最近 30 天歷史；limit 預設 20／最大 100，支援 offset |
| GET | `/api/v2/activity/recent` | 最近 5 筆公開 DB 隊伍／公會建立摘要（optional auth）；不含 Redis runtime 全量 feed |

一般隊伍服務內寫入的版本化清單快取失效也涵蓋「空清單先被讀取、版本計數器尚未建立」的首次寫入；不改清單 DTO／filter／TTL／redaction 或既有 best-effort 行為。前端無須新增欄位或調整 payload，詳見 [初次快取失效決策](party-list-cache-bootstrap-review-2026-10-14.md)。

### 2.2 申請

| Method | Path | 說明 |
|--------|------|------|
| POST | `/api/v2/parties/:id/applications` | 申請加入 |
| GET | `/api/v2/parties/:id/applications` | 取得隊伍申請列表（隊長） |
| GET | `/api/v2/parties/:id/my-applications` | 取得我對此隊伍的申請 |
| GET | `/api/v2/applications/me` | 取得我的全部待審申請（含隊伍摘要） |
| PATCH | `/api/v2/parties/:id/applications/:appId` | 審核申請 |
| DELETE | `/api/v2/parties/:id/applications/:appId` | 取消申請 |

隊伍待審清單 GET（一般 actor、authenticated `/guest-applications` alias 及 genuine guest leader）在 Redis-authoritative list command 失敗時回既有 sanitized 500，不再偽裝成成功的 `[]`。成功空清單、PENDING filter／順序、best-effort character hydration、SQL authority 及獨立 quick 清單不變。本次影響前端錯誤語意，沒有 DTO 欄位變動；前端需保留 error/retry 狀態。詳見 [讀取錯誤決策](party-application-read-error-review-2026-10-14.md)。

我的待審申請 GET（`/applications/me`、`/parties/:id/my-applications`）在 SQL query、Redis SMEMBERS／所需 LRANGE 失敗時回既有 sanitized 500，不回 SQL-only 或部分成功；合法 `[]` 與成功資料格式不變。已登入 actor 的 `/guest-applications/me` DELETE 讀取失敗同樣先回既有 500、不取消申請。影響前端 error/retry 語意，無 DTO 欄位變更；詳見 [聚合讀取決策](applicant-aggregate-read-error-review-2026-10-14.md)。

SQL-backed acceptance 會在同一 transaction 以 `FOR SHARE` 重驗 applicant character 的 active/profile；PENDING 後已停用的角色回 `400 / PARTY_APPLICATION_VALIDATION_FAILED`，原申請及 admission state 保留。已登入 actor 的 `/guest-applications/:appId` alias 使用相同錯誤契約。角色停用政策、前端 DTO、事件 shape 與 genuine guest immediate admission 均不變；前端需顯示既有 validation error，而不能把此拒絕視為入隊成功。詳見 [standard eligibility 決策](standard-application-eligibility-review-2026-10-05.md)。

PUBLIC Redis-only standard immediate acceptance 也會重新驗證原 applicant C：primary `FOR SHARE` 先於 Redis party lease，重讀 identity/PENDING 後以 canonical profile 入隊，鎖跨 Redis publication 與同 tx 的 history/outbox commit。inactive 使用相同 400 validation，保留申請／roster／history／events 並清理失敗操作取得的活動 reservation；genuine guests、reject/cancel/reactivate、future multiple memberships 及 immediate exclusion 不變。SQL/Redis 仍非原子 commit，沒有 merge/original-actor identity 的新保證。詳見 [immediate eligibility 決策](immediate-application-eligibility-review-2026-10-05.md)。

一般 Redis-only PENDING application 在建立時就註冊角色 discovery refs，供後續角色名稱、代碼、職業、等級投影刷新隊長與申請人清單。申請/角色 HTTP 路徑、DTO、錯誤碼、guest 身分與 acceptance eligibility 契約不變；不以 reverse index 授予入隊資格。此修正的執行驗證尚未完成，見 [pending profile 決策](pending-application-profile-review-2026-10-06.md)。

同一 application list 因其他申請或 mutation 續租時，所有保留 rows 的 ID mapping / actor recovery refs 也一起續租，保留共享 key 較長或 persistent lifetime。正常 list replacement 拒絕已過期/被改寫的 caller snapshot；既有授權、duplicate、liveness 與 idle close 不變。lookup retention 修正及加速 deadline 測試仍未執行，不代表自然超過 24h 的 HTTP 驗證，見 [retention 決策](application-lookup-retention-review-2026-10-06.md)。

### 2.3 席位

文字長度契約（隊伍 `title` 64／`target_name` 64／`note` 500、席位 `note` 500、快速隊伍 `title` 64／`note` 500／暱稱 20）一律以**原文字元數**計，在 sanitize（entity 跳脫）之前檢查；儲存欄位已放寬為上限 × 5（migration 0052），所以合法輸入不會因跳脫膨脹在 DB 層失敗。超過上限回 `400`：top-level 欄位為 binding 的 `PARTY_INVALID_REQUEST`，建立／完整 PUT 的 `slots[].note`（binding 不 `dive` 巢狀欄位）與快速隊伍為 `PARTY_APPLICATION_VALIDATION_FAILED`。若 DB 仍回 `22001`（上限與 schema 不同步）亦改回 `400`（`text value is too long`），不再是 `500`。完整對照表見 [specs/field-ranges.md](specs/field-ranges.md)。以前「`slots[].note` 超過 64 字元（SQL-backed 隊伍）」會因欄位只有 `VARCHAR(64)` 而回 `500`，現在可存到 500 字元。


| Method | Path | 說明 |
|--------|------|------|
| POST | `/api/v2/parties/:id/slots` | 新增席位 |
| PATCH | `/api/v2/parties/:id/slots/:slotId` | 更新席位 |
| DELETE | `/api/v2/parties/:id/slots/:slotId` | 刪除席位 |
| POST | `/api/v2/parties/:id/slots/:slotId/kick` | 踢出席位成員 |

### 2.4 隊伍聊天（路由由 `internal/notify` 註冊）

| Method | Path | 說明 |
|--------|------|------|
| GET | `/api/v2/parties/:id/chat` | 聊天歷史（`limit` 預設 / 最大最近 100 筆，最久保留 24 小時） |
| POST | `/api/v2/parties/:id/chat` | 成員透過 HTTP 寫入聊天，回傳已存入有界 Redis history 的訊息並發布即時事件 |

### 2.5 快速隊伍（quick party）

| Method | Path | 說明 |
|--------|------|------|
| POST | `/api/v2/parties/quick` | 建立快速隊伍 |
| POST | `/api/v2/parties/:id/quick-enter` | 進入快速隊伍（登入者或訪客） |
| POST | `/api/v2/parties/:id/quick-join` | 加入快速隊伍 |
| POST | `/api/v2/parties/:id/quick-leave` | 離開快速隊伍 |
| GET | `/api/v2/parties/:id/quick-applications` | 取得快速隊伍申請列表 |
| PATCH | `/api/v2/parties/:id/quick-applications/:appId` | 審核快速隊伍申請 |
| DELETE | `/api/v2/parties/:id/quick-applications/me` | 取消自己的快速隊伍申請 |
| PATCH | `/api/v2/parties/:id/quick-settings` | 更新快速隊伍設定；時間窗口同一般隊伍，無效明確招募時間回 400 |
| PUT | `/api/v2/parties/:id/quick-settings` | 以完整快照覆蓋快速隊伍設定 |
| POST | `/api/v2/parties/:id/quick-slots/:slotId/kick` | 踢出快速隊伍席位成員 |
| POST | `/api/v2/parties/:id/quick-close` | 關閉快速隊伍 |
| POST | `/api/v2/parties/:id/quick-liveness` | HOST 確認快速隊伍仍在 |

### 2.6 訪客互通（未登入，ADR-0015；規則見 [specs/party.md](specs/party.md) 「訪客互通」）

| Method | Path | 說明 |
|--------|------|------|
| POST | `/api/v2/parties/guest` | 訪客建立一般即時公開隊伍 |
| POST | `/api/v2/parties/:id/guest-applications` | 訪客申請加入 |
| GET | `/api/v2/parties/:id/guest-applications` | 訪客隊長取得申請列表 |
| PATCH | `/api/v2/parties/:id/guest-applications/:appId` | 訪客隊長審核申請 |
| DELETE | `/api/v2/parties/:id/guest-applications/me` | 訪客取消自己的申請 |
| POST | `/api/v2/parties/:id/guest-slots/:slotId/kick` | 訪客隊長踢出席位成員 |
| DELETE | `/api/v2/parties/:id/guest-membership` | 訪客離開隊伍 |
| POST | `/api/v2/parties/:id/guest-close` | 訪客隊長關團 |
| POST | `/api/v2/parties/:id/guest-liveness` | 訪客隊長確認仍在 |
| PATCH | `/api/v2/parties/:id/guest-settings` | 訪客隊長更新隊伍設定；部分時間窗口同一般隊伍 |
| PUT | `/api/v2/parties/:id/guest-settings` | 訪客隊長以完整快照覆蓋設定；一般即時隊伍保留既有訪客跨格移動的身份／顯示快照 |
| POST | `/api/v2/parties/guest-claim` | 登入後認領訪客名下的隊伍與申請（需登入態） |

### 2.7 封鎖清單（**路由停用中**）

`GET/POST /api/v2/blocklist`、`DELETE /api/v2/blocklist/:blocked_character_id` 的路由註冊已註解停用（前端無消費者；handler / usecase / repository 邏輯保留，等待前端串接後重新啟用，見 `internal/party/handler.go`）。目前 Swagger 亦未列出這些停用路由。Ready-check 原始碼／測試同樣保留，但 server 未呼叫其路由註冊。

公會限定隊伍的建立路由 `POST /api/v2/guilds/:id/parties` 由本模組（`internal/party`）註冊在 `guild` 模組的 `/guilds` router group 下，列於「3. guild」章節。

## 3. guild

規格：[specs/guild.md](specs/guild.md)

| Method | Path | 說明 |
|--------|------|------|
| GET | `/api/v2/guilds` | 公會列表（公開） |
| GET | `/api/v2/guilds/:id` | 公會詳情（公開） |
| POST | `/api/v2/guilds` | 建立公會；transaction commit 後從 primary 讀取完整回應 |
| GET | `/api/v2/guilds/me` | 我加入的所有公會（`guilds` 陣列；`guild` / `membership` 保留指向最新加入公會以相容舊客戶端） |
| PUT | `/api/v2/guilds/:id` | 編輯公會設定；nullable 欄位區分 omitted/null/value，成功回應由 primary readback 保留完整 enrichment |
| PATCH | `/api/v2/guilds/:id` | 同一 presence-aware 公會設定更新入口與 primary readback |
| DELETE | `/api/v2/guilds/:id` | 解散公會 |
| POST | `/api/v2/guilds/:id/join` | 加入公會（OPEN / PASSWORD / APPROVAL 模式） |
| DELETE | `/api/v2/guilds/:id/me` | 離開公會 |
| GET | `/api/v2/guilds/:id/members` | 成員列表 |
| PATCH | `/api/v2/guilds/:id/members/:uid/role` | 變更成員角色 |
| DELETE | `/api/v2/guilds/:id/members/:uid` | 踢除成員 |
| POST | `/api/v2/guilds/:id/transfer` | 轉讓會長 |
| GET | `/api/v2/guilds/:id/join-requests` | 加入申請列表（幹部） |
| PATCH | `/api/v2/guilds/:id/join-requests/:rid` | 審核加入申請 |
| GET | `/api/v2/guilds/:id/parties` | 公會隊伍列表（含 slots 與 leader 摘要） |
| POST | `/api/v2/guilds/:id/parties` | 建立公會限定隊伍（由 `internal/party` 註冊） |
| GET | `/api/v2/guilds/:id/me/calendar` | 公會行事曆（我的角色已指派 BOSS 隊伍；從今天台灣時間 00:00 起，至少涵蓋未來 7 天，並延伸至即將到來的配對週期結束） |
| GET | `/api/v2/guilds/:id/chat` | 公會聊天歷史 |
| POST | `/api/v2/guilds/:id/chat` | 發送公會聊天 |
| GET | `/api/v2/guilds/:id/announcements` | 公告列表 |
| POST | `/api/v2/guilds/:id/announcements` | 建立公告；trim 後標題為空或 sanitize 後本文無文字回 400 / `GUILD_INVALID_ANNOUNCEMENT_CONTENT` |
| PUT | `/api/v2/guilds/:id/announcements/:aid` | 編輯公告；trim 後標題為空或 sanitize 後本文無文字回 400 / `GUILD_INVALID_ANNOUNCEMENT_CONTENT` |
| DELETE | `/api/v2/guilds/:id/announcements/:aid` | 刪除公告 |
| PATCH | `/api/v2/guilds/:id/announcements/:aid/pin` | 置頂 / 取消置頂公告 |
| GET | `/api/v2/guilds/:id/me/preferences` | 我的角色 BOSS／時段偏好、週參與確認與 server cycle_start/cycle_end |
| PUT | `/api/v2/guilds/:id/me/preferences` | 更新角色偏好與週參與確認；omitted confirmation 保留、false 取消 |
| GET | `/api/v2/guilds/:id/me/match-history` | 我的配對歷史 |
| GET | `/api/v2/guilds/:id/match/member-settings` | 依 `boss_id` 查看已選該 BOSS 的成員設定（幹部） |
| POST | `/api/v2/guilds/:id/match` | 執行自動 / 手動配對（`dry_run` 支援試算） |
| GET | `/api/v2/guilds/:id/boss-configs` | 讀取公會 BOSS 預設設定（幹部） |
| PUT | `/api/v2/guilds/:id/boss-configs` | 更新公會 BOSS 預設設定（幹部） |
| GET | `/api/v2/guilds/:id/match-runs/current-draft` | 目前週期配對草案 |
| POST | `/api/v2/guilds/:id/match-runs/:runId/generate` | 確認草案並生成公會隊伍 |

公告 create/update 的 normalized-required-text 400 與新 code 是驗證分類釐清，不是歷史上已保證的回應；固定訊息為 `title and body are required`。原始 binding 錯誤、成功 DTO、正規化順序、權限與其他內部錯誤的 500 不變。詳見 [分類決策與驗證](guild-announcement-required-text-review-2026-10-15.md)。

即時事件房間（`guild:{id}`、`guild:{id}:officers`、actor 個人房廣播與訂閱撤銷）見 [specs/guild.md](specs/guild.md) 「即時事件與房間」；各事件 rooms / durability 見 [event_contract.md](event_contract.md)。

## 4. user

規格：[specs/user.md](specs/user.md)（`job_class` 數字 ID 型別與 `is_active` 軟刪除規則亦見該檔）

| Method | Path | 說明 |
|--------|------|------|
| POST | `/api/v2/characters` | 建立角色 |
| GET | `/api/v2/characters` | 取得我的角色（不過濾 `is_active`） |
| PATCH | `/api/v2/characters/:id` | 更新角色（400 `invalid_job_class`；404 `character_not_found` 含「不存在」與「不屬於呼叫者」；409 `character_code_taken` / `character_is_primary`） |
| DELETE | `/api/v2/characters/:id` | 刪除角色（軟刪除；404 `character_not_found` 含「不存在」與「不屬於呼叫者」；409 `character_is_primary`） |
| GET | `/api/v2/job-classes` | 取得職業 `{ id, name }` 清單（公開） |

## 5. notify

規格：[specs/notify.md](specs/notify.md)；WS 訊息格式見 [websocket-protocol.md](websocket-protocol.md)

| Method | Path | 說明 |
|--------|------|------|
| GET | `/ws` | WebSocket 連線入口 |
| GET | `/api/v2/notifications` | 通知清單 |
| GET | `/api/v2/notifications/unread-count` | 未讀通知數量 |
| PATCH | `/api/v2/notifications/:id/read` | 標記通知已讀 |
| PATCH | `/api/v2/notifications/read-all` | 全部標記已讀 |
| DELETE | `/api/v2/notifications/:id` | 刪除通知 |
| DELETE | `/api/v2/notifications/read-all` | 刪除所有已讀 |
| GET | `/api/v2/actors/me/notification-preferences` | 取得通知偏好（未設定回預設值） |
| PUT | `/api/v2/actors/me/notification-preferences` | 更新通知偏好（UPSERT） |
| GET | `/api/v2/lobby/chat` | 大廳聊天歷史（公開，訪客可讀） |
| POST | `/api/v2/lobby/chat` | 發送大廳聊天（訪客暱稱/職業/等級規則見 [specs/notify.md](specs/notify.md)） |

## 6. admin

規格：[specs/admin.md](specs/admin.md)（公告 / NoticeBar 內容規則、Telegram Bot 指令表與安全機制皆在該檔）

| Method | Path | 說明 |
|--------|------|------|
| GET | `/api/v2/announcement` | 最新一則 active 公告（公開） |
| GET | `/api/v2/announcements` | active 公告列表（公開，`priority DESC, created_at DESC`） |
| GET | `/api/v2/notice` | NoticeBar 跑馬燈內容（公開） |
| GET | `/api/v2/admin/stats` | 管理儀表板統計 |
| GET | `/api/v2/admin/banlist` | 封禁清單 |
| POST | `/api/v2/admin/banlist` | 新增封禁 |
| DELETE | `/api/v2/admin/banlist/:id` | 移除封禁 |
| GET | `/api/v2/admin/parties` | 隊伍管理清單（不過濾狀態） |
| DELETE | `/api/v2/admin/parties/:id` | 強制關閉隊伍 |
| GET | `/api/v2/admin/guilds` | 公會管理清單 |
| DELETE | `/api/v2/admin/guilds/:id` | 強制解散公會 |
| GET | `/api/v2/admin/announcements` | 管理公告列表 |
| GET | `/api/v2/admin/announcement` | 管理主要公告 |
| POST | `/api/v2/admin/announcement` | 新增公告 |
| PUT | `/api/v2/admin/announcement` | 覆寫主要公告 |
| DELETE | `/api/v2/admin/announcement/:id` | 刪除指定公告 |
| DELETE | `/api/v2/admin/announcement` | 清除所有公告 |
| GET | `/api/v2/admin/notice` | 管理 NoticeBar 內容 |
| PUT | `/api/v2/admin/notice` | 覆寫 NoticeBar 內容 |
| DELETE | `/api/v2/admin/notice` | 清除 NoticeBar 內容 |
| POST | `/api/v2/webhook/telegram` | Telegram Bot webhook（指令表見 [specs/admin.md](specs/admin.md)） |

## 7. ocr

真實 OCR scanner 尚未接上；目前 `DummyScanner` 明確回 `503 OCR_SCANNER_UNAVAILABLE`，不回假辨識結果。解析／presign 路由仍掛載；presign 另外需要有效 storage 設定。現況見 [data_flow.md](data_flow.md)，歷史見 [history.md](history.md)。

| Method | Path | 說明 |
|--------|------|------|
| POST | `/api/v2/ocr/parse-screenshot` | OCR 解析截圖 |
| POST | `/api/v2/ocr/presign` | 取得 OCR 圖片上傳預簽 URL |

## 8. stats

規格：[specs/online-stats.md](specs/online-stats.md)

| Method | Path | 說明 |
|--------|------|------|
| GET | `/api/v2/stats/online` | 目前在線人數（公開） |
| GET | `/api/v2/stats/summary` | 公開統計摘要（`total_users`） |

## 9. guide

Guide 模板、reserved IDs 與 optimistic revision 見 [data_flow.md](data_flow.md#6-guide-和共享-widget-state)；歷史設計決策集中於父協調 repo ADR。下列使用者 guide 路由皆為 protected，party guide 另需當前 membership，admin routes 需 AdminOnly。

| Method | Path | 說明 |
|--------|------|------|
| GET | `/api/v2/raid-boss-options/:id/guide` | 取得 BOSS 攻略 |
| GET | `/api/v2/maps/:id/guide` | 取得地圖攻略 |
| GET | `/api/v2/parties/:id/guide` | 取得隊伍攻略與 guide widget 狀態 |
| POST | `/api/v2/parties/:id/guide/state` | 更新隊伍 guide widget 狀態 |
| GET | `/api/v2/admin/guides` | 管理端攻略目標列表 |
| GET | `/api/v2/admin/guides/by-boss/:bossOptionId` | 管理端讀取 BOSS 攻略 |
| GET | `/api/v2/admin/guides/by-map/:mapId` | 管理端讀取地圖攻略 |
| PUT | `/api/v2/admin/guides/by-boss/:bossOptionId` | 管理端覆寫 BOSS 攻略 |
| PUT | `/api/v2/admin/guides/by-map/:mapId` | 管理端覆寫地圖攻略 |
| DELETE | `/api/v2/admin/guides/:guideId` | 管理端刪除攻略 |

## 10. bugreport

商業規則見 [specs/admin.md](specs/admin.md) 「Bug 回報來源」段。

`POST /api/v2/bug-reports` 的必填 `title`、`description` 經既有文字清洗後仍須非空，否則在建立前回 `400 / BUGREPORT_INVALID_REQUEST`。這是清洗後必填值的契約釐清；原始欄位長度限制（以原文字元數計，跳脫前）、選填 `contact`、成功回應與其他錯誤的 `500` 行為不變；唯一例外是 DB `22001`（值超過欄位）改回 `400 / BUGREPORT_INVALID_REQUEST`，且 `bug_reports.title`／`contact` 欄位已放寬為上限 × 5（migration 0052），合法輸入不會觸發。前端既有本地錯誤提示與草稿保留路徑可消費此回應，無 UI 變更；詳見 [必填文字決策](bug-report-required-text-review-2026-10-14.md)。

| Method | Path | 說明 |
|--------|------|------|
| POST | `/api/v2/bug-reports` | 提交 Bug 回報（公開，不要求登入） |
| GET | `/api/v2/bug-reports` | 查詢 Bug 回報列表（公開，回應不含 actor id 與後台回覆細節） |
| PATCH | `/api/v2/admin/bug-reports/:id` | 管理端更新狀態 / 開發者回覆 |

## 11. 基礎設施端點（不納入 swagger 同步範圍）

`/health` / `/healthz` / `/livez` 檢查程序存活，API `/readyz` 另驗 DB／Redis readiness；gateway health 只作 liveness。`/metrics` 在非本機環境需 bearer token；`/swagger/*` 依 ENABLE_SWAGGER 開啟，`/debug/pprof/*` 預設停用且有額外 guard。註冊於 `cmd/server/main.go`。


## 現行安全與一致性邊界

- Redis-only immediate/quick/guest runtime 未全面搬入 PostgreSQL；ledger 保護 actor 參與摘要，noeviction/AOF 不等於跨 store 原子性或永久備份。
- Immediate→scheduled 目前拒絕；slot mutation 同時綁 party_id/slot_id；guest pending/session 不等於入隊授權。生命週期、history、pending/password recovery 見 [party-lifecycle.md](party-lifecycle.md)。
- 公會配對採 server 目標週期與每角色確認；manual/cron 共用資格規則，generate 再驗會員與 slot。`guilds.min_level` 目前儲存／顯示但不強制入會門檻，詳見 [guild-workflows.md](guild-workflows.md)。
- Guild party list 含 slots、target 與可取得的 leader 摘要；guild events 依 scope 分流，離會／降職會撤銷相應 room 訂閱與 queued frames，詳見 [event_contract.md](event_contract.md)。
- Guide template 不能佔用 `party_member_colors`／`widget_sessions`；cleanup 保留兩者。Widget state 寫入驗證 base_revision：0 只允許新增，非零只允許更新相同 revision；state 不存在的 stale edit 回 409/latest:null，party 不存在仍回 404。衝突需用最新 state 合併。同一 boss/map guide 的並行首次建立回既有 version conflict，不可覆蓋勝出者或執行失敗者的 orphan cleanup。
- HTTP health／CI Test/Build 通過、外部 provider 驗證與 production 部署是不同證據；目前修復驗證和已知限制見 [audit-repair-verification.md](audit-repair-verification.md)。

## 契約覆蓋與已知差異

現有 Swagger 含 104 個 path、136 個 operation；path keys 已是 `/api/v2`（另有 `/ws`），也保留 demo-login。AuthMe 的說明文字仍殘留 `/api/v1/auth/me`；runtime 相容路徑實為 `/api/v2/auth/me`。

本檔有 152 個已掛載／條件掛載 operation。現有 Swagger 尚未涵蓋 16 個已掛載 operation：10 個 guide routes、`GET /api/v2/auth/me` 相容入口、`POST /api/v2/guilds/:id/parties`、slot 新增／更新／刪除三個入口，以及 quick-slot kick。這些入口以相應 Handler/DTO 為準。本次僅同步 Markdown，保留 master 的程式碼與全部 generated Swagger 檔，不宣稱已補齊該既有差異。
