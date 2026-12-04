# ADR-DRAFT-09：測試分兩層：介面層 fake 單元測試 + 真資料庫整合測試

- 狀態：已取代（by [ADR-DRAFT-14](ADR-DRAFT-14-flat-go-modules.md)；保留兩層測試建置標籤與禁止驅動層 mock）
- 日期：2026-12-02
- 範圍：全系統測試（framework/03、framework/08）

## 背景

原本的測試規範要求 app 用例只寫整合測試（真的 PostgreSQL），跨模組依賴也用真的模組。這讓日常開發每次跑用例測試都需要準備資料庫，回饋較慢。使用者在 2026-12-02 決定：日常開發要能快速跑不依賴資料庫的測試，CI 再跑完整整合測試。資料存取維持 sqlc，不改用 ORM。

## 決策

1. **單元測試**（`go test ./...`，不需要資料庫）：domain、kernel、platform 的純函式測試，加上 app 用例的業務分支測試。app 的 store、其他模組 API、`db.TxRunner`、`outbox.Writer`、`clock.Clock` 換成手寫 fake。
2. **整合測試**（`go test -race -tags integration ./...`）：真的 PostgreSQL、Redis（`internal/testkit`，以 `ONESHORT_TEST_POSTGRES_URL` 連線；CI 用 GitHub Actions service container，本機用 `make db-start`；不用 testcontainers，沒有 Docker 也能跑），負責成功路徑、並發、鎖、約束、交易隔離、即時管線。在 GitHub Actions 完整執行，合併前必須通過。
3. 以建置標籤 `integration` 區隔兩層，不另外使用 `-short`。
4. app 只透過 `app/ports` 套件定義的 `Store` 介面與讀取模型存取資料，**不 import store**；`store.Store` 實作 `ports.Store`，由 `module` 注入（依賴反轉）。
5. **仍禁止驅動層 mock**：sqlmock、miniredis、redismock。fake 一律手寫，不引入 gomock、mockery、`testify/mock`。

## 考慮過的方案

| 方案 | 結論 |
|---|---|
| A. 只寫整合測試（原規範） | 未採用：日常開發每次都要準備資料庫，回饋慢 |
| B. 介面層 fake 單元測試 + 整合測試（本決策） | 採納：日常快速回饋；資料庫行為仍由真資料庫保證 |
| C. 驅動層 mock（sqlmock、miniredis） | 拒絕：只驗證送出的 SQL 字串，測不到鎖、約束、交易隔離與 Redis 實際行為，SQL 一改測試就壞 |
| D. 用 mock 產生工具（gomock、mockery） | 拒絕：新增依賴，且測試容易綁死呼叫順序；手寫 fake 已足夠 |

## 後果

**好處**
- 日常開發不需要資料庫也能跑大部分測試。
- 業務分支（授權、驗證、狀態）可以用表格測試快速覆蓋。

**代價**
- 每個模組要維護一份 store fake，且 fake 的錯誤行為必須跟真的 store 一致。
- 多了 `app/ports` 一層；讀取模型從 store 移到 `app/ports`。
- 單元測試全綠不代表正確，鎖與並發問題只有整合測試抓得到；CI 必須同時跑兩層。

## 驗證方式

- `go test ./...` 在沒有資料庫的環境能跑完。
- CI 同時執行單元與整合測試，兩者都通過才能合併。

## 相關文件

- [framework/08 測試與品質關卡](../framework/08-testing-and-quality.md)
- [framework/03 模組內部結構](../framework/03-module-anatomy.md)
- [framework/01 技術選型](../framework/01-tech-stack.md)
