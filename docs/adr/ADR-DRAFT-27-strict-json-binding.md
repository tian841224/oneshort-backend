---
description: 需要精確欄位名與完整 JSON 驗證的寫入路由如何使用 BindStrictJSON
covers:
  - internal/platform/httpx/bind.go
  - internal/platform/httpx/httpx_test.go
  - internal/moderation/http.go
  - internal/app/moderation_content_integration_test.go
---

# ADR-DRAFT-27　公告與跑馬燈寫入採用完整請求的嚴格 JSON 驗證

- 狀態　草稿。公告與跑馬燈的寫入路由已由 [ADR-DRAFT-47](ADR-DRAFT-47-remove-admin.md) 移除，`BindStrictJSON` 仍用於問題回報、角色與公會等寫入。補充 [ADR-DRAFT-12](ADR-DRAFT-12-gin-handwritten-http.md) 的請求解析方式
- 日期　2026-12-15
- 範圍　platform/httpx、moderation

## 背景

公告預設上架。若同一請求同時包含 `"active":false` 與 `"Active":true`，寬鬆的欄位比對可能公開草稿。只在請求結構的 `UnmarshalJSON` 方法驗證時，`{"content":"草稿"} {"active":false}` 也會只解析第一個物件。另須避免把無效文字替換後寫入。

## 決策

在 `platform/httpx` 增加 `BindStrictJSON`，由公告與跑馬燈接收 JSON 的四個寫入路由明確選用。沿用媒體類型檢查、body 大小限制、Gin 的 `binding` tag、PATCH 三態欄位及統一錯誤回應。使用 Go 標準庫 `encoding/json/v2.UnmarshalRead` 搭配 `RejectUnknownMembers(true)`，驗證完整請求只含單一 JSON 值。其他路由繼續使用原有解析方式。

## 考慮過的方案（含被拒理由）

| 做法 | 安全性 | 維護性 | 效能 |
|---|---|---|---|
| 在各個請求結構自行解碼 | 看不到第一個 JSON 值之後的內容，無法拒絕第二個物件 | 每種請求都要維護額外解析方法 | 重複解析第一個值 |
| 全面更換既有 `BindJSON` | 影響其他端點目前接受的請求格式，既有契約可能改變 | 需要逐一核對所有客戶端和自訂解碼器 | 所有端點都要讀到請求結尾 |
| 新增可選的嚴格解析（採用） | 檢查完整請求，拒絕未知或重複欄位、無效編碼及多餘資料 | 共用驗證和錯誤處理，個別路由明確選用 | 只有選用的路由需要讀到結尾，沿用既有大小限制 |

## 後果（好處／代價）

不新增外部套件。路由需明確選定適用的解析方式。嚴格解析失敗不進入寫入用例，未知欄位不回顯輸入的鍵名。

## 驗證方式

- 檢查重複鍵、跳脫後重複的鍵、欄位大小寫、無效 UTF-8、不完整的 Unicode 代理對、兩份 JSON 與尾端非空白資料。拒絕後驗證資料和 outbox 不變。
- 驗證 `Content-Type`、已知欄位的驗證錯誤、未知長度請求超過限制時回 413，以及原本的 `BindJSON` 行為。

## 相關文件

- [API 慣例](../framework/05-api-conventions.md)
- [公告與跑馬燈](../design/07-api-surface.md#moderation)
