# ADR-DRAFT-14：業務模組改為 Go 扁平套件結構、輕量讀寫分離與真資料庫用例測試

- 狀態：草稿
- 日期：2026-12-04
- 範圍：全系統（業務模組內部結構、`internal/app`、`internal/platform/config`、`scripts/archcheck`、測試策略）
- 取代：
  - 部分取代 [ADR-DRAFT-04](ADR-DRAFT-04-modular-monolith-single-binary.md) 決策第 2 點（強制固定 7 層子套件結構）
  - 取代 [ADR-DRAFT-09](ADR-DRAFT-09-two-tier-testing.md) 中「以 `app/ports` 與假 store 做用例單元測試」的決定（保留兩層測試標籤與禁止驅動層 mock）
  - 部分取代 [ADR-DRAFT-12](ADR-DRAFT-12-gin-handwritten-http.md) 中「Gin 僅限 `httpapi` 子套件」的套件邊界限制

## 背景

Phase 0 完成第一個參考模組 `internal/catalog` 後，實際檢視原始碼發現強制套用 7 層子套件（`api.go`、`module/`、`domain/`、`app/`、`app/ports/`、`store/`、`httpapi/`）在 Go 中產生了明顯的過度拆分與淺層轉手問題：

1. **重複型別與多層搬運**：僅有 3 張唯讀參照表的 `catalog` 被拆成 8 個 package、15 個檔案；同一資料結構（如 `Map`、`RaidTarget`）被複製成 4–5 套幾乎相同的 struct，跨模組查詢與列表 API 經過多層 1:1 透傳。
2. **驗證重複與死碼**：因強制禁止 `httpapi` 參考 `domain` 值型別，導致 `binding:"oneof=..."` 與 `domain.Parse*` 重複定義業務列舉，HTTP 路徑甚至打不到 `domain` 錯誤碼。
3. **假性解耦的 `app/ports`**：`ports.Store` 每個方法簽名仍綁定 `db.Querier`／`db.Tx`（進而暴露 `pgx` 型別），卻迫使每個模組維護獨立子套件與 `fakeStore`，而本專案已有毫秒級的真實 PostgreSQL 模板資料庫（`testkit.NewDB`）。
4. **CLI 與設定耦合**：`migrate`、`seed-catalog` 與伺服器共用同一套全域 `config.Load()`，導致純資料庫指令被迫設定 `REDIS_URL` 等無關環境變數。

由於 `catalog` 是後續 7 個模組的參考範本，在進入 Phase 1 前先收斂模組結構，避免把過度拆分的樣板複製 8 份。

## 決策

1. **Go 扁平模組（預設 1 模組 = 1 package + `sqlcgen/`）**
   - 每個業務模組（`internal/<模組>`）預設為單一 Go package，直接利用 Go 的匯出／不匯出（exported／unexported）規則做封裝，不再強制拆出 `module/`、`domain/`、`app/`、`app/ports/`、`store/`、`httpapi/`、`jobs/`。
   - 依複雜度分檔：簡單模組（如 `catalog`）以 `catalog.go`、`http.go`、`seed.go`、`errors.go` 即可；複雜模組（如 `party`、`guild`）依職責分檔（`party.go`、`domain.go`、`policy.go`、`store.go`、`http.go`、`jobs.go`、依功能群組的用例檔），不強制「一個用例一個檔案」。
   - 若同套件直接修改欄位會繞過必須強制維護的聚合不變量，必須拆出 `internal/<模組>/domain/` 子套件。

2. **跨模組溝通改用消費端小介面或單向呼叫**
   - 移除強制性的 `api.go` + `module/api_impl.go` 轉接儀式。
   - 單向依賴可直接依賴對方模組的匯出方法與型別，或由消費端在自己套件內宣告只包含所需方法的小介面，由組裝根（`internal/app`）注入。
   - 雙向依賴（例如 `party` ↔ `guild`）一律由消費端各自定義小介面，由組裝根兩階段接線，另須核對簽章與型別相依，必要時由組裝根轉接以避免 import cycle。
   - 跨模組仍然嚴禁 import 對方的 `sqlcgen/`；SQL 跨 schema 讀取仍然只能透過對方公開的 `*_v` view。

3. **輕量讀寫分離（Query 不繞領域模型）**
   - **寫入用例（Command）** 維持核心不變量流程：單一 PostgreSQL 交易 → 依全域順序上鎖 → 重讀驗證 → domain policy 授權 → 領域運算 → store 寫入 → outbox／通知。
   - **查詢用例（Query）** 與跨模組唯讀查詢直接以 `sqlcgen` 讀出並轉換成輸出結構，不強行經過領域聚合或重複轉手多層 View／DTO。

4. **驗證單一來源**
   - HTTP 請求綁定（`httpx.BindJSON`／`BindQuery`／`BindURI`）只驗證傳輸格式（JSON 型別、必填、長度上限、基本格式）。
   - 業務列舉與領域值的合法性統一由型別自身的 `Parse`／`Valid` 驗證，不在 `binding:"oneof=..."` 重複寫死業務列舉值。

5. **測試策略調整：純邏輯單元測試 + 真資料庫用例整合測試**
   - **單元測試（`go test ./...`，不需資料庫）**：測純業務規則（聚合不變量、狀態機、policy、`Validate`）、`kernel`、`platform` 與外部服務轉接。
   - **整合測試（`go test -race -tags integration ./...`，真 PostgreSQL／Redis）**：透過 `testkit.NewDB` 與 `testkit.NewRedis` 直接測試用例、交易、鎖、約束、並發與 HTTP 端點。
   - **不為資料存取建立 `app/ports` 與 `fakeStore`**；預設使用具體型別。需要縮小消費端依賴、控制相依方向、隔離外部服務或替換不可控行為時，由消費端定義最小介面，不以實作數量為門檻。
   - 仍維持禁止驅動層 mock（sqlmock、miniredis、redismock）與禁止 mock 產生工具。

6. **CLI 設定按模式載入、外部格式讀取歸位**
   - `internal/platform/config` 區分純資料庫設定（供 `migrate`、`seed-catalog`）與完整服務設定（供 `api`、`worker`、`all`），避免維運子指令被迫填寫無關連線字串或機密。
   - 檔案系統讀取與 JSON 解析（如 `seed-catalog` 讀取 `db/catalog/*.json`）留在 CLI／資料來源邊界，模組只接收已解析的資料。
   - Phase 1 接上 `identity` 後，`httpx.Mount`（`MountOptions.Resolver`）在啟動期要求非 nil `principal.Resolver`，不靜默降級成匿名。

7. **公開能力、交易與錯誤歸屬**
   - 組裝方法限組裝根使用。跨模組只呼叫已登記的業務能力。純計算優先用普通函式或值型別方法，依賴協調留給 Module。
   - 寫入與上鎖方法要求交易參數。這能阻止誤傳 Pool，但 Querier 仍能寫入。只有兩種交易入口並存才需要 InTx 命名。最外層提交成功才回傳結果，失敗回傳零值與錯誤。
   - 單一模組錯誤檔方便查找，但會迫使領域套件承擔用例協調錯誤。改由各套件依責任集中宣告，沿用 apperr，傳輸格式交給 httpx。代價是需跨套件檢查重碼。

8. **`scripts/archcheck` 聚焦確定性架構邊界**
   - 保留維護成本低、判斷條件明確且結果可重現的靜態檢查：跨模組不得 import 對方 `sqlcgen/`；業務模組內若有 `domain/` 子套件須維持純淨（不碰 HTTP／DB／其他模組）；檔案級 Gin 限制（業務模組中僅 `http*.go` 可 import Gin）；SQL 跨 schema 只能讀 `*_v` view；`platform/*` 不得 import 業務模組；`kernel/*` 與 `events` 維持純淨；`testkit` 僅限測試；錯誤碼格式 `<SCOPE>_<REASON>` 且各業務套件至多一份 `errors.go`，同模組禁止重碼；migration 檔名、Up／Down 與具名約束。
   - 移除針對 7 層子套件（`app/ports`、`httpapi`、`store`、`module`）的細碎內部相依限制；同套件內的寫入／查詢／交易邊界由 `db.Querier` vs `db.Tx` 型別系統、整合測試與 code review 共同把關，不自製高維護成本的跨函式型別分析器。
   - 遷移程式碼時一併更新 `.golangci.yml` 的 `forbidigo`（`time.Now` 路徑規則），避免拿掉 `app/` 目錄後規則靜默失效。

### 採用條件與取捨

以修改一個顯示欄位和一條業務規則所需的變更範圍判斷內聚性。簡單查詢可合併重複投影，獨立對外契約保留轉換。複雜寫入由用例協調，policy 判斷資格，聚合保護狀態。若主套件可以繞過必要轉換，必須以獨立 domain 套件限制存取。具體判準見 [framework/03 §1.2](../framework/03-module-anatomy.md)。

單一套件會失去部分編譯期限制。遷移前後都要依 [framework/08 §5](../framework/08-testing-and-quality.md) 核對實際檢查範圍。下表的效能影響尚未量測。

## 考慮過的方案

| 方案 | 安全性 | 維護性 | 效能 | 結論 |
|---|---|---|---|---|
| A. 維持現有 7 層子套件架構 | 高（編譯期硬隔） | 低（樣板與搬運碼多、驗證重複、單欄位改 5–6 檔） | 保留中間配置 | 拒絕：在 Go 中過度設計，8 個模組會放大維護成本 |
| B. 折衷版（留多層目錄，只刪 `app/ports` 與豁免簡單模組） | 高 | 中（兩套結構並存，仍需維護複雜 `archcheck` 與部分重複型別） | 視保留的轉換而定 | 拒絕：規則分叉增加心智負擔，未根治多套件轉手 |
| C. Go 扁平模組 + 輕量讀寫分離 + 真 DB 用例測試（本決策） | 保留交易、授權及 schema 規則，同套件越界需另行檢查 | 高（高內聚、少樣板、驗證單一來源、符合 Go 慣例） | 待量測（可減少中間轉換） | 採納 |

## 後果

**好處**
- 每個模組的檔案數、套件數與重複型別大幅減少，閱讀與修改都集中在同一個模組目錄內。
- 簡單模組（`catalog`、`stats`）與複雜模組（`party`、`guild`）都能以最自然的比例成長，不再為了配合樣板寫空殼層。
- 驗證邏輯與錯誤碼只有單一真相來源，消除不可達錯誤碼。
- 整合測試直接覆蓋真實 SQL、約束與交易，省去維護與同步 8 份 `fakeStore` 的成本。
- `migrate` 與 `seed-catalog` 不再被迫注入無關的 Redis／監控環境變數。

**代價**
- 模組內部不再由 Go package import 規則硬性阻止 `http.go` 直接呼叫 `sqlcgen`（寫入路徑必須靠團隊紀律與 code review 維持「寫入一律走用例交易」；依 [framework/03 §1.1](../framework/03-module-anatomy.md#11-同套件的職責與檢查方式) 分配編譯器、靜態檢查與人工審查責任，尚未實作的檢查由人工補查）。
- 寫入用例的測試依賴本機或 CI 的 PostgreSQL，日常跑完整用例測試需先啟動本機資料庫（純業務規則仍由 `go test ./...` 無資料庫秒跑）。
- 現有的 `internal/catalog`、`internal/app`、`internal/platform/config` 與 `scripts/archcheck` 需進行一次重構對齊。

## 驗證方式

- 文件同步完成後，於後續架構調整 PR 重構 `internal/catalog`、`internal/platform/config`、`internal/app` 與 `scripts/archcheck`，並確認 `make check`（`generate`、`lint`、`archcheck`、`test`、`test-integration`）全數通過。

## 相關文件

- [AGENTS.md](../../AGENTS.md)
- [framework/02-project-layout](../framework/02-project-layout.md)
- [framework/03-module-anatomy](../framework/03-module-anatomy.md)
- [framework/05-api-conventions](../framework/05-api-conventions.md)
- [framework/08-testing-and-quality](../framework/08-testing-and-quality.md)
- [framework/09-operations](../framework/09-operations.md)
- [framework/13-conventions](../framework/13-conventions.md)
- [framework/14-reference-index](../framework/14-reference-index.md)
