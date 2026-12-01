# WebSocket 協定 (WebSocket Protocol)

> 本檔為 OneShort **WebSocket 訊息格式與錯誤碼的權威來源**：列出 client↔server 的具體訊息 JSON 形狀、房間訂閱語意與 WS 錯誤碼。
> **事件的 rooms / recipients / durability 權威見 [`event_contract.md`](event_contract.md) Event Matrix；本檔只定義訊息的 JSON 形狀**，不列舉完整事件清單。
> **與 [data_flow.md](data_flow.md) 的分工**：data_flow.md 講事件流及模組協作；本檔描述 wire 訊息與訂閱。事件可靠性與保密邊界見 [event_contract.md](event_contract.md)，不依賴父 repo 文件才能理解目前 runtime。
> HTTP REST 端點的請求/回應形狀見自動產生的 [`docs/swagger.yaml`](swagger.yaml)；各模組商業規則見 [`docs/specs/`](specs/)；HTTP 錯誤碼常數見 `pkg/apierror/error.go`。

---

## 連線端點

`wss://api.example.com/ws`

Upgrade 時優先讀 access-token cookie，其次讀 `Authorization: Bearer ...` 並驗證 JWT。沒有有效 actor 身份時可使用有效 `quick_guest_token`；兩者皆無則以匿名 guest 連線，因此 `/ws` 不要求所有訪客先登入。建立連線後 server 自動加入 `public:broadcast` 與目前 identity 的 personal room（`actor:{id}`），並主動送出 `auth_success`。

Quick guest 的 UUID 由 session 對應，仍使用 `actor:` 前綴；匿名 guest 的 UUID 是全零值，並不代表有持久化 actor 帳號。`auth_success` 表示已建立目前身份的連線，不能單凭此事件判斷使用者已登入。

身份在 upgrade 時固定。Server 在每個 inbound command、outbound frame 與每 5 秒 idle 檢查時重驗原 credentials；到期、撤銷、session family / generation 改變或 guest 失效均關閉連線。登入、登出、切換身份或 guest-cookie 變動後，client 必須重連，不能靠發送 auth 訊息替換舊連線身份。Guest cookie 變動回應含 `X-Oneshort-Guest-Session: changed`，不傳出 token。

Room 授權不只在 subscribe 時驗證：server 為 queued frames 保留內部 routing metadata，在真正 write 前重查目前權限。Party chat 還需目前有效的聊天 membership，包含送到 actor personal room 的 quick-party mirror；能看公會 party 更新不代表能讀該隊伍聊天。被踢 / 離隊 / 關閉後，未送出的私密 chat 不會因舊 subscription 而繼續送達。此 metadata 不改變 wire envelope；暫時儲存查詢錯誤 fail closed，重新連線後由 REST 取回可見狀態。

---

## 訊息格式（客戶端 → 伺服器）

```json
// 訂閱房間
{ "action": "subscribe", "room_id": "actor:uuid" }
{ "action": "subscribe", "room_id": "party:uuid" }
{ "action": "subscribe", "room_id": "parties:global" }
{ "action": "subscribe", "room_id": "lobby:chat" }
{ "action": "subscribe", "room_id": "guild:uuid" }
{ "action": "subscribe", "room_id": "guild:uuid:officers" }

// 取消訂閱
{ "action": "unsubscribe", "room_id": "party:uuid" }

// 發送聊天
{ "action": "chat", "room_id": "party:uuid", "content": "文字內容" }
{ "action": "chat", "room_id": "lobby:chat", "content": "文字內容" }
```

---

沒有 client `auth` action；未知 action 會略過。公會聊天發送使用 HTTP `POST /api/v2/guilds/:id/chat`，不由這個 WS `chat` action 處理。

## 訊息格式（伺服器 → 客戶端）

```json
// 認證成功
{
  "type": "auth_success",
  "actor_id": "actor_uuid",
  "payload": {
    "kind": "actor",
    "id": "actor_uuid",
    "room_id": "actor:actor_uuid"
  }
}

// 事件通知（僅為格式示意：所有 domain 事件共用 { type, room_id, payload, timestamp } 信封，
// payload 欄位依事件而異；完整事件清單與各事件的 rooms/recipients 見 event_contract.md Event Matrix）
{
  "type": "party.created",
  "room_id": "parties:global",
  "payload": {
    "party_id": "uuid",
    "party_name": "新隊伍",
    "target_name": "火龍團",
    "type": "GROUP",
    "status": "RECRUITING",
    "visibility": "PUBLIC"
  },
  "timestamp": "2026-04-16T03:00:00Z"
}

// guide 狀態同步（payload 帶巢狀 widget state 與 revision，形狀與一般事件不同）
{
  "type": "party.guide_state.updated",
  "room_id": "party:uuid",
  "payload": {
    "party_id": "uuid",
    "widget_id": "cnt-1",
    "state": { "v": 1, "total": 3 },
    "revision": 5,
    "updated_by": "actor-uuid",
    "updated_at": "2026-07-04T03:00:00Z"
  },
  "timestamp": "2026-07-04T03:00:00Z"
}

// 閒置警告（payload 帶 role / warning_stage 控制欄位；warning_stage="initial" 時
// 沒有 close_in_minutes 欄位、idle_period 為 "1 hour"）
{
  "type": "party.idle_warning",
  "room_id": "actor:uuid",
  "payload": {
    "party_id": "uuid",
    "party_name": "深淵遠征隊",
    "title": "深淵遠征隊",
    "role": "member",
    "idle_period": "1 hour 55 minutes",
    "warning_stage": "final",
    "close_in_minutes": 5
  },
  "timestamp": "2026-04-15T08:55:00Z"
}

// 聊天訊息
{
  "type": "chat",
  "room_id": "party:uuid",
  "payload": {
    "party_id": "uuid",
    "sender": {
      "kind": "actor",
      "id": "character_uuid",
      "display_name": "快速玩家",
      "character_code": "ABC1234",
      "job_class_id": 1,
      "level": 200
    },
    "content": "Hello!"
  },
  "timestamp": "2026-04-15T12:00:00Z"
}

// 在線人數
{
  "type": "system.online_count",
  "room_id": "public:broadcast",
  "payload": { "count": 42 },
  "timestamp": "2026-04-15T12:00:00Z"
}

// 錯誤訊息（訂閱被拒 / 聊天頻率限制）
{
  "type": "error",
  "code": "NOTIFY_WS_UNAUTHORIZED_ROOM",
  "message": "unauthorized to subscribe to this room"
}

{
  "type": "error",
  "code": "NOTIFY_CHAT_RATE_LIMITED",
  "message": "lobby chat rate limited",
  "retry_after_ms": 4200
}

{
  "type": "error",
  "code": "NOTIFY_CHAT_TOO_LONG",
  "message": "message too long (max 2000 characters)"
}
```

---

## 房間訂閱語意

`auth_success` 後 `public:broadcast` 與目前 identity 的 personal room 已自動訂閱，client 不必再訂閱 personal room。依頁面需要另外訂閱 `parties:global` / `lobby:chat`，並在 reconnect 後重送仍需要的 party / guild room 訂閱。

- 只能訂閱自己的 personal room；其他 actor room 或未知房間格式被拒絕。
- 公開一般隊伍的 `party:{id}` room 要求現有成員；quick party 要求可讀 / 可發聊天的 capability，visitor / pending 身份不通過。
- 公會隊伍的 party room 要求有效公會 scope 與目前會員；`guild:{id}` 要求目前會員，`:officers` 要求 LEADER / OFFICER。授權查 primary，公會 metadata 缺失或矛盾時 fail closed。
- 離會 / 解散或降職後會撤銷受影響的私密訂閱，並關閉相關連線以丟棄已排隊的 frames；重連後重新授權。
- 公會 party 的 list refresh 只進 `guild:{id}`，絕不廣播到公開 `parties:global`。

快速隊伍聊天仍以 `party:{partyId}` 作為房內主事件；後端會另外把同一個 `chat` payload 鏡射到可讀取聊天的 quick participant personal room，用於房外 toast，不會重複寫入聊天歷史。可讀取聊天的 quick participant 僅包含隊長與已加入的隊員，不包含 visitor 或 pending guest。

---

## WebSocket 錯誤訊息（`type: "error"`）

- `NOTIFY_WS_UNAUTHORIZED_ROOM` — 嘗試訂閱無權限的房間（非隊伍成員 / 非公會成員 / 未知房間格式）。
- `NOTIFY_CHAT_RATE_LIMITED` — 大廳聊天頻率限制（未登入者 10 秒 1 則，登入者 5 秒 1 則），附 `retry_after_ms`。
- `NOTIFY_CHAT_TOO_LONG` — 聊天內容超過長度限制。Runtime 對 trim 後內容以 Unicode 字元數（`utf8.RuneCountInString`）計算，上限 2000 字元（中文、emoji 各算 1 字元）；`POST /api/v2/lobby/chat` 的 HTTP 端點上限較嚴，為 500 字元。位元組上限另由 WebSocket read limit（單一 frame 8 KiB）與 HTTP body limit（1 MiB）把關，2000 個 4-byte 字元約 8000 bytes 加上 JSON 封包仍在 8 KiB 內。
- 內容為空（`errChatMessageEmpty`）或訊息寫入失敗（`errChatPersistFailed`）時，伺服器僅記錄 log 並靜默略過，不會回傳 `type: "error"` 訊息。
- 登入 actor 的連線數超過上限時，upgrade 請求本身會回 HTTP `429`（`{ "code": "RATE_002", "message": "WebSocket 連線數已達上限" }`，`apierror.CodeWSConnectionLimit`），而非透過已建立連線的 `type: "error"` 訊息。


## 重連與交付限制

`schema_version` / `outbox_id` 是 Redis stream / outbox transport 欄位，不是上述 WS client 必須送出的欄位。Domain payload 隨事件不同，應以 producer 與 [事件矩陣](event_contract.md) 對照；範例不是所有事件共用的必填欄位清單。

WS send buffer 與 stream retention 都有界，沒有 client ACK / replay 游標協定；慢連線可能漏掉 invalidation。重連後以 REST 重取可見隊伍、通知與聊天歷史，不把 WS 當成完整持久化歷史。`auth_success` 與 error 控制訊息短暫等待 send buffer，仍無法排入時會結束連線。

來源：`internal/notify/handler.go`（`HandleWebSocket`、`authorizeRoomSubscription`、`webSocketSessionValidator`）、`hub.go`、`stream_consumer.go`；party capability 與 guild membership 仍以各模組 usecase 為準。
