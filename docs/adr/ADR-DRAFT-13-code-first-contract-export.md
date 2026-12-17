# ADR-DRAFT-13：改以 Go 程式碼為唯一來源，移除開發期 YAML 契約強一致性

- 狀態：部分取代（by [ADR-DRAFT-35](ADR-DRAFT-35-contract-export.md)：決策第 2 點移除回應 schema 驗證 `RequireMatchesContract` 的部分；其餘仍有效）
- 日期：2026-12-03
- 範圍：全 API、即時事件 payload 型別、測試工具、archcheck、CI、前端契約交接
- 取代：[ADR-DRAFT-12](ADR-DRAFT-12-gin-handwritten-http.md) 決策第 6 點（保留手寫 `api/openapi.yaml`、`api/events.yaml` 並由測試強制比對）與 [ADR-DRAFT-06](ADR-DRAFT-06-contract-first-openapi.md) 決策第 1、3 點的雙 YAML 維護方式
- 延伸：決策第 4、5 點的做法見 [ADR-DRAFT-35](ADR-DRAFT-35-contract-export.md)

## 背景

ADR-DRAFT-12 把 HTTP 層從 oapi-codegen 改回 Gin 手寫後，保留了手寫的 `api/openapi.yaml` 與 `api/events.yaml`，並加上 `RequireRoutesMatchDoc`、`RequireMatchesContract`、`TestPayloadsMatchEventsDoc`、`archcheck` 錯誤碼／列舉比對與 `redocly lint` 來強制程式碼與文件同步。

在單人開發且前端（`oneshort-frontend`）尚未開始重構的階段，每次調整路由、欄位或錯誤碼都必須同時修改 Go 程式與 YAML 文件並解決比對測試，造成額外維護阻力。前後端為獨立 repo，開發期不需要靠手寫 YAML 維持強一致性。

## 決策

1. **Go 程式碼為唯一來源（Code-first）**：移除手寫的 `api/openapi.yaml`、`api/events.yaml` 與 `redocly.yaml`，不再在開發期強制維護雙份來源。
2. **移除契約比對測試與工具依賴**：
   - 移除 `internal/testkit/contract.go`（`RequireRoutesMatchDoc`、`RequireMatchesContract`、`APIDoc`、`EventsDoc`）與 `internal/app` 的 `TestRoutesMatchAPIDoc`。
   - 依 YAGNI 原則，尚無呼叫端的 `internal/events`（含原本的 `events_test.go`）先移除，待 Phase 2 實作即時事件時再建立。
   - `scripts/archcheck` 移除錯誤碼與 YAML 的比對以及雙 YAML 列舉比對；保留錯誤碼格式（`<SCOPE>_<REASON>`）與宣告位置（`domain/errors.go`）檢查。
   - 移除 `github.com/getkin/kin-openapi` 依賴與 CI／Makefile 中的 `redocly lint`。
3. **保留結構化的 Go 宣告，供日後自動匯出**：
   - 各模組繼續以 `Routes()` 宣告 `[]httpx.Route{Method, Path, Access, Handler}`，request／response struct 維持明確的 `json`／`form`／`uri`／`binding` tag。
   - 即時事件繼續集中登記在 `internal/events` 的 `events.All`。
   - 錯誤碼繼續集中宣告在 `internal/platform/apperr/codes.go` 與各模組 `domain/errors.go`。
4. **前端串接時再由程式碼自動產生規格或 TypeScript 型別**：等後端階段完成、要與 `oneshort-frontend` 串接時，再透過讀取 Go 型別／反射的工具（例如 `tygo` 或自寫 reflect exporter）從 Go 程式碼直接產出規格或 `.d.ts`，避免手寫註解（`swaggo`）造成文件漂移。
5. **資安測試改由程式碼清單驅動**：原本規劃讀 `api/openapi.yaml` 的存取矩陣（`TestAccessMatrix`）與 IDOR 登記檢查，改為直接讀取組裝根的 `APIRoutes()` 清單；Schemathesis 等黑盒 OpenAPI 掃描留待產出規格後再執行。

## 考慮過的方案（含被拒理由）

| 方案 | 結論 |
|---|---|
| A. 先寫 Go 程式碼，接前端時再由程式碼自動產生規格／TS 型別（本決策） | 採納：單一來源、零雙邊維護阻力、保留所有執行期安全控制與結構化宣告 |
| B. 保留手寫 `api/*.yaml` 但關閉比對測試 | 拒絕：缺少自動檢查後，手寫文件容易過期且需要人工核對 |
| C. 維持現狀（手寫 Go + 手寫 YAML + 強一致性測試） | 拒絕：單人開發且前端尚未開工時維護成本過高 |

依安全性 > 維護性 > 效能比較：核心安全控制（`httpx.Route.Access` 必填、Origin／CORS、body 上限、`binding` 驗證、交易內 domain policy 授權）全在 Go 程式碼內，不因移除 YAML 而弱化；維護性上大幅降低單人開發阻力；效能無影響。

## 後果（好處／代價）

**好處**
- 改動路由、欄位、錯誤碼或即時事件只需改 Go 程式碼，開發迭代更快。
- 移除 `kin-openapi` 與 CI 的 Node／`redocly` 步驟，依賴與 CI 更精簡。
- 仍保有 `Routes()`、`events.All`、`apperr` 結構，日後自動匯出前端型別容易實作。

**代價**
- 開發過程中沒有隨時可用的 OpenAPI YAML；前端要串接前需先補上自動匯出腳本或工具。
- 少了 `RequireMatchesContract` 對回應 JSON schema 的自動化驗證，HTTP 測試改直接驗證狀態碼、header 與回應欄位（JSON 結構）。

## 驗證方式

- `make check`（`generate`、`golangci-lint`、`archcheck`、單元測試、整合測試）全部通過。
- `go.mod` 不再包含 `github.com/getkin/kin-openapi`。
- `archcheck` 仍會擋下非法錯誤碼格式與錯誤宣告放錯檔案。

## 相關文件

- [ADR-DRAFT-12](ADR-DRAFT-12-gin-handwritten-http.md)
- [ADR-DRAFT-06](ADR-DRAFT-06-contract-first-openapi.md)
- [ADR-DRAFT-11](ADR-DRAFT-11-security-testing-pipeline.md)
- [framework/05-api-conventions](../framework/05-api-conventions.md)
- [framework/12-security-testing](../framework/12-security-testing.md)
