# Single-binary image (docs/framework/09 §6). The Go version must match go.mod and CI
# (docs/framework/01 §1). Base images are pinned by digest; Dependabot updates them.
FROM golang:1.27.4-bookworm@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY api ./api
COPY cmd ./cmd
COPY db ./db
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/oneshort ./cmd/oneshort

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/oneshort /app/oneshort
USER nonroot:nonroot
EXPOSE 8080
# Distroless has no shell or curl: the platform probes /livez and /readyz over HTTP.
HEALTHCHECK NONE
ENTRYPOINT ["/app/oneshort"]
CMD ["all"]
