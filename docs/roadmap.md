# Roadmap — 開發順序

**目前狀態（2026-12-19）**　Phase 0 除 0.9 Demo 的剩餘驗證外都已完成。Phase 1 至 Phase 3 及 Phase 5 公會與配對已完成實作。攻略（guide）已移至最後的「後續規劃」，不列入目前開發計畫。Phase 6 已完成公開公告、跑馬燈、問題回報與統計，管理功能與 Telegram 機器人已由 B-017（C182）移除，改由獨立後台負責。7.1 會員合併已由 H-9（C173）移除，7.2a 契約匯出已合併到 `develop`。7.3 已完成後端監控程式，監控平台設定與部署另案處理。

## 使用規則

1. **依序做。**
2. **開工前**：該階段「需先確認」的問題都已有結論（記在設計文件，並從 design/00 §5 刪除）。還沒確認就停下來問使用者，不要自己決定。
3. **一個工作項目 = 一個分支、一個 PR。** 依項目編號做，不跳號。編號順序的例外是 7.6，須等 7.8 部署完成才能演練。不要把兩個項目塞進同一個 PR。使用者指定合併處理的項目除外（例如 0.1–0.3、0.5、0.6、0.8 放在同一個 PR）。
4. **完成一個項目**：把 `[ ]` 改成 `[x]`，並在 [progress/log.md](progress/log.md) 追加一筆紀錄。
5. **完成一個階段**：該階段的「完成標準」全部做到，才能進入下一階段（例外：0.9 Demo 的剩餘人工環境驗證不阻擋 Phase 1 開發）。
6. 每個項目都要符合 [framework/08 §7 Definition of Done](framework/08-testing-and-quality.md#7-完成的定義definition-of-done)。

---

## Phase 0 — 地基

- [x] 0.1 專案骨架與工具鏈：Go 1.27.4、Gin v1.12.0（HTTP 層手寫，2026-12-02 改掉原本的 oapi-codegen，見 ADR-DRAFT-12）、sqlc v1.31.1（鎖在 `tools/go.mod`）、golangci-lint v2.15.0、redocly 2.78.0（2026-12-03 依 [ADR-DRAFT-13](adr/ADR-DRAFT-13-code-first-contract-export.md) 移除）
- [x] 0.2 platform：`apperr`、`config`、`clock`、`principal`、`db`（交易、遷移）、`httpx`（Gin 中介層、路由與存取等級、請求綁定、錯誤、健康檢查）、`observability`、`scheduler`、`page`（2026-12-03 依 YAGNI 移除，改於 2.4 建立）；`kernel/opt`
- [x] 0.3 `internal/testkit`：模板資料庫、Clock、`RequireCode`、`RunConcurrently`、`RequireMatchesContract`、`RequireRoutesMatchDoc`（後兩項於 2026-12-03 依 [ADR-DRAFT-13](adr/ADR-DRAFT-13-code-first-contract-export.md) 移除）
- [x] 0.4 catalog 參考模組：六個子套件（2026-12-04 依 [ADR-DRAFT-14](adr/ADR-DRAFT-14-flat-go-modules.md) 改為扁平套件）、seed 寫入用例、整合與 HTTP 測試；`db/catalog/*.json` 依 [docs/catalog/](catalog/README.md) 的清單與編號規則產生
- [x] 0.5 品質關卡：golangci-lint、`scripts/archcheck`、redocly 規則（2026-12-03 移除）、GitHub Actions CI（AI 審查與自動化改用[共用流程](adr/ADR-DRAFT-22-shared-ai-pr-workflow.md)）
- [x] 0.6 部署：Dockerfile、`deploy/compose.yaml`、`deploy/compose.local.yaml`；本機 `db-start` 使用 Docker Compose，沒有 Docker 時自行準備 PostgreSQL／Redis 並設定連線字串
- [x] 0.7 對齊 2026-12-02 的決定（0.1–0.6 實作時一併做到）：catalog 由 `app/ports` 存取資料（app 不 import store）、正式 compose 連 Supabase（不含 PostgreSQL 容器）、測試分兩層（[framework/08](framework/08-testing-and-quality.md)）。已完成：compose 連 Supabase、測試分兩層、archcheck 的 `app/ports` 規則、catalog 的 `app/ports`（隨 0.4）。2026-12-04 起 `app/ports` 由 [ADR-DRAFT-14](adr/ADR-DRAFT-14-flat-go-modules.md) 取代：catalog 改為扁平套件、用例直接以真資料庫整合測試驗證
- [x] 0.8 資安 CI 第一批：[framework/12 §9](framework/12-security-testing.md#9-導入順序) 第 1、2 步（govulncheck、gitleaks、Trivy、actionlint／zizmor、CodeQL、dependency review、Dependabot、branch protection）。workflow 與設定檔已完成；Claude security-review 只在本機做、不進 CI（2026-12-02 決定）；branch protection、secret scanning 是 GitHub repo 設定，由 Tian 在後台完成（[framework/12 §8.3、§8.5](framework/12-security-testing.md#83-branch-protection-設定developmaster)）
- [ ] 0.9 最小 Demo 部署：在自訂網域（[framework/10 §5](framework/10-deployment-environments.md#5-網域與-cookie)）上部署只有 `/readyz` 與 catalog 的 Demo（Render + Supabase + Render Key Value），部署流程已完成（2026-12-03：`demo` 分支 + `deploy-demo.yml`，見 framework/10 §2.5）；驗證：Render 的 `HTTP.TrustedProxyHops`、Supabase session pooler 的連線預算（framework/10 §3.4）、Synthetic Monitoring 保持喚醒、migrate／seed-catalog 的執行方式。剩餘人工環境驗證不阻擋 Phase 1 開發；之後每個 Phase 完成就更新 Demo

**完成標準**：`oneshort all` 可啟動、`/readyz` 回 ok、CI 全綠；Demo 在自訂網域上 `/readyz` 回 ok。

**刻意留到之後的 platform 元件**：

| 元件 | 加入階段 |
|---|---|
| `redisx`、`ratelimit`、`crypto` 的 token 產生與雜湊（session）、`kernel/level` | Phase 1 |
| `page`（keyset 分頁）、`outbox`、`realtime`（gateway、`rt:control` 整合）、scheduler 的常駐工作 | Phase 2 |
| `idempotency`（中介層 + `db.BeginHook`） | Phase 3（3.1） |
| `crypto` 的 AEAD keyring（隊伍密碼） | Phase 3（3.2，已完成） |
| `kernel/jobclass`（職業 OR 條件比對） | Phase 3（3.3，第一個比對席位條件的用例；3.2 的列表篩選在 SQL 做，沒有呼叫端，依 YAGNI 移到 3.3） |
| `sanitize`（bluemonday，公會富文字用；後續攻略沿用） | Phase 5（5.1） |
| `kernel/gamecalendar` | Phase 1（1.8 先建立含 `Location` 的最小版），Phase 5（5.4 補齊週期與 336 時段） |
| OpenTelemetry | Phase 7 |

---

## Phase 1 — 身分（identity）

**需先確認**：無（Q6–Q8 已確認，結論在 design/02）。
**先讀**：[design/02](design/02-identity-and-session.md)（含附錄的業務規則）、[ADR-02](adr/ADR-DRAFT-02-disposable-guest-accounts.md)、[ADR-03](adr/ADR-DRAFT-03-sliding-server-side-sessions.md)。

- [x] 1.1 platform：`redisx`（連線、健康狀態）、`ratelimit`（GCRA + 記憶體退回，限流類別表）、把限流類別（`httpx.Route.RateLimit`）接上中介層
- [x] 1.2 identity schema migration：accounts、auth_identities、characters、sessions、bans、auth_throttles，以及 `character_profiles_v`（`kernel/level` 移到 1.3，2026-12-04 Tian 確認：1.2 沒有呼叫端）
- [x] 1.3 **建立訪客 `POST /guest-sessions`**（含 `platform/crypto` 的 token 產生與雜湊、`kernel/level`）。寫入路徑的參照範例，依 [ADR-DRAFT-14](adr/ADR-DRAFT-14-flat-go-modules.md) 採扁平套件：
  - 八步驟用例（`guest.go`）、`policy.go` 與角色表格測試、`errors.go`、具名約束轉換、並發測試，已登記進 [framework/14 參照索引](framework/14-reference-index.md)
  - 建立訪客沒有既有資料要上鎖、不發事件，也沒有狀態轉換；上鎖與重讀、聚合與 `domain/`、`events.go` 的範例改由 1.5 與 Phase 2 提供（2026-12-04 Tian 確認，見 framework/14「待補」）
- [x] 1.4 session 中介層：`principal.Resolver`、滑動延展、cookie、`GET /me`、`POST /auth/logout`；`rt:control` 只做 session LRU 快取失效的 Redis pub/sub 廣播（不先寫 WebSocket 介面，2.2 再讓 gateway 訂閱同一頻道）
- [x] 1.5 快速登入：以註冊帳號與 PIN 分開註冊與登入（C180、C181）、原地升級、PIN 三層節流（design/02 §4.2，C48）、封禁查詢檢查；`GET /auth/quick-login/status`
- [x] 1.6 角色：`/me/characters` 系列、`PATCH /me/session`、`PUT /me/pin`（`character.updated` 已於 2.3 補接）。玩家代碼的修改、補填與釋放依 C178，公開顯示依 C181
- [x] 1.7 Discord：authorize／callback（含 state 的 `intent=login|link`）、綁定與解除綁定（Discord 已綁其他帳號時回 `IDENTITY_DISCORD_TAKEN`，C173）。訪客確認角色資料與補填玩家代碼依 C179
- [x] 1.8 排程清理：`identity.guest-expiry`、`identity.guest-purge`、`identity.session-purge`（7 天保留期、每日 04:00 遊戲時區），以及最小版 `kernel/gamecalendar`（只含 `Timezone`／`Location`，週期與時段留待 5.4）。本項處理身分資料，3.9 接上隊伍與聊天清理
- [x] 1.9 `POST /dev/sessions`（只在 local 掛載）、`oneshort seed`（示範資料，只在 local 與 Demo 允許，見 framework/09 §1；本階段建 identity 三種身分示範帳號與角色，後續 Phase 3／5／6 增量補上）

**完成標準**：以整合測試走完「建立訪客 → 升級 → 登出 → 登入 → 綁定衝突 → 解除後重新綁定」全流程；撤銷在 30 秒內讓所有實例生效；限流在 Redis 停掉時退回單機。

---

## Phase 2 — 即時推播與通知

**需先確認**：無（Q14、Q18、Q19、Q21 已確認，結論在 design/05）。
**先讀**：[design/05](design/05-realtime-notification-chat.md)、[framework/06](framework/06-events-and-jobs.md)、[ADR-05](adr/ADR-DRAFT-05-simplified-realtime-pipeline.md)（含附錄的業務規則）。

- [x] 2.1 `platform/outbox`：資料表、`Enqueue`、派送者（scheduler 增加常駐工作類型）、過期積壓與 `system.resync`、保留清除
- [x] 2.2 `platform/realtime`：
  - coder/websocket gateway、房間、`RoomAuthorizer`、心跳與 `Touch`、背壓與 close code
  - 訂閱 `rt:control` 接上 1.4 的 `session.revoked` 關閉連線；`subscription.revoked`（含 design/05 §2.2 的範圍撤銷、撤銷快速通道、resync 時收回私密訂閱）、`ClientOpHandler`
- [x] 2.3 stats 最小版：`PresenceTracker`、`GET /stats/online`、`stats.online-broadcast`（一併建立 `internal/events` 與 `events.All`、定義 `system.online_count`，並為 1.6 的角色更新與軟刪除補接 `character.updated`）
- [x] 2.4 messaging 通知 + `platform/page`：建立 `platform/page`（keyset 分頁）、通知資料表、`Notify`（收件規則見 design/05 §3）、`/me/notifications*`、`messaging.notification-retention`（並提前登記 `notification.created` 至 `internal/events`）
- [x] 2.5 大廳聊天：`chat.send`（WebSocket）、`GET /lobby/messages`、`messaging.chat-retention`
- [x] 2.6 身分與訊息跨模組連動。3.9 依 C84–C86 移除訪客合併，保留原發言者，清除訪客前確認訊息期限

**完成標準**：
- 兩個 WebSocket 客戶端互相收到大廳聊天。
- 通知列表與未讀數正確。
- Redis 重啟後，客戶端收到 `system.resync`。
- 派送者停擺超過 2 分鐘時，一般積壓事件不重送，`subscription.revoked` 仍會送達。
- Redis 重啟後，伺服器收回私密房間訂閱，已撤銷 session 的連線被關閉。

---

## Phase 3 — 隊伍（最大的一塊）

**需先確認**：無（Q9–Q13、Q23、Q24 已確認，結論在 design/03）。
**開工前補文件**：
- 「leave_reason／close_reason → 事件 → 收件者」對照表（寫進 design/03）。
- `PartyPolicy` 完整規則表。

**先讀**：[design/03](design/03-party.md)（含附錄的業務規則）、[design/01 附錄：欄位範圍](design/01-system-architecture.md#附錄跨模組欄位範圍)、[ADR-01](adr/ADR-DRAFT-01-postgresql-single-source-of-truth.md)。

- [x] 3.1 party schema migration（含排他部分唯一索引、可延遲排除約束；`guild_id` 外鍵留待 5.1）、`platform/idempotency`（中介層 + `db.BeginHook`，回應在 commit 後存入，見 framework/05 §8）；同時補齊 design/03 的 `PartyPolicy` 規則矩陣與離隊／關閉原因對照表。`kernel/jobclass` 與 `crypto` 的 AEAD keyring（含 `PARTY_PASSWORD_KEYS`）依 YAGNI 移到 3.2（2026-12-10 Tian 確認：3.1 沒有呼叫端）
- [x] 3.2 建立、詳情、列表（公開與 `mine=true` 兩種模式）；密碼檢視授權與 `party_password` 限流（先扣、成功退還，design/03 §9）；`PartyPolicy` 表格測試；`platform/crypto` 的 AEAD keyring（隊伍密碼，設定 `PARTY_PASSWORD_KEYS`）。`scope=GUILD` 的建立、檢視與列表整批移到 5.x（2026-12-10 Tian 確認：沒有 guild 模組）；`kernel/jobclass` 移到 3.3（3.2 沒有呼叫端）
- [x] 3.3 申請、審核、取消（受影響隊伍集合的鎖定、並發測試）；建立 `kernel/jobclass`（職業 OR 條件比對，供申請時檢查席位相容）；一併提供隊長看的待審申請列表 `GET /parties/{id}/applications`（原本不在任何項目內，2026-12-12 Tian 確認併入）
- [x] 3.4 直接加入（快速隊伍）、多角色離隊、踢人、席位 CRUD、`PATCH`；申請、審核接受與直接加入的被踢上限由 3.6 提前實作（design/03 §12）
- [x] 3.5 `PUT` 整隊編輯（換格、交換、手動佔位、離隊清理、兩種 409，design/03 §13）
- [x] 3.6 公開隊伍看房（C156 擴及一般隊伍）、離隊後依條件恢復看房 與進房時的被踢上限（design/03 §3.1、§14）
- [x] 3.6a 同帳號只能在一支即時隊伍佔位，同隊多角色與預約不受限。帳號跨隊的待審申請自動取消。（原會員合併的隊伍阻擋檢查已隨 C173 移除，C71）。訪客登入原會員的處理改依 3.9（C84–C86）
- [x] 3.7 隊伍聊天（`party:{id}:chat`、`GET /parties/{partyId}/messages`）、建立 `messaging.party_chat_activity_v`、`DeletePartyChat`、參與歷史 `GET /me/party-history`、`GET /me/applications`、`GET /activity/recent`
- [x] 3.8 隊長主動解散（`DELETE /parties/{partyId}`）與生命週期：`party.lifecycle-sweep`（讀 3.7 的 `messaging.party_chat_activity_v` 判斷聊天活動、關團清除 visitor 與聊天）、liveness、隱藏與取消隱藏
- [x] 3.9 訪客登出、過期與登入既有會員時，透過 `identity.GuestLifecycleHook` 離隊、交接隊長、取消全部訪客申請及清除看房資格。註冊新會員原地升級，原訪客發言保留至原有期限。`oneshort seed` 只補缺少的示範快速房及預約團（C84–C87）

**完成標準**：
- design/03 附錄的每個業務規則情境都有對應的整合測試。
- 排他、名額、版本的並發測試在 `-race` 下全綠。
- 訪客全流程（建隊 → 被申請 → 審核 → 過期離隊）可以跑完。隊長按席位交接，無人接任才關團。

---

## Phase 5 — 公會與配對

**需先確認**：無（Q25 已確認，D19；Q15–Q17 已確認，結論在 design/03、design/04）。三個子領域（membership／content／matching）於各層的對應方式已寫進 design/04 §1。
**先讀**：[design/04](design/04-guild.md)（含附錄的業務規則）。

- [x] 5.1 建立 `platform/sanitize`（bluemonday，公會 HTML 白名單）、guild schema、建立、列表、詳情、更新、解散；補上 `party.parties.guild_id → guild.guilds(id)` 外鍵 migration
- [x] 5.2 加入、入會申請、成員、職務、轉讓；補齊 `party` 的 `scope=GUILD`（建立、授權呼叫 `guild.LockMemberRole`、`GET /parties?guild_id=` 列表模式）；離會時從所有未關閉的公會隊伍移出（design/03 §5）
- [x] 5.3 公告、公會聊天（`body_html`），會長與幹部可逐則刪除同公會任一公告
- [x] 5.4 `kernel/gamecalendar`（補齊週期與 336 時段；`Location` 已於 1.8 建立）；偏好、每週確認、BOSS 設定（併入 `GET /guilds/{guildId}/match-candidates`）
- [x] 5.5 配對演算法：建立黃金測試資料，新實作輸出固定且符合本專案規則
- [x] 5.6 配對紀錄：草案、生成（`party.CreateGuildParties`，屬性見 design/03 §5）、`guild.weekly-match`、行事曆；`oneshort seed` 補示範公會

**完成標準**：配對黃金測試全數一致；草案生成的並發測試通過。

---

## Phase 6 — 管理與周邊

**需先確認**：無（Q20 已確認：在線人數每 10 秒推播、OCR 移除）。
**先讀**：[design/06 §3–§5](design/06-supporting-modules.md#3-moderation公開內容與問題回報)、design/06 附錄的公開內容與在線統計業務規則。

- [x] 6.1 系統公告、跑馬燈（公開與管理端）。列表只將最新三則有效置頂排在最前方。`oneshort seed` 補示範公告並保留刪除結果（C116–C121）。管理端與示範公告已由 C182 移除
- [x] 6.2 問題回報（公開提交與最新 50 筆列表、管理端全歷史分頁、單筆查詢及狀態與回覆更新，前端接入前只在整合測試掛載，C122–C127）。管理端已由 C182 移除
- [x] 6.3 Discord 封禁管理、全站隊伍與公會列表、強制關閉與解散。封禁理由最多 500 字，保留歷史。七條路由前端接入前只在整合測試掛載（C127–C133）。已由 C182 移除，保留登入時的封禁檢查
- [x] 6.4 Telegram 機器人。只接受指定管理員本人私訊，交易內去重、提交後回覆，保留七天更新編號（C134–C139）。已由 C182 移除
- [x] 6.5 註冊會員及進行中隊伍統計。`GET /stats/summary`、`GET /admin/stats` 等前端接入後開放。`stats.daily-snapshot` 每日 00:00:30 保存前一日的在線峰值與時間，不統計每日請求數（C140–C144）。`GET /admin/stats` 已由 C182 移除

---

## Phase 7 — 正式上線準備

**需先確認**：無（Q17、Q22 已確認）。
**先讀**：[design/08](design/08-confirmed-decisions.md)。

- [x] 7.1 會員對會員的帳號合併收尾（C39、C145–C148）。已由 H-9 移除，見下方「移除帳號合併」
- [x] 7.2a 契約匯出（[ADR-DRAFT-35](adr/ADR-DRAFT-35-contract-export.md)，2026-12-17 Tian 確認方案並決定分兩個 PR）：`httpx.Route` 補 `Request`、`Query`、`URI`、`Response`、`Status`／`Statuses`、`Errors`，`ClientOpHandler` 宣告請求與 ack 型別，全部路由補齊；`scripts/contractexport` 輸出 `api/openapi.json`（含尚未掛載與開發用的路由、`RealtimeEvent`、WebSocket 協定、`ErrorCode`），漏填或無法對應時失敗；`make contract`、`make check-contract` 納入 `make check` 與 CI
- [x] 7.2c 契約列舉補齊（ADR-DRAFT-35 決策第 3 點）：下列欄位以一般 `string` 表示、沒有 `oneof`，契約中沒有 `enum`，改用具名型別或補上 `oneof`：
  - party：`createPartyRequest` 的 `kind`、`scope`、`type`、`channel`；`updatePartyRequest.channel`；`detailResponse`、`summaryResponse` 的 `kind`、`scope`、`type`、`status`、`channel`、`timing`；`detailResponse.hidden_reason`；`applicationResponse.status`、`myApplicationResponse.status`、`reviewRequest.action`、`slotMemberResponse.role`、`HistoryItem.role`；`detailResponse`、`AdminSummary` 的 `close_reason`；`GET /parties` 的 `status`、`kind`、`type`、`time_scope`
  - guild：`createGuildRequest`、`updateGuildRequest`、`detailResponse`、`summaryResponse`、`myGuildItem` 的 `join_mode` 與 `GET /guilds` 的 `join_mode`；`detailResponse.my_role`；`memberResponse.role`、`changeGuildRoleRequest.role`、`reviewJoinRequest.action`、`MatchHistoryItem` 與 `MatchResult` 的 `mode`、`status`；`GET /guilds/{guildId}/match-runs` 的 `status`
  - identity、catalog：`GET /auth/discord/authorize` 的 `intent`；`accountItem.kind`、`meAccount.kind`、`quickLoginStatusResponse.status`；`raidTargetItem.kind`；`GET /catalog/raid-targets` 的 `kind`
  - messaging、moderation：`NotificationItem.type`；`DELETE /me/notifications` 的 `status`
  - 用 `opt.Optional` 但拒絕 null 的請求欄位（契約目前一律標可 null）：guild 編輯的 `name`、`join_mode`；角色編輯中拒絕 null 的欄位；`chat.send` 的 `body`、`body_html`。以 tag 區分可否為 null
  - 即時事件：`GuildJoinRequestReviewed.status`、`GuildMemberRoleChanged.role`、`NotificationCreated.type`、`PartyIdleWarning.stage`、`PartyStatusChanged.status`、`PartyClosed.close_reason`
- [x] 7.2b 契約執行期核對（ADR-DRAFT-35 決策第 4 點）：`httpx.Mount` 增加只在測試開啟的核對選項，HTTP 整合測試比對實際綁定的型別與宣告，並以 `internal/testkit` 的驗證器用 `api/openapi.json` 驗證實際回應；列出沒有 HTTP 測試的路由作為補測清單
- [x] 7.3 後端監控。沿用 `APP_ENV` 標籤、`postgres_available` 與 `redis_available`。Demo 與正式都追蹤全部一般 API 及其 PostgreSQL 查詢，只有 Demo 另送 OTLP 日誌（C149、[framework/11](framework/11-observability.md)）
- [ ] 7.3a 監控平台另案處理。Grafana Cloud 總覽儀表板、Synthetic Monitoring 四項檢查、Demo 指標抓取、正式環境 Alloy、Telegram 告警與恢復通知。兩個環境先共用聊天室，使用獨立告警機器人
- [x] 大廳後端補充（B-001～B-004／OS-25～OS-28）公開房間缺額與密碼房預覽、線上角色名單與更新、帳號私訊與七天歷史、永久停止收送及跨裝置同步（C150–C154）。前端接入另驗。
- [x] 建房時放入房主其他角色（B-005／OS-29）`POST /parties` 的 `slots[i].character_id` 讓房主一次建好含分身的名單（C155）
- [x] 看房者隊聊（B-006／OS-30）公開隊伍的開放房與已通過密碼的房間，主動進房後收發隊聊。主動離隊仍留在可聊天的房間時延續隊聊，離房或失去資格時收回（C156）
- [x] 加入方式三選一（B-007／OS-31）一般與快速房強制開放、密碼、審核三選一，不接受密碼與審核並存（C157）
- [x] 開放房頻道與跨房快速加入（B-008／OS-32，C159）移除卡片頻道開關，依目前角色及大廳篩選跨頁選房，搶位失敗改試下一間。`POST /parties/quick-join` 回傳房間及席位 ID，見 [隊伍 §15](design/03-party.md#15-開放房頻道與跨房快速加入)
- [x] 單一位置開關與指定位置直接加入（B-009／OS-33）保留關閉席位條件、移除一般房必要位置（`is_required`）優先權，開放與密碼房支援指定席位直接加入（C158）
- [x] 站內通知全部接收（B-010／OS-34，C160）移除偏好 API 與送達篩選，登入不處理偏好。保留收件資格、去重、已讀與期限，見 [通知 §3](design/05-realtime-notification-chat.md#3-通知)
- [x] 契約宣告標頭（B-011／OS-38）`Idempotency-Key`、`X-Oneshort-Session`、`Idempotent-Replayed` 與 `Retry-After` 寫進 `api/openapi.json`，整合測試核對回應標頭與宣告一致，CORS 開放前端讀取重放標頭（ADR-DRAFT-35）
- [x] 契約補齊欄位限制（B-012／OS-39）請求欄位補上後端實際驗證的長度、數值範圍與數量限制，計算方式與依其他欄位決定的規則寫在欄位說明；置頂公告與跑馬燈拆成兩個請求型別（ADR-DRAFT-35）
- [x] 席位條件語意寫進契約（B-013／OS-40）空陣列不限職業、等級含邊界且 null 不限、職業只比對 ID 完全相同、不依轉職線，寫進席位請求與回應的欄位說明（C161）
- [x] 大廳篩選驗證（B-014／OS-41，C162）`GET /parties` 與快速加入的職業須存在、目標名稱最多 64 字、只有空白的目標不篩選，契約宣告 `level`、`job_class_id`、`target` 的限制
- [x] 角色與公會 ICON（B-015／OS-42、OS-37 的後端部分，C175）本機上傳、公開讀取與版本欄位，預設使用前端內建圖示。停用舊連結與代理（ADR-DRAFT-41）
- [x] 移除管理功能（B-017／OS-44，C182）移除 21 個 `/admin/*` 路由、Telegram 管理機器人、`accounts.is_admin`、固定系統帳號與示範公告，`ADMIN01` 改為一般會員。登入時的封禁檢查、公開公告、跑馬燈與問題回報不變（ADR-DRAFT-47）
- [x] 架構審查修正　多角色建隊鎖序、離隊聊天、席位編輯、密碼額度、公會偏好重放、訪客升級遭拒、平台帳號封禁與回報公開範圍（C176、C177）。管理路由維持既有開放時機
- [x] 移除帳號合併（H-9，C173）一個 Discord 只能綁在一個帳號，綁定已被占用的 Discord 回 409 `IDENTITY_DISCORD_TAKEN`。移除合併預覽、`merge_token`、`POST /me/account-merges`、`identity.merge_intents` 與 `identity.auth-cleanup`
- [x] 歷史資料只保留七天（架構審查 H-20 保留期部分／C174）已關閉隊伍、公會聊天、配對紀錄、封禁與排程紀錄每日分批刪除，讀取期限只有 `GET /me/party-history` 與 `GET /guilds/{id}/messages`；`GET /guilds/{id}/match-runs` 列出仍存在的已生成批次（其隊伍關團滿 7 天才刪），`GET /parties?guild_id=…&status=CLOSED` 只靠每日清理縮減；新增 `party.closed-retention`、`guild.match-run-retention`、`identity.ban-retention`、`platform.job-runs-retention` 與清理條件的部分索引。第一次清理的實際耗時需在 Demo 實測。隊伍、配對紀錄與封禁的清理已由 OS-45 移除
- [x] 精簡排程與訪客離線釋放（B-018／OS-45，C4、C113、C174）訪客離線 30 分鐘就結束身分並釋放席位，活動時間每分鐘最多寫入一次。`identity.guest-purge` 併入 `identity.guest-expiry`。移除 `guild.weekly-match`、`party.closed-retention`、`guild.match-run-retention`、`identity.ban-retention` 與只供清理使用的四個索引
- [x] 登入 session 改存 Redis（B-019／OS-46，C183）Redis 成為 session 唯一來源，移除 `identity.sessions`、主機快取與 `identity.session-purge`。獨立後台封禁並刪除一個 key 後，所有裝置立刻登出。Redis 中斷時需要登入的功能回 503，公開讀取以未登入身分顯示，訪客過期排程跳過該輪（ADR-DRAFT-48）
- [x] 房間詳情與大廳卡片頻道規則一致（B-021／OS-74，C184）
- [x] 角色清單區分已停用與已刪除（B-020／OS-73，C185）
- [x] tag 發言人（OS-80，C186、C190）大廳與隊伍聊天可 tag 24 小時內在同一聊天室發過言的角色，訊息帶 `mention`，不建立站內通知，見 [聊天 §4.2](design/05-realtime-notification-chat.md#42-tag-發言人)
- [x] 後端核對發言角色（OS-80，C188）`chat.send` 可附上畫面顯示的角色，和實際發言角色不同就拒絕，見 [聊天 §4.3](design/05-realtime-notification-chat.md#43-核對發言角色)
- [x] 開放線上角色名單（OS-76 的一部分，C187）`GET /stats/online-characters` 掛進 `APIRoutes()`。私訊、問題回報與統計摘要仍待前端接入
- [x] 線上角色名單以名稱或代碼搜尋（OS-76 的一部分，C189）`q` 同時比對角色名稱與玩家代碼，取代 `name`
- [x] 站內通知帶隊伍與公會名稱（OS-13 的一部分，C191）`data` 新增 `party_title`、`guild_name`，契約依 `type` 定義每種通知的 `data`，見 [通知 §3](design/05-realtime-notification-chat.md#3-通知)
- [x] 參與歷史帶狀態（C192）`GET /me/party-history` 每筆新增 `status`，見 [參與歷史 §7](design/03-party.md#7-參與歷史與隊伍聊天)
- [ ] 7.4 API 切換收尾：使用端接入時，依 C127、C141 把回報與統計摘要路由掛進 `APIRoutes()`；移除已沒有使用端的舊 API
- [ ] 7.5 壓力測試（建隊、申請、審核、聊天的峰值 ×2）
- [ ] 7.7 Demo 環境完整部署（0.9 已建立基本環境）：Render 免費 Web Service + Supabase 免費專案 + Render Key Value（[framework/10 §2](framework/10-deployment-environments.md#2-demo-環境免費)）；Cloudflare 代理的來源 IP 設定與頭像、公會圖示的 CDN 快取規則（[framework/10 §4](framework/10-deployment-environments.md#4-待決定事項)）
- [ ] 7.8 正式環境部署：EC2 上的 `deploy/compose.yaml`（oneshort、Redis、Grafana Alloy）+ Supabase（[framework/10 §3](framework/10-deployment-environments.md#3-正式環境)）
- [ ] 7.6 部署與回滾演練（完成 7.8 後、對外開放前）。依 [部署流程](framework/09-operations.md#6-部署) 執行 `migrate up` 和 `seed-catalog`，透過 API 建立演練帳號與隊伍，再依 [回滾步驟](framework/09-operations.md#61-回滾) 演練一次。正式環境禁止使用建立示範資料的 `oneshort seed`。

**完成標準**：部署與回滾後都確認 `/readyz` 回 200，驗證登入、隊伍操作與 WebSocket 重連。演練後只清除本次建立的演練資料，保留參照資料與其他既有資料。

---

## 後續規劃（不在目前開發計畫內）

以下項目已移出目前的開發與上線計畫，待未來有需求時再重新確認規格並排入。

### 攻略（guide，原 Phase 4）

**需先確認**：模板 JSON 結構與各項上限、20 種 widget 清單與設定規格、攻略 HTML 白名單、`guide_widget_states` 清理機制。
**先讀**：[design/06 §2](design/06-supporting-modules.md#2-guide攻略)、[design/06 附錄：攻略](design/06-supporting-modules.md#附錄攻略業務規則)。

- [ ] 4.1 guide schema、模板驗證（20 種 widget、保留 ID；沿用 5.1 建立的 `platform/sanitize`）
- [ ] 4.2 `/catalog/*/{id}/guide`。攻略模板的管理由獨立後台負責（C182），介面待確認
- [ ] 4.3 隊伍攻略與 widget 狀態（`base_revision` 衝突）

**完成標準**：模板驗證與 revision 衝突的測試覆蓋 design/06 附錄的攻略規則。
