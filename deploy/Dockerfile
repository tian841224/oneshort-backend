# Single-binary image. The Go version must match go.mod and CI (docs/framework/01 §1).
FROM golang:1.27.4 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/oneshort ./cmd/oneshort

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/oneshort /app/oneshort
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/app/oneshort"]
CMD ["all"]
