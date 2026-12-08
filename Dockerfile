# ── build stage ──────────────────────────────────────────────────────────────
FROM golang:1.27-alpine AS builder

ARG VERSION=dev

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION}" \
    -o mcpwatcher ./cmd/mcpwatcher

# ── runtime stage ─────────────────────────────────────────────────────────────
FROM alpine:3.25

# ca-certificates is required for HTTPS calls to MetaMCP.
RUN apk --no-cache add ca-certificates

WORKDIR /app
COPY --from=builder /app/mcpwatcher .

EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -qO- http://localhost:8080/healthz || exit 1

ENTRYPOINT ["/app/mcpwatcher"]
