# Notify 模組規格書

**路徑**：`internal/notify/`（`domain.go` 通知實體與 WS payload；`handler.go` `/ws` 入口、notifications API 與 party chat history；`stream_consumer.go` Redis Stream → WS room 廣播；`outbox_projector.go` relay 共享投影）

> 本檔中的 ADR 參照（如 ADR-0032）指向根目錄 `oneshort` repo（`docs/decisions/`）的決策紀錄，該 repo 與本 backend repo 各自獨立版控，故不提供相對路徑連結；需要時請在根目錄 repo 的 `docs/decisions/index.md` 查找對應編號。

## 職責

- 提供 WebSocket 連線入口
- 提供通知 CRUD API
- 在 relay 發布前，將 outbox 事件與 SQL receipt 原子轉成 actor 個人通知

## 通知儲存

- PostgreSQL `notifications.actor_id`
- 不再存在 guest 專用通知 store

## WebSocket 模型

```text
1. 客戶端連到 GET /ws
2. 以 access-token cookie / Bearer token 建立 actor 身份；無有效 actor 時可用有效 quick_guest_token，否則為匿名 guest
3. 自動加入 public:broadcast 與目前身份的 personal room：actor:{id}
4. 視頁面需要訂閱 parties:global、lobby:chat、party:{party_id} 或 guild:{guild_id}（依房間授權）
```

## 主要事件

凡 [event_contract.md](../event_contract.md) Event Matrix 標記 `durable-notification-event` 類別、且目標為 `actor:{id}` personal room 的事件，會由 relay 注入的 OutboxProjector 持久化為 actor 通知（寫入 `notifications` 表）；各事件的目標 rooms / recipients 以該 Event Matrix 為唯一權威，本檔不重複列舉。

通知內容的商業規則（本檔權威）：

- 目前 party 通知的 `link_url` 由 `buildNotificationLinkURL` 產生為 `/parties/{party_id}`；payload 缺有效 `party_id` 或事件沒有對應連結時為空。
- 快速隊伍的未登入 guest 沒有持久化 actor row；其 personal-room 事件可即時送達，但不寫入 `notifications` 表。SQL insert 同時檢查 actor 是否存在，跳過 guest / 已刪 actor，且不會建立假 actor。
- `GET /notifications` 分頁參數沿用 party list／history 的寬鬆正規化：`limit` 非數字或 ≤ 0 用預設 20、上限 100；`offset` 非數字或為負值一律視為 0，不回 4xx、不會讓負 offset 進入 SQL。
- 通知初始狀態為 `is_read=false`；已讀/刪除/未讀數端點見 features.md。
- guild 事件（`guild.*`）見 [guild.md](guild.md)；raid 通知事件已於 phase4 移除。

## API

完整 endpoint 清單見 [features.md](../features.md)。

## 備註

- List / unread-count / mark-read 等操作都以目前 identity 為邊界。
- 不再區分 Discord / Quick Login 的通知儲存路徑。
- WebSocket `auth_success` 與錯誤控制訊息會短暫等待 send buffer 釋出；逾時視為送出失敗並結束該連線，避免靜默丟棄控制訊息。
- 聊天歷史預設回傳最近 100 筆，`limit` 可指定 1-100 筆最近訊息；大廳與隊伍最久保留 24 小時，公會最久保留 30 天。
- 聊天長度以 trim 後的 Unicode 字元數計：WebSocket 大廳／隊伍聊天與 `POST /api/v2/parties/:id/chat` 上限 2000 字元，`POST /api/v2/lobby/chat` 上限 500 字元，超過回 `NOTIFY_CHAT_TOO_LONG`。
- 大廳聊天室使用公開 `lobby:chat` room；同來源 IP（未登入）10 秒限 1 則，登入後以 actor 為節流鍵 5 秒限 1 則。超限回 `429 RATE_001` 並帶 `Retry-After` 秒數。
- 登入者 HTTP response、Redis history 與 `lobby.chat` payload 的 sender snapshot 會包含目前角色的 `character_id`、`job_class_id`、`level`。
- 未登入訪客：`POST /api/v2/lobby/chat` 需能解析出暱稱才會成功——首次無 `quick_guest_token` cookie 時 `guest_display_name` 必填，之後的訊息可省略、改用 cookie 內已儲存的 session（`quick_guest_token` 有效期內免重填）；缺暱稱或 `guest_job_class_id`/`guest_level` 驗證失敗（沿用 `EnsureQuickGuestProfile` 既有的 enum/範圍驗證，與標準隊伍訪客流程一致，ADR-0015）回 `400 NOTIFY_CHAT_GUEST_PROFILE_INVALID`，回應成功時會 `Set-Cookie: quick_guest_token`。訊息 sender 是否比照登入玩家顯示 `job_class_id`/`level`，只取決於該訪客的 quick-guest session **是否已有 `level`**（`1`-`200`，`0` 視為未設定）；`job_class_id` **不作為判斷依據**——`0`（`jobclass.Beginner`／「初心者」）是合法職業，不是「未設定」的哨兵值，一律照常顯示。等級未設定時一律顯示通用「遊客」（即使已提供職業）。直接呼叫 API 的殘缺 profile 仍依上述 server 規則顯示，不在本文件推論前端表單驗證。歷史訊息的 sender snapshot 在送出當下寫死，訪客事後修改角色資訊不回填舊訊息（沿用 ADR-0025 snapshot 慣例）。只讀（不發言）大廳聊天歷史與即時訊息不受此限制。詳見 ADR-0032。


## 投影、授權與 session 可靠性

- Durable notification insert／guest 或 deleted actor skip 與 outbox projection receipt 同 transaction；receipt 在使用者刪除通知後仍保留。Relay 收到明確 commit 成功才 XADD；真正 DB 錯誤保持 SQL outbox 未完成。Gateway 確認 receipt 後才本機送達、per-group marker 與 ACK；receipt 查詢失敗或不完整保留 PEL。DLQ 寫入失敗也不能 ACK 原事件。
- `character.updated` 的 processor 缺失或暫時失敗不得視為完成；embedded relay 與 split relay-worker 注入相同 source-aware processor。Gateway 不再執行共享投影，仍保留 party scope resolver。重試在 primary row lock 下讀目前角色資料，不回灌過期事件快照；延遲通知插入也先鎖定／讀取目前角色。
- 公開列表刷新只允許已驗證的 PUBLIC scope；GUILD 事件需有效 `guild_id` 並只路由該公會。缺失、矛盾或無法確認的 scope 一律 fail closed，不能回退到 `parties:global`。
- Guild / officer 訂閱授權讀 primary 的現行 membership / role。離會、降職、解散會撤銷受影響連線及已排隊的私密 frames，不能靠保留舊訂閱繼續讀取公會或公會隊伍事件。
- 每個 routed frame 在真正 socket write 前再次驗證現在的 room 權限，包含已 dequeue 但尚未寫出的訊息。Party chat 額外依現在的聊天 membership 授權，不能以公會成員可訂閱 party 更新、或 actor personal room 的權限取代聊天成員資格。離隊 / 被踢者不能保留舊訂閱讀新聊天；權威查詢失敗採 fail closed。
- DB-backed party 的聊天 membership 讀 primary party/slot，不能用可能刪除失敗的 Redis cache 授權；只有 Redis-authoritative runtime 隊伍可依當前 Redis roster。CLOSED / EXPIRED / DISBANDED 的聊天權限與 party capabilities 一致關閉。
- WebSocket 收到命令、送出 frame 以及每 5 秒 idle 檢查時均重新驗證 upgrade 時的 credentials。Access token 到期、session family 撤銷 / generation 改變或 guest session 失效時關閉連線；瀏覽器 cookie 改變不會更新既有連線，必須重連。
- Guest 驗證只讀既有 Redis hash 及正 TTL，不延長或復活 session。設定 / 清除 guest cookie 的回應帶 `X-Oneshort-Guest-Session: changed`，header 不含 token。
- Per-group delivery dedupe 保留 24 小時，不能當成 exactly-once 保證；共享投影完成依 SQL receipt，不依 Redis seen key。Stream retention 與 WS buffer 有界；重連後必須透過 REST 重取狀態，已 ACK 的舊遺失事件不會自動復原。

Migration/cutover、legacy 未完成 rows 與 retry failure matrix 見 [durable projection 決策](../durable-projection-review-2026-10-05.md)。無 gateway、stream trim 或 Redis delivery key 遺失不會撤銷已提交的 SQL receipt；Redis runtime 本身仍遵循既有 retention。

WS 訊息形狀見 [websocket-protocol.md](../websocket-protocol.md)；完整事件邊界見 [event_contract.md](../event_contract.md)。上述行為對應 `internal/notify/handler.go`、`hub.go`、`stream_consumer.go`、`notify_repository.go` 及 `reliability_regression_test.go`。
