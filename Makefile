# 用途：常用開發指令的捷徑，在專案根目錄執行 `make <指令>`。
# 本機啟動順序為 make db-start → make migrate → make run。需要完整檢查時執行 make check。

.PHONY: generate check-generated contract check-contract lint test test-integration build run migrate db-start db-stop check

SQLC_VERSION := v1.31.1

## 產生 sqlcgen（修改 db/migrations、db/queries 下的 SQL 來源或 sqlc.yaml 後執行）
generate:
	go run ./scripts/checkgenerate -write -- go run github.com/sqlc-dev/sqlc/cmd/sqlc@$(SQLC_VERSION) generate

## 比較完整產生結果；不修改工作目錄，也不受其他未提交修改影響
check-generated:
	go run ./scripts/checkgenerate -- go run github.com/sqlc-dev/sqlc/cmd/sqlc@$(SQLC_VERSION) generate

## 由 Go 程式碼產生 API 契約 api/openapi.json（修改路由、請求／回應型別、即時事件或錯誤碼後執行）
contract:
	go run ./scripts/contractexport

## 比對 api/openapi.json 與程式碼是否一致；不修改工作目錄
check-contract:
	go run ./scripts/contractexport -check

## golangci-lint（v2.15.0 以上，需以 go.mod 的 Go 版本建置）+ 架構檢查
lint:
	golangci-lint run ./...
	go run ./scripts/archcheck

## 單元測試（不需要資料庫）
test:
	go test ./...

## 整合測試（需要 ONESHORT_TEST_POSTGRES_URL）
test-integration:
	go test -race -tags integration ./...

## 編譯成 bin/oneshort 執行檔
build:
	go build -o bin/oneshort ./cmd/oneshort

## 本機：api + worker 同一程序（需先 make db-start、載入 .env.local、make migrate）
run:
	go run ./cmd/oneshort all

## 把資料庫結構更新到最新版本（執行 db/migrations）
migrate:
	go run ./cmd/oneshort migrate up

## 啟動本機 PostgreSQL 與 Redis（Docker Compose）
db-start:
	docker compose -f deploy/compose.local.yaml up -d

## 停止本機 PostgreSQL 與 Redis
db-stop:
	docker compose -f deploy/compose.local.yaml down

## 完整檢查產生碼、API 契約、lint、單元與整合測試
check:
	$(MAKE) check-generated
	$(MAKE) check-contract
	$(MAKE) lint
	$(MAKE) test
	$(MAKE) test-integration
