FROM golang:1.23-alpine AS builder
WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/battle-server ./cmd/battle-server

FROM alpine:3.20
RUN adduser -D -u 10001 appuser && mkdir -p /app/config && chown -R appuser:appuser /app
WORKDIR /app
COPY --from=builder /out/battle-server /app/battle-server
USER appuser
EXPOSE 8090
HEALTHCHECK --interval=15s --timeout=3s --retries=3 CMD wget -qO- http://127.0.0.1:8090/healthz || exit 1
ENTRYPOINT ["/app/battle-server"]
