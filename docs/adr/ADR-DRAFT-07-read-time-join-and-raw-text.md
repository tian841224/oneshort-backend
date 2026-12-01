# ADR-DRAFT-07：不複製角色資料、純文字原樣儲存

- 狀態：草稿
- 日期：2026-12-01
- 範圍：全系統（identity、party、guild、messaging）

## 背景

**角色資料複製**：舊系統把角色名稱、代碼、職業、等級複製到 8 個地方（Redis 隊伍快照的席位、Redis 申請清單、聊天 sender、通知 JSON、JWT claims、公會聊天、配對草案、事件 payload），靠 `character.updated` 兩階段 projector 回頭修補；其中大廳聊天、公會聊天、配對草案沒有修補，會顯示舊資料。

**文字跳脫**：舊系統寫入時對純文字做 HTML entity 跳脫後儲存，導致：長度要在跳脫前計算、欄位要放大 5 倍（migration 0052）、目標名稱比對要先反跳脫、回應是跳脫後的字串、前端要解碼。

## 決策

1. **讀時 join**：任何需要角色顯示資料的地方只存 `character_id`，讀取時 JOIN `identity.character_profiles_v`。不再有角色投影事件與 projector。
2. **允許的快照**：只有「事件發生當下的事實」可以存快照，例如事件 payload（不可變）、配對草案中 planner 當時的輸入（生成時一律以最新資料重新驗證）。
3. **純文字原樣儲存**：trim 後原樣存入，長度以字元數驗證，資料庫 `CHECK (char_length(col) <= N)`，N 就是業務上限；回應原樣輸出；前端一律以文字方式渲染（React 預設行為），不得用 `dangerouslySetInnerHTML` 顯示純文字欄位。
4. **富文字**：欄位名以 `_html` 結尾（公會描述、公會公告本文、公會聊天、攻略 HTML 區塊），寫入時以 bluemonday 白名單清洗後儲存，前端可以 HTML 渲染。公會聊天保留 HTML 是使用者確認的決定（2026-12-01，同舊系統）；隊伍與大廳聊天是純文字。

## 考慮過的方案

| 方案 | 結論 |
|---|---|
| A. 維持複製 + projector | 拒絕：投影本身是複雜度與 bug 來源，且已有遺漏 |
| B. 複製 + 資料庫 trigger 同步 | 拒絕：業務邏輯散在 trigger，難測試 |
| C. 讀時 join（本決策） | 採納：單一來源，自動最新；查詢多一個 JOIN，成本可忽略 |
| D. 寫入跳脫（舊） | 拒絕：跳脫是輸出層的責任；寫入跳脫造成長度、比對、雙重編碼問題 |

## 後果

**好處**
- 刪除角色 projector、兩階段 journal、Redis 補丁 Lua、欄位放大 migration、反跳脫比對。
- 改名、升級後所有畫面立即一致。

**代價**
- 列表查詢要 JOIN view；需在 `characters(id)` 主鍵上（已有）且 view 保持簡單。
- 前端必須移除對舊 API 跳脫字串的解碼邏輯（列入 design/08 刻意變更 C10）。
- 資料搬遷時要對所有純文字欄位反跳脫。

## 驗證方式

- 整合：改角色名後，隊伍詳情、申請列表、聊天、通知列表都顯示新名稱。
- 單元：長度以字元數計（含 emoji、中日文）；`<script>` 等內容原樣存取且不被執行（前端 E2E）。

## 相關文件

- [design/02 §7](../design/02-identity-and-session.md#7-角色)
- [framework/07 §3](../framework/07-security.md#3-輸入處理)
