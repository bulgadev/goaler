# syntax=docker/dockerfile:1

FROM golang:1.26-alpine AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/goaler ./cmd/web

FROM alpine:3.21
RUN apk add --no-cache ca-certificates \
    && adduser -D -H -u 10001 goaler \
    && mkdir -p /data \
    && chown goaler:goaler /data

COPY --from=builder /out/goaler /usr/local/bin/goaler

USER goaler
WORKDIR /data
VOLUME ["/data"]
EXPOSE 8080

ENV GOALER_ADDR=:8080 \
    GOALER_DB=/data/goaler.db

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8080/healthz >/dev/null || exit 1

ENTRYPOINT ["/usr/local/bin/goaler"]
