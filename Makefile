# OneShort Server — 開發指令（說明見 docs/framework/08、docs/framework/09）

TOOLS := go tool -modfile=tools/go.mod

.PHONY: generate lint test test-integration build run migrate seed-catalog db-start db-stop check

## 產生 apigen、eventgen、sqlcgen（改了 api/*.yaml、db/migrations 或 db/queries 後必跑）
generate:
	$(TOOLS) oapi-codegen -config api/oapi-codegen.yaml api/openapi.yaml
	$(TOOLS) oapi-codegen -config api/oapi-codegen.events.yaml api/events.yaml
	$(TOOLS) sqlc generate

## golangci-lint（v2.15.0 以上，需以 go.mod 的 Go 版本建置）+ 架構檢查 + OpenAPI lint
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

build:
	go build -o bin/oneshort ./cmd/oneshort

## 本機：api + worker 同一程序（需要先設定 .env.local 並啟動資料庫）
run:
	go run ./cmd/oneshort all

migrate:
	go run ./cmd/oneshort migrate up

seed-catalog:
	go run ./cmd/oneshort seed-catalog

## 本機 PostgreSQL：有 Docker 用 deploy/compose.local.yaml；沒有 Docker 用 scripts/local-postgres.sh
db-start:
	scripts/local-postgres.sh start

db-stop:
	scripts/local-postgres.sh stop

## 送出前的完整檢查（與 CI 相同順序）
check: generate lint test test-integration
	git diff --exit-code
