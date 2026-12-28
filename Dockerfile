# syntax=docker/dockerfile:1

# --- Stage 1: Build the Go backend binary ---
FROM golang:1.27-bookworm AS go-builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
ARG TARGETOS=linux
ARG TARGETARCH=arm64
ARG APP_VERSION=2.0.0
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -ldflags="-s -w -X moodlemark/internal/config.AppVersion=${APP_VERSION}" \
    -o /out/moodlemark ./cmd/moodlemark

# --- Stage 2: Minimal non-root production runtime image ---
FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates \
    curl \
    tzdata \
    && rm -rf /var/lib/apt/lists/*

RUN groupadd -r moodlemark && useradd -r -g moodlemark -d /var/lib/moodlemark -s /usr/sbin/nologin moodlemark \
    && mkdir -p /var/lib/moodlemark \
    && chown -R moodlemark:moodlemark /var/lib/moodlemark

COPY --from=go-builder /out/moodlemark /usr/local/bin/moodlemark

WORKDIR /var/lib/moodlemark
ENV ADDR=":9623" \
    DB_PATH="/var/lib/moodlemark/moodlemark.db" \
    KEY_FILE="/var/lib/moodlemark/moodlemark.key" \
    APK_PATH="/var/lib/moodlemark/moodlemark-release.apk"

USER moodlemark

HEALTHCHECK --interval=15s --timeout=5s --start-period=5s --retries=3 \
    CMD curl -fsS http://127.0.0.1:9623/healthz || exit 1

EXPOSE 9623
ENTRYPOINT ["/usr/local/bin/moodlemark"]
