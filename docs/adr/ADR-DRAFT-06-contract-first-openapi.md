# ADR-DRAFT-06：OpenAPI 契約優先與 problem+json

- 狀態：部分取代（by [ADR-DRAFT-12](ADR-DRAFT-12-gin-handwritten-http.md) 與 [ADR-DRAFT-13](ADR-DRAFT-13-code-first-contract-export.md)：僅 problem+json 錯誤格式、錯誤碼與四級存取等級規則仍有效）
- 日期：2026-12-01
- 範圍：全 API、即時事件、前端整合

## 背景

舊系統以 swag 註解產生 Swagger：152 個已掛載 operation 中有 16 個不在 Swagger；說明文字殘留舊路徑；文件需人工 grep 同步（曾發生路由前綴改版一個月才發現 400 多處文件錯誤）。錯誤格式各模組不一，部分內部錯誤字串曾外洩。前端型別手寫。

## 決策

1. **兩份契約檔是唯一來源**（OpenAPI 3.0.3）：`api/openapi.yaml`（HTTP）、`api/events.yaml`（即時事件 payload）。
2. **後端由契約產生**：oapi-codegen 產生 `internal/apigen`（models + strict server 介面）與 `internal/eventgen`；組合 handler struct 必須實作完整介面，少一個 operation 就編譯失敗。
3. **前端由同一契約產生** TypeScript 型別與 client。
4. **請求驗證**：中介層依契約驗證所有請求。
5. **宣告式存取等級**：每個 operation 標示 `x-access`（public／session／member／admin），選填 `x-rate-limit`；中介層統一檢查。
6. **錯誤格式**：RFC 9457 problem+json，固定 `code`；錯誤碼在契約中以 `ErrorCode` enum 登記。非 `apperr` 的錯誤一律回 `SYSTEM_INTERNAL_ERROR`，內部訊息只進日誌。
7. 選 3.0.3 而非 3.1：oapi-codegen 對 3.1 支援不完整。

## 考慮過的方案

| 方案 | 結論 |
|---|---|
| A. 程式碼優先（註解產生文件） | 拒絕：舊系統已證明會漂移 |
| B. 手寫 handler + 手寫文件 + 契約測試比對 | 拒絕：仍有兩個來源 |
| C. gRPC／Connect + protobuf | 拒絕：瀏覽器端需要額外 gateway；團隊與前端都以 REST/JSON 為主 |
| D. OpenAPI 契約優先（本決策） | 採納 |

## 後果

**好處**
- 文件、後端、前端三者不可能不一致；改契約即產生編譯錯誤指出要改的地方。
- 錯誤處理一致、前端可依 `code` 判斷。

**代價**
- 改 API 必須先改 YAML；契約檔會很大（以 `$ref` 拆分為 `api/paths/*.yaml`、`api/schemas/*.yaml` 並用 redocly bundle）。
- 受限於 oapi-codegen 支援的 OpenAPI 功能（避免 `oneOf` 深層巢狀等）。

## 驗證方式

- CI：`redocly lint`、產生碼無差異、編譯。
- 測試模式下中介層驗證回應符合契約。

## 相關文件

- [framework/05-api-conventions](../framework/05-api-conventions.md)
- [design/07-api-surface](../design/07-api-surface.md)
