# 用途：把後端打包成 Docker 映像，正式環境與 Demo 部署都用這個映像。
# 分兩階段：第一階段（build）用 Go 映像編譯出單一執行檔；第二階段只把執行檔放進
# 極精簡的 distroless 映像（沒有 shell、沒有套件管理器），映像小、可被攻擊的東西少。
# 什麼時候會用到：CI 的 image 工作會建置並掃描它；部署時由 deploy/compose.yaml 使用。
# Go 版本要與 go.mod、CI 一致（docs/framework/01 §1）；基底映像用 digest 固定，由 Dependabot 更新（docs/framework/09 §6）。
FROM golang:1.27.4-bookworm@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34 AS build
WORKDIR /src
# 先只複製 go.mod／go.sum 下載套件，套件沒變時可沿用快取、加快建置
COPY go.mod go.sum ./
RUN go mod download
COPY api ./api
COPY cmd ./cmd
COPY db ./db
COPY internal ./internal
# 編譯成靜態執行檔；-trimpath 與 -s -w 拿掉本機路徑與除錯資訊，縮小檔案
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/oneshort ./cmd/oneshort

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/oneshort /app/oneshort
# 以非 root 使用者執行，降低被入侵時的權限
USER nonroot:nonroot
EXPOSE 8080
# distroless 沒有 shell 或 curl，無法在容器內做健康檢查；改由部署平台用 HTTP 打 /livez 與 /readyz。
HEALTHCHECK NONE
ENTRYPOINT ["/app/oneshort"]
# 預設啟動 api + worker（子指令見 cmd/oneshort）
CMD ["all"]
