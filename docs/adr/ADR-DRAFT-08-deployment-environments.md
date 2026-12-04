# ADR-DRAFT-08：Demo 與正式環境的部署平台

- 狀態：草稿
- 日期：2026-12-02
- 範圍：部署、設定（不影響程式碼與模組邊界）

## 背景

[ADR-DRAFT-04](ADR-DRAFT-04-modular-monolith-single-binary.md) 決定只維護一份正式部署描述（`deploy/compose.yaml`），且舊系統的 Render 示範部署不延續。使用者在 2026-12-02 規劃了兩個環境：一個免費的 Demo 環境（Vercel + Render + Supabase 免費專案），以及正式環境（Vercel + AWS EC2 + Supabase）。Demo 環境需要在不違反「單一正式部署描述」的前提下存在。

## 決策

1. **兩個環境，同一個 image**：Demo 與正式環境跑同一個 `oneshort` image，差異只在 `APP_ENV` 選到的環境設定（見 framework/09 §1）與各環境的機密。
2. **Demo 環境（免費）**：前端 Vercel；後端 Render 免費 Web Service（`oneshort all` ×1）；PostgreSQL 用 Supabase 免費專案（不用 Render 免費 Postgres，因其建立 30 天後到期）；Redis 用 Render 免費 Key Value。資料可拋棄、不承諾可用性。
3. **正式環境**：前端 Vercel；後端與 Redis 在 AWS EC2，以 `deploy/compose.yaml` 部署；PostgreSQL 用 Supabase（compose 不含資料庫）。
4. **`deploy/compose.yaml` 仍是唯一的正式部署描述**。Demo 的 Render 設定只描述 Demo，不得被當作正式部署，也不得與 compose 互相矛盾。本條修正 ADR-DRAFT-04 第 5 點「舊系統的 Render 示範部署不延續」的範圍：不延續的是舊系統的部署描述，Demo 用途的 Render 環境允許存在。
5. **Supabase 不使用 transaction pooler**（Demo 與正式都一樣）：worker 以 session 層級 advisory lock 選主，必須使用 session pooler 或直接連線。連線數以 pool size 為上限做預算（framework/10 §3.3）。
6. **自訂網域、前後端同站**（2026-12-02 Tian 確認）：兩個環境的前後端都放在 Tian 自有網域的子網域下（網域 `tian1224.com`，2026-12-03 改為 `oneshort-` 前綴：Demo `oneshort-demo.`／`oneshort-demo-api.`，正式 `oneshort.`／`oneshort-api.`），session cookie 用 `SameSite=Lax`、host-only。原因：`vercel.app` 與 `onrender.com` 不同 site，Safari／iOS 會封鎖第三方 cookie，登入與 WebSocket 都會失效（framework/10 §5）。

7. **Demo 由 CI 部署**（2026-12-03 Tian 決定）：獨立的 `demo` 分支，合併進 `demo` 後由 GitHub Actions 先對 Supabase 跑 `migrate up`，再用 Render deploy hook 部署該 commit（Render Auto-Deploy 關閉）。原因：Render 免費方案不能跑一次性工作或 shell，而 `/readyz` 要求資料庫版本與程式一致，migration 必須在上線前從外部執行。Demo 的 Render 服務以 Dashboard 手動設定，不寫 Blueprint（framework/10 §2.5）。

細節與限制見 [framework/10 部署環境規劃](../framework/10-deployment-environments.md)。

## 考慮過的方案

| 方案 | 結論 |
|---|---|
| A. Demo 與正式都用 EC2 + compose | 未採用：Demo 需要零成本 |
| B. Demo 後端用 Render 免費方案、DB 用 Supabase 免費專案，正式用 EC2 + Supabase（本決策） | 採納：Demo 免費；兩個環境的資料庫都是 Supabase，連線設定一致；正式環境仍以 compose 為唯一描述 |
| D. Demo 的 DB 用 Render 免費 Postgres | 未採用：建立 30 天後到期，需要定期重建 |
| C. 正式環境後端也用 Render | 未採用：使用者規劃正式環境使用 AWS EC2 與 Supabase |

## 後果

**好處**
- Demo 零成本，可隨時展示。
- 正式環境的部署描述仍只有一份，CI 部署目標明確。

**代價**
- Demo 後端以外部檢查保持喚醒，會用掉 Render 幾乎全部的免費時數（framework/11 §4.1）；Supabase 免費專案活動量低會暫停，同一個外部檢查順便保持活躍；免費方案可能無法自動跑 migration，需要人工維護。
- 需要維護自訂網域的 DNS 與兩個環境的 Discord redirect URI。
- 資料庫在 Supabase、後端在 EC2，跨服務的網路延遲與連線數上限需要在建置時驗證。

## 驗證方式

- Demo：部署後 `/readyz` 回 200，前端能登入並收到 WebSocket 推播。
- 正式：EC2 上 `/readyz` 回 200；worker 能取得 advisory lock 並成為 leader；連線總數低於 Supabase 方案上限。

## 相關文件

- [framework/09 設定、觀測、部署](../framework/09-operations.md)
- [framework/10 部署環境規劃](../framework/10-deployment-environments.md)
- [design/01 系統架構](../design/01-system-architecture.md)
