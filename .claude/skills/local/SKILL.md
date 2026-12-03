---
name: local
description: 在本機啟動 OneShort Server 開發環境時使用：啟動 PostgreSQL（與之後的 Redis）、設定環境變數、跑 migration 與種子資料、啟動服務、跑單元或整合測試、取得本機測試用 session。
---

# local：本機開發環境

規則來源：`AGENTS.md` §8、`docs/framework/08-testing-and-quality.md` §3、`docs/framework/09-operations.md` §1、`docs/framework/02-project-layout.md`。

> **前提**：以下指令由 roadmap Phase 0（0.1 Makefile、0.6 `compose.local.yaml`／`scripts/local-postgres.sh`）與 Phase 1 項目 1.10（`oneshort seed`、`POST /dev/sessions`）建立。執行前先確認對應檔案存在；不存在就回報「該項目尚未完成」，不要自己臨時寫替代腳本。實際指令或參數與本 skill 不同時以 Makefile、`.env.example` 為準，並更新本 skill。

## 1. 準備

1. Go 版本以 `go.mod` 為準（目前 1.27.4），本機較舊時 Go 會自動下載 toolchain。golangci-lint 要 v2.15.0 以上、且用同一個 Go 版本建置。
2. 從 `.env.example` 複製出 `.env.local`（**不提交**），依說明填值（只有 `APP_ENV`、連線字串與機密；其他設定在 repo 的 local 環境設定裡）。機密只放 `.env.local`，不寫進任何會提交的檔案。程式不會自動讀檔，用 `set -a; . ./.env.local; set +a` 載入到目前的 shell。

## 2. 啟動資料庫

- 沒有 Docker：`make db-start`（內部用 `scripts/local-postgres.sh`）。
- 有 Docker：`docker compose -f deploy/compose.local.yaml up -d`（PostgreSQL + Redis）。
- 兩種方式的連線字串都和 `.env.example` 一致；整合測試用：

  ```bash
  export ONESHORT_TEST_POSTGRES_URL='postgres://oneshort:oneshort@localhost:54329/postgres?sslmode=disable'
  ```

  Redis 測試（Phase 1 起）另外設 `ONESHORT_TEST_REDIS_URL`（預設 `redis://localhost:6379/0`）。沒有 Docker 時可直接跑 `redis-server --port 6379 --save "" --appendonly no --daemonize yes`。

## 3. 建立資料並啟動服務

依序執行（`APP_ENV=local`）：

1. `make generate`：改過 `db/queries`、`db/migrations` 後要先產生 sqlc 程式碼（`api/*.yaml` 是文件，不產生程式碼）。
2. `make migrate`（`go run ./cmd/oneshort migrate up`）：套用 migration。
3. `oneshort seed-catalog`：寫入參照資料（冪等；0.4 起）。
4. `oneshort seed`：本機示範資料（冪等，只在 `APP_ENV=local` 或 Demo 環境允許；1.10 起）。
5. `make run`：本機跑 `oneshort all`（api + worker）。
6. 確認：`curl -fsS localhost:8080/readyz`。

需要特定身分的 session 時用 `POST /dev/sessions`（只在 `APP_ENV=local` 掛載）。

## 4. 測試

| 目的 | 指令 |
|---|---|
| 日常快速回饋（不需要資料庫） | `make test` |
| 整合測試（`ONESHORT_TEST_POSTGRES_URL` 沒設時用本機預設連線字串；連不上會失敗，不是略過） | `make test-integration` |
| lint、archcheck、API 文件 lint | `make lint` |
| 收工前全部跑一次（含產生碼差異檢查） | `make check` |

測試失敗時只重跑失敗的套件或測試（`go test ./internal/<模組>/... -run '<名稱>'`，整合測試加 `-tags integration`），修好後再跑一次完整的 `make check`。

## 5. 禁止

- 不要在本機以外的環境設定 `APP_ENV=local`。
- 不要把 `.env.local`、資料庫傾印、真實使用者資料提交進 repo。
- 不要為了讓測試通過改用 sqlmock／miniredis 或跳過整合測試。
