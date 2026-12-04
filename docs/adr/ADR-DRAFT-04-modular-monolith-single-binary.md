# ADR-DRAFT-04：模組化單體、單一 binary、每模組一個 schema

- 狀態：草稿（決策第 2 點「固定 7 層子套件結構」已被 [ADR-DRAFT-14](ADR-DRAFT-14-flat-go-modules.md) 取代）
- 日期：2026-12-01
- 範圍：全系統

## 背景

舊系統有 9 個執行檔、4 種常駐角色（server、ws-gateway、relay-worker、system-worker），部分執行檔用 `nil` 依賴重組 usecase；3 個 `ENABLE_*` 開關的預設值依環境改變；4 份部署描述互相矛盾（CI 部署的不是加固版，k8s 範本照寫很可能起不來）。模組邊界靠慣例：guild 直接寫 `parties`、admin 重寫公會解散、auth 合併直接改 5 個模組的表，需要全域鎖順序文件避免死鎖。

## 決策

1. **單一 binary `oneshort`**，子指令決定角色：`api`（HTTP + WebSocket，可水平擴充）、`worker`（outbox 派送 + 排程，PostgreSQL advisory lock 選主）、`all`（兩者合一）、`migrate`、`seed`、`seed-catalog`、`import-legacy`。
2. **模組化單體**：8 個業務模組 + `platform` + `kernel`，固定的內部結構（`api.go`／`module`／`domain`／`app`／`store`／`httpapi`／`jobs`）與相依規則（見 framework/03），由 CI 架構檢查強制。
3. **每模組一個 PostgreSQL schema**：只有擁有者能寫；跨模組讀只能 JOIN 對方公開的 `*_v` view；跨模組寫只能呼叫對方公開介面（可傳入同一個交易）。
4. **組裝根唯一**：`internal/app/wiring.go`，兩階段（New → Wire）解決模組間雙向依賴，啟動前檢查沒有 nil。
5. **一份部署描述**：`deploy/compose.yaml`；換平台要寫 ADR 並取代，不並存。（Demo 用途的 Render 環境見 [ADR-DRAFT-08](ADR-DRAFT-08-deployment-environments.md)，不改變本條。）

## 考慮過的方案

| 方案 | 結論 |
|---|---|
| A. 維持多執行檔 + 開關 | 拒絕：組裝路徑多、設定組合多、部署描述分歧 |
| B. 微服務（party、guild、identity 分開部署） | 拒絕：目前規模不需要；跨服務交易（配對生成隊伍、帳號合併）會變成分散式一致性問題，正是要消除的複雜度 |
| C. 單一 binary 模組化單體（本決策） | 採納：程式碼邊界清楚、可單機部署也可拆 api／worker 擴充；跨模組仍可同交易 |
| D. 單一套件不分模組 | 拒絕：邊界只靠紀律，會重演舊系統的表格互寫 |

## 後果

**好處**
- 部署組合只有「all」或「api ×N + worker ×1～2」兩種。
- 組裝根集中掛載所有模組的路由，整合測試比對路由清單與 API 文件（[ADR-DRAFT-12](ADR-DRAFT-12-gin-handwritten-http.md)）。
- 資料所有權可由 CI 檢查，不靠記憶。

**代價**
- 模組間雙向呼叫需要兩階段組裝。
- 跨模組讀取要先發布 view，比直接 JOIN 多一步。
- 單一 binary 中任何模組的 panic 都可能影響同程序（以 recover 中介層與工作層級的 recover 緩解）。

## 驗證方式

- `scripts/archcheck` 在 CI 檢查套件相依與 SQL 跨 schema 引用。
- 組裝根整合測試：`all` 模式啟動、所有路由可達、worker 選主成功、第二個 worker 為熱備。

## 相關文件

- [design/01-system-architecture](../design/01-system-architecture.md)
- [framework/02-project-layout](../framework/02-project-layout.md)、[framework/03-module-anatomy](../framework/03-module-anatomy.md)
