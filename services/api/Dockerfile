FROM golang:alpine AS builder

# TARGETOS/TARGETARCH are injected automatically by BuildKit/buildx.
# Fallbacks keep plain `docker build` (legacy builder) working too.
ARG TARGETOS
ARG TARGETARCH

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-$(go env GOARCH)} \
    go build -ldflags="-s -w" -o /out/qrpass-api ./cmd/api

FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata \
    && adduser -D -u 10001 appuser \
    && mkdir -p /app/persistent_storage \
    && chown -R appuser:appuser /app

WORKDIR /app
COPY --from=builder /out/qrpass-api /usr/local/bin/qrpass-api

USER appuser
EXPOSE 8080

CMD ["qrpass-api"]
