---
name: local
description: 在本機啟動 OneShort Server 開發環境時使用：啟動 PostgreSQL（與之後的 Redis）、設定環境變數、跑 migration 與種子資料、啟動服務、跑單元或整合測試、取得本機測試用 session。
---

# local：本機開發環境

規則來源：`AGENTS.md` §8、`docs/framework/08-testing-and-quality.md` §3、`docs/framework/09-operations.md` §1、`docs/framework/02-project-layout.md`。

> **前提**：指令與參數以 Makefile、`.env.example` 為準。執行前確認所需工具已安裝，資料庫與 Redis 可連線；不要臨時建立替代啟動腳本。

## 1. 準備

1. Go 版本以 `go.mod` 為準（目前 1.27.4），本機較舊時 Go 會自動下載 toolchain。golangci-lint 要 v2.15.0 以上、且用同一個 Go 版本建置。
2. 從 `.env.example` 複製出 `.env.local`（**不提交**），依說明填值（只有 `APP_ENV`、連線字串與機密；其他設定在 repo 的 local 環境設定裡）。機密只放 `.env.local`，不寫進任何會提交的檔案。程式不會自動讀檔，用 `set -a; . ./.env.local; set +a` 載入到目前的 shell。

## 2. 啟動資料庫

- 有 Docker：`make db-start`，實際執行 `docker compose -f deploy/compose.local.yaml up -d`（PostgreSQL + Redis）。
- 沒有 Docker：先自行安裝並啟動 PostgreSQL 與 Redis，建立可用的資料庫與帳號，依實際連線位址設定 `.env.local` 與整合測試連線字串。Makefile 的 `db-start` 只支援 Docker Compose。
- 使用 Compose 的整合測試連線字串為：

  ```bash
  export ONESHORT_TEST_POSTGRES_URL='postgres://oneshort:oneshort@localhost:54329/postgres?sslmode=disable'
  ```

  Redis 測試另外設 `ONESHORT_TEST_REDIS_URL`（Compose 預設 `redis://localhost:6379/0`）。使用自行啟動的服務時，兩個測試連線變數都要設為該服務的實際位址。

## 3. 建立資料並啟動服務

依序執行（`APP_ENV=local`）：

1. 修改 `db/queries` 或 `db/migrations` 下的 SQL 來源，或調整 `sqlc.yaml` 後，執行 `make generate`。完整產生成功後才同步新增、修改及刪除的產生檔。
2. `make migrate`（`go run ./cmd/oneshort migrate up`）：套用 migration。
3. `go run ./cmd/oneshort seed-catalog`：寫入參照資料（冪等）。
4. `go run ./cmd/oneshort seed`：本機示範資料（冪等，只在 `APP_ENV=local` 或 Demo 環境允許）。
5. `make run`：本機跑 `oneshort all`（api + worker）。
6. 確認：`curl -fsS localhost:8080/readyz`。

需要特定身分的 session 時用 `POST /dev/sessions`（只在 `APP_ENV=local` 掛載）。

## 4. 測試

| 目的 | 指令 |
|---|---|
| 日常快速回饋（不需要資料庫） | `make test` |
| 整合測試（`ONESHORT_TEST_POSTGRES_URL` 沒設時用本機預設連線字串；連不上會失敗，不是略過） | `make test-integration` |
| lint、archcheck | `make lint` |
| 以隔離的完整產生結果比較 sqlcgen（不修改工作目錄） | `make check-generated` |
| 完整檢查（含產生碼差異檢查） | `make check` |

收工前依 [framework/08 §1.1](../../../docs/framework/08-testing-and-quality.md#11-本機驗證範圍) 驗證。純文件免跑測試。只改測試或同時改測試與文件時，執行 `go test -v -count=1 -run '^<測試名稱>$' ./<套件相對路徑>`，整合測試加上 `-race -tags integration`。只需確認新增或修改的案例通過。其他變更須通過完整 `make check`。

## 5. 禁止

- 不要在本機以外的環境設定 `APP_ENV=local`。
- 不要把 `.env.local`、資料庫傾印、真實使用者資料提交進 repo。
- 不要為了讓測試通過改用 sqlmock／miniredis 或跳過整合測試。
