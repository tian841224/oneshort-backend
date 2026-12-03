# 用途：常用開發指令的捷徑，在專案根目錄執行 `make <指令>`。
# 最常用：make db-start（啟動本機資料庫）→ make migrate → make run；送 PR 前跑 make check。
# 詳細說明見 docs/framework/08、docs/framework/09。

# 用 tools/go.mod 固定版本的開發工具（例如 sqlc）
TOOLS := go tool -modfile=tools/go.mod

.PHONY: generate lint test test-integration build run migrate db-start db-stop check

## 產生 sqlcgen（改了 db/migrations 或 db/queries 後必跑）。HTTP 與事件型別是手寫的，不產生
generate:
	$(TOOLS) sqlc generate

## golangci-lint（v2.15.0 以上，需以 go.mod 的 Go 版本建置）+ 架構檢查 + API 文件 lint
lint:
	golangci-lint run ./...
	go run ./scripts/archcheck
	npx --yes @redocly/cli@2.78.0 lint

## 單元測試（不需要資料庫）
test:
	go test ./...

## 整合測試（需要 ONESHORT_TEST_POSTGRES_URL，見 docs/framework/08 §3）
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

## 本機 PostgreSQL：有 Docker 用 deploy/compose.local.yaml；沒有 Docker 用 scripts/local-postgres.sh
db-start:
	scripts/local-postgres.sh start

## 停止本機 PostgreSQL
db-stop:
	scripts/local-postgres.sh stop

## 送出前的完整檢查（與 CI 相同順序）
check: generate lint test test-integration
	git diff --exit-code
