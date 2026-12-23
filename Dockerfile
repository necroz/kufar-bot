# syntax=docker/dockerfile:1

FROM golang:1.27-alpine AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/kufar-bot ./cmd/kufar-bot

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S app \
    && adduser -S -G app -u 10001 -h /app app \
    && mkdir -p /data \
    && chown -R app:app /data /app

WORKDIR /app
COPY --from=build /out/kufar-bot /kufar-bot

USER app
VOLUME ["/data"]
ENTRYPOINT ["/kufar-bot"]
