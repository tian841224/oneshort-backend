# 07 — API 全覽與舊端點對照

- 前綴：`/api/v3`（下表省略）。WebSocket：`/ws`。
- 存取等級（每個路由在程式碼宣告 `httpx.Route.Access`，文件中同一個 operation 標相同的 `x-access`，由 `httpx.Mount` 統一檢查）：
  - `public`：不需 session（有 session 時仍會解析 principal）
  - `session`：訪客或會員
  - `member`：只限會員
  - `admin`：管理員
- 資源層級的授權（隊長、公會幹部、本人）一律在 domain policy 檢查，不寫在這張表。
- 詳細欄位以各模組 `http.go`（及 `http_*.go`）的 Go struct 與 `Routes()` 為準；本表是設計索引，兩者不一致時以程式碼為準並修正本表。
- 下表依**資源路徑**分組，不等於實作模組。實作模組（= OpenAPI `tags`）的例外：
  - `/parties/{partyId}/messages`、`/lobby/messages`、`/guilds/{guildId}/messages`、`/me/notifications*`、`/me/notification-preferences` → **messaging**
  - `/parties/{partyId}/guide*`、`/catalog/*/{id}/guide`、`/admin/guides*` → **guide**
  - `/admin/*`（guides 以外）、`/announcements*`、`/notice`、`/bug-reports`、`/webhooks/telegram` → **moderation**
  - 其餘依路徑第一段對應模組（`/parties`、`/me/applications`、`/me/party-history`、`/activity` → party；`/guilds`、`/me/guilds` → guild；`/guest-sessions`、`/auth`、`/me`、`/me/session`、`/me/pin`、`/me/characters`、`/me/identities`、`/me/account-merges`、`/dev` → identity；`/catalog` → catalog；`/stats` → stats）

## 1. 新 API 清單

### identity

| Method | Path | 存取 | 說明 |
|---|---|---|---|
| POST | `/guest-sessions` | public | 建立拋棄式訪客（暱稱、職業、等級） |
| GET | `/auth/discord/authorize` | public | 產生 state＋PKCE，回授權 URL |
| GET | `/auth/discord/callback` | public | 登入／註冊／訪客升級／訪客合併 |
| GET | `/auth/quick-login/status` | public | `?code=` 角色代碼狀態 |
| POST | `/auth/quick-login` | public | 代碼＋PIN 登入或註冊；有訪客 session 時升級或合併 |
| POST | `/auth/logout` | public | 撤銷目前 session（已過期也撤銷）、清 cookie；一律 204 |
| GET | `/me` | session | `account`（`id`、`kind`、`is_admin`）、`character`（目前角色，含 `code`；沒有時 `null`）、`login_methods`（`pin`、`discord`）、`session`（`expires_at`、`absolute_expires_at`） |
| PATCH | `/me/session` | session | 切換目前角色（同時設為主角色） |
| PUT | `/me/pin` | member | 更新 PIN |
| GET | `/me/characters` | session | 我的角色 |
| POST | `/me/characters` | member | 建立角色 |
| PATCH | `/me/characters/{characterId}` | session | 更新角色（訪客只能改自己的訪客角色） |
| DELETE | `/me/characters/{characterId}` | member | 軟刪除 |
| POST | `/me/identities/discord` | member | 綁定 Discord；衝突回合併預覽＋token |
| DELETE | `/me/identities/discord` | member | 解除綁定 |
| POST | `/me/account-merges` | member | 以 token 確認合併 |
| POST | `/dev/sessions` | public | 只在 `APP_ENV=local` 掛載；取代舊 demo-login 與 dev token |

### catalog

| Method | Path | 存取 | 說明 |
|---|---|---|---|
| GET | `/catalog/maps` | public | 地圖 |
| GET | `/catalog/raid-targets` | public | BOSS／任務目標 |
| GET | `/catalog/job-classes` | public | 職業 |
| GET | `/catalog/raid-targets/{targetId}/guide` | session | 目標攻略 |
| GET | `/catalog/maps/{mapId}/guide` | session | 地圖攻略 |

### party

| Method | Path | 存取 | 說明 |
|---|---|---|---|
| GET | `/parties` | public | 列表；模式：預設公開／`guild_id`／`mine=true`（見 design/03 §6）；篩選含 `kind`、`type`、`status`、`time_scope`、`target`、`job_class_id`、`level` |
| POST | `/parties` | session | 建立（一般／快速／預約／公會，由 body 屬性決定） |
| GET | `/parties/{partyId}` | public | 詳情（依 viewer 遮罩密碼、頻道） |
| PATCH | `/parties/{partyId}` | session | 部分更新（含隱藏／取消隱藏） |
| PUT | `/parties/{partyId}` | session | 整包編輯，必帶 `revision` |
| DELETE | `/parties/{partyId}` | session | 解散 |
| POST | `/parties/{partyId}/liveness` | session | 確認仍在 |
| POST | `/parties/{partyId}/password-checks` | session | 驗證密碼；成功時授予 24 小時的詳情檢視權（不是成員資格，見 design/03 §9） |
| PUT | `/parties/{partyId}/visitors/me` | session | 進入快速隊伍房間 |
| POST | `/parties/{partyId}/members` | session | 直接加入，只限快速隊伍（OPEN／PASSWORD）；一般隊伍一律走申請 |
| DELETE | `/parties/{partyId}/members/me` | session | 離開 |
| DELETE | `/parties/{partyId}/members/{memberId}` | session | 踢出成員或移除手動佔位 |
| GET | `/parties/{partyId}/applications` | session | 待審申請（管理者） |
| POST | `/parties/{partyId}/applications` | session | 申請 |
| PATCH | `/parties/{partyId}/applications/{applicationId}` | session | 審核 `{action: accept\|reject}` |
| DELETE | `/parties/{partyId}/applications/{applicationId}` | session | 申請人取消 |
| POST | `/parties/{partyId}/slots` | session | 新增席位 |
| PATCH | `/parties/{partyId}/slots/{slotId}` | session | 更新席位 |
| DELETE | `/parties/{partyId}/slots/{slotId}` | session | 刪除席位 |
| GET | `/parties/{partyId}/messages` | session | 隊伍聊天歷史（發送只走 WebSocket `chat.send`） |
| GET | `/parties/{partyId}/guide` | session | 隊伍攻略與 widget 狀態 |
| PUT | `/parties/{partyId}/guide/states/{widgetId}` | session | 更新 widget 狀態（`base_revision`） |
| GET | `/me/applications` | session | 我的待審申請（可帶 `party_id`），附隊伍摘要 |
| GET | `/me/party-history` | session | 近 30 天參與歷史 |
| GET | `/activity/recent` | public | 最近 5 筆公開建立摘要 |

### messaging

| Method | Path | 存取 | 說明 |
|---|---|---|---|
| GET | `/me/notifications` | session | 通知列表 |
| GET | `/me/notifications/unread-count` | session | 未讀數 |
| PATCH | `/me/notifications/{notificationId}` | session | `{read: true}` |
| PATCH | `/me/notifications` | session | 批次更新：`{read: true}` = 全部標記已讀 |
| DELETE | `/me/notifications/{notificationId}` | session | 刪除 |
| DELETE | `/me/notifications` | session | `?status=read` 刪除所有已讀 |
| GET | `/me/notification-preferences` | session | 取得偏好 |
| PUT | `/me/notification-preferences` | session | 更新偏好 |
| GET | `/lobby/messages` | public | 大廳聊天歷史（發送只走 WebSocket `chat.send`） |

### guild

| Method | Path | 存取 | 說明 |
|---|---|---|---|
| GET | `/guilds` | public | 列表 |
| POST | `/guilds` | member | 建立 |
| GET | `/guilds/{guildId}` | public | 詳情 |
| PATCH | `/guilds/{guildId}` | member | 更新設定（區分 omitted／null／value） |
| DELETE | `/guilds/{guildId}` | member | 解散 |
| GET | `/me/guilds` | member | 我加入的公會 |
| POST | `/guilds/{guildId}/join-requests` | member | 加入：OPEN／PASSWORD 直接加入，APPROVAL 建立申請；回 `{status: JOINED\|PENDING}` |
| GET | `/guilds/{guildId}/join-requests` | member | 入會申請（幹部） |
| PATCH | `/guilds/{guildId}/join-requests/{requestId}` | member | 審核 |
| GET | `/guilds/{guildId}/members` | member | 成員 |
| PATCH | `/guilds/{guildId}/members/{accountId}` | member | 變更職務 |
| DELETE | `/guilds/{guildId}/members/{accountId}` | member | 踢除 |
| DELETE | `/guilds/{guildId}/members/me` | member | 離開 |
| POST | `/guilds/{guildId}/leadership-transfers` | member | 轉讓會長 |
| GET | `/guilds/{guildId}/messages` | member | 公會聊天歷史（發送只走 WebSocket `chat.send`） |
| GET | `/guilds/{guildId}/announcements` | member | 公告列表 |
| POST | `/guilds/{guildId}/announcements` | member | 建立公告 |
| PATCH | `/guilds/{guildId}/announcements/{announcementId}` | member | 編輯公告、置頂 |
| DELETE | `/guilds/{guildId}/announcements/{announcementId}` | member | 刪除公告 |
| GET | `/guilds/{guildId}/me/calendar` | member | 我的公會行事曆 |
| GET | `/guilds/{guildId}/me/preferences` | member | 我的角色偏好與週確認 |
| PUT | `/guilds/{guildId}/me/preferences` | member | 更新偏好與週確認 |
| GET | `/guilds/{guildId}/boss-configs` | member | BOSS 設定（幹部） |
| PUT | `/guilds/{guildId}/boss-configs` | member | 更新 BOSS 設定（幹部） |
| GET | `/guilds/{guildId}/match-candidates` | member | `?boss_id=` 成員設定（幹部） |
| POST | `/guilds/{guildId}/match-runs` | member | 執行配對（`dry_run`） |
| GET | `/guilds/{guildId}/match-runs` | member | `?status=GENERATED` 配對紀錄 |
| GET | `/guilds/{guildId}/match-runs/current-draft` | member | 目前草案 |
| POST | `/guilds/{guildId}/match-runs/{runId}/generation` | member | 確認草案並生成隊伍 |

### moderation

| Method | Path | 存取 | 說明 |
|---|---|---|---|
| GET | `/announcements` | public | 有效公告列表 |
| GET | `/announcements/latest` | public | 最新一則有效公告 |
| GET | `/notice` | public | 跑馬燈 |
| GET | `/bug-reports` | public | 公開回報列表（遮蔽） |
| POST | `/bug-reports` | public | 提交回報 |
| POST | `/webhooks/telegram` | public | Telegram webhook（secret header） |
| GET | `/admin/stats` | admin | 儀表板統計 |
| GET | `/admin/bans` | admin | 封禁列表 |
| POST | `/admin/bans` | admin | 新增封禁 |
| DELETE | `/admin/bans/{banId}` | admin | 解除封禁 |
| GET | `/admin/parties` | admin | 全部隊伍 |
| DELETE | `/admin/parties/{partyId}` | admin | 強制關閉 |
| GET | `/admin/guilds` | admin | 全部公會 |
| DELETE | `/admin/guilds/{guildId}` | admin | 強制解散 |
| GET | `/admin/announcements` | admin | 公告管理列表 |
| POST | `/admin/announcements` | admin | 新增公告 |
| GET | `/admin/announcements/primary` | admin | 主要公告 |
| PUT | `/admin/announcements/primary` | admin | 覆寫主要公告 |
| PATCH | `/admin/announcements/{announcementId}` | admin | 編輯公告 |
| DELETE | `/admin/announcements/{announcementId}` | admin | 刪除公告 |
| DELETE | `/admin/announcements` | admin | 清除所有公告 |
| GET | `/admin/notice` | admin | 跑馬燈管理 |
| PUT | `/admin/notice` | admin | 覆寫跑馬燈 |
| DELETE | `/admin/notice` | admin | 清除跑馬燈 |
| PATCH | `/admin/bug-reports/{reportId}` | admin | 更新狀態與回覆 |
| GET | `/admin/guides` | admin | 攻略目標列表 |
| GET | `/admin/guides/raid-targets/{targetId}` | admin | 讀取 BOSS 攻略 |
| PUT | `/admin/guides/raid-targets/{targetId}` | admin | 覆寫 BOSS 攻略 |
| GET | `/admin/guides/maps/{mapId}` | admin | 讀取地圖攻略 |
| PUT | `/admin/guides/maps/{mapId}` | admin | 覆寫地圖攻略 |
| DELETE | `/admin/guides/{guideId}` | admin | 刪除攻略 |

### stats、基礎設施

| Method | Path | 存取 | 說明 |
|---|---|---|---|
| GET | `/stats/online` | public | 目前在線連線數（`{"online_count"}`；Redis 異常時降級回 `0`） |
| GET | `/stats/summary` | public | 公開統計摘要 |
| GET | `/livez`、`/readyz` | — | 存活、就緒（不在 `/api/v3` 下） |
| GET | `/metrics` | — | Prometheus（非本機需 bearer token） |
| GET | `/ws` | — | WebSocket；客戶端操作 `subscribe`、`unsubscribe`、`chat.send`（見 design/05 §2.3）。`chat.send` 是唯一的聊天發送方式 |

## 2. 舊端點對照（功能覆蓋檢查）

舊路徑省略 `/api/v2`。「刪除」表示功能併入其他端點，不是功能消失。

### 認證與角色

| 舊 | 新 |
|---|---|
| `GET /auth/config` | `GET /auth/discord/authorize` |
| `POST /auth/quick-login` | `POST /auth/quick-login` |
| `POST /auth/demo-login`、`POST /dev/token` | `POST /dev/sessions`（本機限定） |
| `GET /auth/quick-login/check` | `GET /auth/quick-login/status` |
| `GET /auth/discord/callback` | 同名 |
| `POST /auth/logout` | 同名 |
| `GET /auth/me`、`GET /actors/me` | `GET /me` |
| `POST /auth/discord/link` | `POST /me/identities/discord` |
| `POST /auth/discord/link/merge` | `POST /me/account-merges` |
| `DELETE /auth/discord/link` | `DELETE /me/identities/discord` |
| `PUT /actors/me/pin` | `PUT /me/pin` |
| `PUT /actors/me/current-character` | 改資料 → `PATCH /me/characters/{id}`；切換 → `PATCH /me/session` |
| `POST/GET /characters`、`PATCH/DELETE /characters/:id` | `/me/characters` 系列 |
| `GET /job-classes`、`GET /maps`、`GET /raid-boss-options` | `/catalog/*` |

### 隊伍（一般、快速、訪客三組合併）

| 舊 | 新 |
|---|---|
| `GET /parties` | `GET /parties` |
| `GET /parties?include_closed=true`（我的隊伍） | `GET /parties?mine=true` |
| `POST /parties`、`POST /parties/quick`、`POST /parties/guest`、`POST /guilds/:id/parties` | `POST /parties` |
| `GET /parties/:id` | `GET /parties/:id` |
| `PATCH /parties/:id`、`PATCH /quick-settings`、`PATCH /guest-settings`、`POST /reopen` | `PATCH /parties/:id` |
| `PUT /parties/:id`、`PUT /quick-settings`、`PUT /guest-settings` | `PUT /parties/:id` |
| `DELETE /parties/:id`、`POST /quick-close`、`POST /guest-close` | `DELETE /parties/:id` |
| `POST /liveness`、`POST /quick-liveness`、`POST /guest-liveness` | `POST /parties/:id/liveness` |
| `POST /verify-password` | `POST /parties/:id/password-checks` |
| `POST /quick-enter` | `PUT /parties/:id/visitors/me` |
| `POST /quick-join` | `POST /parties/:id/members` |
| `DELETE /my-membership`、`POST /quick-leave`、`DELETE /guest-membership` | `DELETE /parties/:id/members/me` |
| `POST /slots/:slotId/kick`、`POST /quick-slots/:slotId/kick`、`POST /guest-slots/:slotId/kick` | `DELETE /parties/:id/members/:memberId` |
| `POST/GET /applications`、`POST/GET /guest-applications`、`GET /quick-applications` | `POST/GET /parties/:id/applications` |
| `PATCH /applications/:appId`、`PATCH /quick-applications/:appId`、`PATCH /guest-applications/:appId` | `PATCH /parties/:id/applications/:appId` |
| `DELETE /applications/:appId`、`DELETE /quick-applications/me`、`DELETE /guest-applications/me` | `DELETE /parties/:id/applications/:appId` |
| `GET /parties/:id/my-applications`、`GET /applications/me` | `GET /me/applications` |
| `POST/PATCH/DELETE /slots` | 同結構 |
| `GET /parties/:id/chat` | `GET /parties/:id/messages` |
| `POST /parties/:id/chat` | WebSocket `chat.send`（不再有 HTTP 發送） |
| `GET /parties/:id/guide`、`POST /guide/state` | `GET /guide`、`PUT /guide/states/:widgetId` |
| `GET /actors/me/party-history` | `GET /me/party-history` |
| `GET /activity/recent` | 同名 |
| `POST /parties/guest-claim` | 併入登入流程（`guest_merge` 回應欄位） |
| `GET /raid-boss-options/:id/guide`、`GET /maps/:id/guide` | `/catalog/.../guide` |

### 公會

| 舊 | 新 |
|---|---|
| `PUT /guilds/:id`、`PATCH /guilds/:id` | `PATCH /guilds/:id` |
| `POST /guilds/:id/join` | `POST /guilds/:id/join-requests` |
| `DELETE /guilds/:id/me` | `DELETE /guilds/:id/members/me` |
| `PATCH /members/:uid/role` | `PATCH /members/:accountId` |
| `POST /guilds/:id/transfer` | `POST /leadership-transfers` |
| `GET /guilds/:id/parties` | `GET /parties?guild_id=` |
| `GET /guilds/:id/chat` | `GET /guilds/:id/messages` |
| `POST /guilds/:id/chat` | WebSocket `chat.send`（不再有 HTTP 發送） |
| `PUT /announcements/:aid`、`PATCH /announcements/:aid/pin` | `PATCH /announcements/:aid` |
| `GET /guilds/:id/me/match-history` | `GET /match-runs?status=GENERATED` |
| `GET /match/member-settings` | `GET /match-candidates` |
| `POST /guilds/:id/match` | `POST /match-runs` |
| `POST /match-runs/:runId/generate` | `POST /match-runs/:runId/generation` |
| 其餘（列表、詳情、建立、解散、成員、入會申請、行事曆、偏好、BOSS 設定、目前草案） | 結構相同 |

### 通知、管理、其他

| 舊 | 新 |
|---|---|
| `/notifications/*` | `/me/notifications/*` |
| `PATCH /notifications/read-all` | `PATCH /me/notifications`（`{read: true}`） |
| `DELETE /notifications/read-all` | `DELETE /me/notifications?status=read` |
| `/actors/me/notification-preferences` | `/me/notification-preferences` |
| `GET /lobby/chat` | `GET /lobby/messages` |
| `POST /lobby/chat` | WebSocket `chat.send`（不再有 HTTP 發送） |
| `GET /announcement` | `GET /announcements/latest` |
| `GET/POST/DELETE /admin/banlist` | `/admin/bans` |
| `GET/PUT /admin/announcement`、`DELETE /admin/announcement/:id`、`DELETE /admin/announcement` | `/admin/announcements/primary`、`/admin/announcements/:id`、`DELETE /admin/announcements` |
| `/admin/guides/by-boss/:id`、`/admin/guides/by-map/:id` | `/admin/guides/raid-targets/:id`、`/admin/guides/maps/:id` |
| `POST /webhook/telegram` | `POST /webhooks/telegram` |
| `POST /ocr/parse-screenshot`、`POST /ocr/presign` | 移除（C43） |
| `/health`、`/healthz` | `/livez` |
| 其餘 admin、stats、bug-reports、notice | 結構相同 |

### 不實作

| 舊 | 原因 |
|---|---|
| blocklist 三個端點、ready-check | 舊系統未掛載、前端沒有使用 |
